package publicbus

import (
	"context"
	"encoding/json"
	"fleet-tracking/internal/businput"
	"fmt"
	"github.com/nats-io/nats.go"
	"testing"
	"time"
)

func TestInputRequestDeadlineBoundsQueuedRequests(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	for _, tt := range []struct {
		name, header string
		duration     time.Duration
		rejected     bool
	}{
		{name: "legacy request", duration: businput.RequestTimeout},
		{name: "shorter client deadline", header: fmt.Sprint(now.Add(2 * time.Second).UnixMilli()), duration: 2 * time.Second},
		{name: "cannot extend reply permission", header: fmt.Sprint(now.Add(time.Hour).UnixMilli()), duration: businput.RequestTimeout},
		{name: "expired in callback queue", header: fmt.Sprint(now.Add(-time.Second).UnixMilli()), rejected: true},
		{name: "invalid", header: "invalid", rejected: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := &nats.Msg{Header: nats.Header{}}
			m.Header.Set(businput.RequestDeadlineHeader, tt.header)
			deadline, err := inputRequestDeadline(m, now)
			if tt.rejected {
				if err == nil {
					t.Fatal("expired/invalid request accepted")
				}
				return
			}
			if err != nil || deadline.Sub(now) != tt.duration {
				t.Fatalf("deadline=%v error=%v", deadline, err)
			}
		})
	}
}

func TestPositionHistoryIsAtomicWithInputJournal(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	if _, err := app.Store.Exec(ctx, `CREATE TRIGGER fail_position_history BEFORE INSERT ON observation WHEN NEW.kind='position' BEGIN SELECT RAISE(ABORT,'history failure'); END`); err != nil {
		t.Fatal(err)
	}
	raw := phoneBatch(now, .2, "history-atomic")
	if reply := app.Accept(ctx, "phone", raw, now); reply.OK {
		t.Fatal("acknowledged history failure")
	}
	if len(app.engine.Vehicles) != 0 {
		t.Fatal("failed transaction changed engine")
	}
	var count int
	if err := app.Store.DB.QueryRow(`SELECT COUNT(*) FROM telemetry_inbox`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("failed history committed deduplication journal")
	}
	if _, err := app.Store.Exec(ctx, `DROP TRIGGER fail_position_history`); err != nil {
		t.Fatal(err)
	}
	if reply := app.Accept(ctx, "phone", raw, now); !reply.OK {
		t.Fatal(reply.Error)
	}
	if reply := app.Accept(ctx, "phone", raw, now); !reply.OK || reply.Results[0].Status != "duplicate" {
		t.Fatal("retry not idempotent")
	}
	if err := app.Store.DB.QueryRow(`SELECT COUNT(*) FROM observation WHERE kind='position'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("position history rows=%d", count)
	}
}

func TestSnapshotsAndInputCanRunConcurrently(t *testing.T) {
	app, now := lifecycleApp(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			app.Snapshots(now.Add(time.Duration(i) * time.Second))
		}
	}()
	for i := 0; i < 20; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		if reply := app.Accept(context.Background(), "phone", phoneBatch(at, .2, fmt.Sprint("concurrent-", i)), at); !reply.OK {
			t.Fatal(reply.Error)
		}
	}
	<-done
}

func TestLiveBusRefreshPrioritizesPositionsAndPersistsRetirement(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	pub := &recordingPublisher{}
	app.Publisher = pub
	if reply := app.Accept(ctx, "phone", phoneBatch(now, .2, "priority-first"), now); !reply.OK {
		t.Fatal(reply.Error)
	}
	id := app.engine.Tracks["phone/bus1"].DeviceName
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(pub.devices) == 0 || pub.devices[0] != busDeviceType+"/"+id {
		t.Fatal("static devices published before live bus")
	}
	at := now.Add(time.Second)
	if reply := app.Accept(ctx, "phone", phoneBatch(at, .4, "priority-next"), at); !reply.OK {
		t.Fatal(reply.Error)
	}
	if err := app.publishLiveBuses(ctx, at); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := app.Store.DB.QueryRow(`SELECT desired_json FROM device_sync_state WHERE device_type=? AND device_id=?`, busDeviceType, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var state snapshot
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	if state.Groups["meta"]["lat"] != 15.304 {
		t.Fatalf("stale position published: %v", state.Groups["meta"]["lat"])
	}
	if err := app.publishLiveBuses(ctx, now.Add(app.engine.Policy.Inactivity+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(pub.deleted) != 1 || pub.deleted[0] != busDeviceType+"/"+id {
		t.Fatal("retired bus survived interleaved refresh")
	}
	var count int
	if err := app.Store.DB.QueryRow(`SELECT COUNT(*) FROM observation WHERE kind='lifecycle'`).Scan(&count); err != nil || count < 2 {
		t.Fatalf("lifecycle decisions not persisted: %d %v", count, err)
	}
}
