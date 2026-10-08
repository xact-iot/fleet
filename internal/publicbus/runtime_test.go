package publicbus

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
)

func TestPublishingUsesMemoryAndRetriesFailedCheckpoint(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	pub := &recordingPublisher{}
	app.Publisher = pub
	if r := app.Accept(ctx, "phone", phoneBatch(now, .2, "first"), now); !r.OK {
		t.Fatal(r.Error)
	}
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Store.Exec(ctx, `ALTER TABLE device_sync_state RENAME TO unavailable_sync_state`); err != nil {
		t.Fatal(err)
	}
	// Neither input nor ordinary changed-device publication may query SQL.
	at := now.Add(time.Second)
	if r := app.Accept(ctx, "phone", phoneBatch(at, .4, "next"), at); !r.OK {
		t.Fatal(r.Error)
	}
	if err := app.Publish(ctx, at); err != nil {
		t.Fatalf("SQL unavailable interrupted cached publishing: %v", err)
	}
	if err := app.flushRuntime(ctx); err == nil {
		t.Fatal("checkpoint failure not reported")
	}
	if len(app.runtime.dirty) == 0 {
		t.Fatal("failed checkpoint lost retry state")
	}
	if _, err := app.Store.Exec(ctx, `ALTER TABLE unavailable_sync_state RENAME TO device_sync_state`); err != nil {
		t.Fatal(err)
	}
	if err := app.flushRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	if len(app.runtime.dirty) != 0 {
		t.Fatal("successful retry left checkpoint pending")
	}
	var raw string
	if err := app.Store.DB.QueryRow(`SELECT desired_json FROM device_sync_state WHERE device_type=? AND device_id=?`, busDeviceType, "bus1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var saved snapshot
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Groups["meta"]["lat"] != 15.304 {
		t.Fatalf("checkpoint saved old position: %v", saved.Groups["meta"]["lat"])
	}
}

func TestNewBusRegistrationMustBeDurableBeforePublication(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	pub := &recordingPublisher{}
	app.Publisher = pub
	if r := app.Accept(ctx, "phone", phoneBatch(now, .2, "first"), now); !r.OK {
		t.Fatal(r.Error)
	}
	if _, err := app.Store.Exec(ctx, `CREATE TRIGGER fail_registration BEFORE INSERT ON device_sync_state WHEN NEW.device_type='PUBLIC_BUS.BUSES' BEGIN SELECT RAISE(ABORT,'registration failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := app.Publish(ctx, now); err == nil {
		t.Fatal("new bus published without durable registration")
	}
	for _, device := range pub.devices {
		if strings.HasPrefix(device, busDeviceType+"/") {
			t.Fatal("unrecoverable bus reached XACT")
		}
	}
	if _, err := app.Store.Exec(ctx, `DROP TRIGGER fail_registration`); err != nil {
		t.Fatal(err)
	}
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash without flushing ACKs: startup must still know the bus.
	restarted, err := New(ctx, app.Store, app.Tenant, app.Scope, app.Environment)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	freshPub := &recordingPublisher{}
	restarted.Publisher = freshPub
	if err := restarted.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(freshPub.deleted) != 1 || freshPub.deleted[0] != busDeviceType+"/bus1" {
		t.Fatalf("crash recovery missed registered bus: %v", freshPub.deleted)
	}
}

func TestGracefulCloseFlushesHistoryAndSyncAndCanRepeat(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	app.Publisher = &recordingPublisher{}
	if r := app.Accept(ctx, "phone", phoneBatch(now, .2, "first"), now); !r.OK {
		t.Fatal(r.Error)
	}
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	app.Close()
	app.Close()
	var count int
	if err := app.Store.DB.QueryRow(`SELECT COUNT(*) FROM observation WHERE kind='position'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("shutdown history: %d %v", count, err)
	}
	var ack, desired string
	if err := app.Store.DB.QueryRow(`SELECT ack_hash,desired_hash FROM device_sync_state WHERE device_type=? AND device_id=?`, busDeviceType, "bus1").Scan(&ack, &desired); err != nil || ack == "" || ack != desired {
		t.Fatalf("shutdown synchronization: %q %q %v", ack, desired, err)
	}
	if app.beginWork() {
		app.worker.Done()
		t.Fatal("shutdown accepted new work")
	}
}

func TestHistoryQueueBoundedByRecordsAndBytes(t *testing.T) {
	for _, test := range []struct {
		name    string
		count   int
		payload string
	}{
		{"records", historyCapacity + 1, "small"},
		{"bytes", 10, strings.Repeat("x", 1<<20)},
	} {
		t.Run(test.name, func(t *testing.T) {
			app := testApp(t, "demo")
			for i := 0; i < test.count; i++ {
				app.queueHistory(fmt.Sprint(i), "source", "demo", "position", time.Now(), test.payload)
			}
			r := app.runtime
			if len(r.history) > historyCapacity || r.historyBytes > historyByteCapacity || r.droppedHistory == 0 {
				t.Fatalf("unbounded history: %d rows %d bytes dropped=%d", len(r.history), r.historyBytes, r.droppedHistory)
			}
			// Avoid writing deliberately large fixtures during test cleanup.
			r.mu.Lock()
			r.history = nil
			r.historyBytes = 0
			r.mu.Unlock()
		})
	}
}

func TestConflictingIDsRejectWholeBatchAndRemainRetryable(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	first := phoneBatch(now, .2, "first")
	if r := app.Accept(ctx, "phone", first, now); !r.OK {
		t.Fatal(r.Error)
	}
	var conflict, freshBatch businput.Batch
	if err := json.Unmarshal(first, &conflict); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(phoneBatch(now.Add(time.Second), .4, "fresh"), &freshBatch); err != nil {
		t.Fatal(err)
	}
	conflict.ID = "conflict"
	conflict.Events[0].Epoch = "changed"
	conflict.Events = append(conflict.Events, freshBatch.Events[0])
	raw, _ := json.Marshal(conflict)
	if r := app.Accept(ctx, "phone", raw, now.Add(time.Second)); r.OK {
		t.Fatal("conflicting event accepted")
	}
	raw, _ = json.Marshal(freshBatch)
	if r := app.Accept(ctx, "phone", raw, now.Add(time.Second)); !r.OK || r.Results[0].Status != "accepted" {
		t.Fatalf("rejected mixed batch consumed fresh event: %#v", r)
	}
	if app.engine.Tracks["phone/bus1"].Progress == 0 {
		t.Fatal("live input did not apply")
	}
}

func TestCheckpointConcurrentWithInputAndPublication(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	app.Publisher = &recordingPublisher{}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 30; i++ {
			if err := app.flushRuntime(ctx); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 20; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		if r := app.Accept(ctx, "phone", phoneBatch(at, .2+float64(i)/100, fmt.Sprint(i)), at); !r.OK {
			t.Fatal(r.Error)
		}
		if err := app.Publish(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := app.flushRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	record, _ := app.runtime.get(syncKey{busDeviceType, "bus1"})
	var persisted string
	if err := app.Store.DB.QueryRow(`SELECT desired_json FROM device_sync_state WHERE device_type=? AND device_id=?`, busDeviceType, "bus1").Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != record.desired {
		t.Fatal("concurrent checkpoint lost the latest position")
	}
}

func TestMemoryInboxBoundedAndExpiredIDsCanBeReaccepted(t *testing.T) {
	var inbox memoryInbox
	now := time.Now()
	for i := 0; i < inboxCapacity+1; i++ {
		inbox.remember("source", fmt.Sprint(i), []byte("batch"), nil, now)
	}
	if len(inbox.entries) != inboxCapacity {
		t.Fatalf("inbox retained %d identities", len(inbox.entries))
	}
	duplicate, _, err := inbox.check("source", fmt.Sprint(inboxCapacity), []byte("batch"), nil, now)
	if err != nil || !duplicate {
		t.Fatal("capacity pruning lost newest identity")
	}
	duplicate, _, err = inbox.check("source", fmt.Sprint(inboxCapacity), []byte("batch"), nil, now.Add(49*time.Hour))
	if err != nil || duplicate || len(inbox.entries) != 0 {
		t.Fatal("expired identity did not leave memory")
	}
}
