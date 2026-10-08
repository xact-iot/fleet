package publicbus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"fleet-tracking/internal/busconfig"
)

type stopHeartbeatPublisher struct {
	groups []map[string]map[string]any
}

func (p *stopHeartbeatPublisher) PublishDevice(_ context.Context, typ, _ string, groups map[string]map[string]any) error {
	if typ == stopDeviceType {
		p.groups = append(p.groups, groups)
	}
	return nil
}

func TestInactiveStopRemainsOnlineAndStartupRefreshesHeartbeat(t *testing.T) {
	ctx := context.Background()
	store, err := busconfig.Open(ctx, "sqlite:"+t.TempDir()+"/bus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app, err := New(ctx, store, "alpha", "default", "demo")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	prior := snapshot{Type: stopDeviceType, ID: "old_stop", Groups: map[string]map[string]any{
		"meta":   {"online": false, "lat": 49.28, "lon": -123.12},
		"status": {"active": true},
	}}
	raw, err := json.Marshal(prior)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Exec(ctx, `INSERT INTO device_sync_state(device_type,device_id,desired_json,desired_hash) VALUES(?,?,?,?)`, prior.Type, prior.ID, string(raw), "old"); err != nil {
		t.Fatal(err)
	}
	app.runtime.set(syncKey{prior.Type, prior.ID}, syncRecord{desired: string(raw), hash: "old"})
	publisher := &stopHeartbeatPublisher{}
	app.Publisher = publisher
	now := time.Now()
	if err = app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(publisher.groups) != 1 || publisher.groups[0]["meta"]["online"] != true || publisher.groups[0]["status"]["active"] != false {
		t.Fatalf("inactive stop heartbeat: %#v", publisher.groups)
	}
	if got := publisher.groups[0]["display"]["arrivals_html"]; got != "" {
		t.Fatalf("inactive stop should clear arrival HTML: %v", got)
	}
	// Unchanged periodic snapshots stay quiet, but startup repairs the online
	// tag even when the app's saved acknowledgement already says it is true.
	if err = app.Publish(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(publisher.groups) != 1 {
		t.Fatal("unchanged periodic stop was republished")
	}
	if err = app.publish(ctx, now.Add(2*time.Second), true); err != nil {
		t.Fatal(err)
	}
	if len(publisher.groups) != 2 || publisher.groups[1]["meta"]["online"] != true || len(publisher.groups[1]) != 1 || len(publisher.groups[1]["meta"]) != 1 {
		t.Fatalf("startup should send only the stop heartbeat: %#v", publisher.groups)
	}
}

func (p *stopHeartbeatPublisher) DeleteDevice(context.Context, string, string) error { return nil }
