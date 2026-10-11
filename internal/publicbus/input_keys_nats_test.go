package publicbus

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
	"github.com/nats-io/nats.go"
)

// Opt-in transport test against an isolated broker; never use a live app broker.
func TestInputKeysAcrossNATSTransport(t *testing.T) {
	url := os.Getenv("PUBLIC_BUS_TEST_NATS_URL")
	if url == "" {
		t.Skip("set PUBLIC_BUS_TEST_NATS_URL to an isolated test broker")
	}
	app := testApp(t, "demo")
	t.Setenv("PUBLIC_BUS_INPUT_KEYS", `{"feed":"transport-secret"}`)
	ctx := context.Background()
	if err := app.ConfigureInputKeysFromEnv(ctx); err != nil {
		t.Fatal(err)
	}
	consumer, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	if err := app.Connect(consumer); err != nil {
		t.Fatal(err)
	}
	producer, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	subject, _ := businput.Subject(app.Tenant, app.Scope, "feed")
	now := time.Now().UTC()
	batch := businput.Batch{Version: 1, ID: "transport-batch", Events: []businput.Event{{Version: 1, ID: "position", Source: "feed", Epoch: "run", Type: "vehicle_observation", ObservedAt: now, Position: &businput.Position{VehicleID: "bus", Lat: 15.3, Lon: -61.4}}}}
	raw, _ := json.Marshal(batch)
	msg, err := producer.Request(subject, raw, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var reply businput.Reply
	if err := json.Unmarshal(msg.Data, &reply); err != nil || reply.OK || reply.Error != "invalid input key" {
		t.Fatalf("keyless NATS input accepted: %s, %v", msg.Data, err)
	}
	if err := businput.Send(ctx, producer, subject, batch, "wrong"); err == nil {
		t.Fatal("wrong key accepted over NATS")
	}
	if err := businput.Send(ctx, producer, subject, batch, "transport-secret"); err != nil {
		t.Fatal(err)
	}
	if err := businput.Send(ctx, producer, subject, batch, "transport-secret"); err != nil {
		t.Fatal("authenticated retry failed:", err)
	}
	app.mu.Lock()
	track := app.engine.Tracks["feed/bus"]
	app.mu.Unlock()
	if track == nil {
		t.Fatal("authenticated NATS input did not reach engine")
	}
	// Empty full snapshots must also carry a valid key.
	batch = businput.Batches(nil, businput.Snapshot{ID: "snapshot", Stream: "positions", Full: true, Timestamp: now, Chunks: 1})[0]
	if err := businput.Send(ctx, producer, subject, batch, "wrong"); err == nil {
		t.Fatal("unauthenticated snapshot accepted")
	}
	if err := businput.Send(ctx, producer, subject, batch, "transport-secret"); err != nil {
		t.Fatal(err)
	}
}
