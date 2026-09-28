package publicbus

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/businput"
)

func testApp(t *testing.T, env string) *App {
	t.Helper()
	ctx := context.Background()
	store, err := busconfig.Open(ctx, "sqlite::memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	app, err := New(ctx, store, "alpha", "default", env)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	return app
}
func TestRejectedSnapshotConflictIsNotJournaled(t *testing.T) {
	app := testApp(t, "demo")
	ctx := context.Background()
	if err := app.Bootstrap(ctx, Bootstrap{Sources: []Source{{ID: "translink", Kind: "translink", Purpose: "demo", Enabled: true, MaxAgeSeconds: 90}}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	send := func(id string, chunks int) businput.Reply {
		t.Helper()
		raw, _ := json.Marshal(businput.Batch{Version: 1, ID: id, Snapshot: &businput.Snapshot{ID: "snapshot", Stream: "positions", Timestamp: now, Full: true, Chunk: 0, Chunks: chunks}})
		return app.Accept(ctx, "translink", raw, now)
	}
	if r := send("first", 2); !r.OK {
		t.Fatalf("first chunk: %s", r.Error)
	}
	if r := send("conflict", 3); r.OK || r.Error == "" {
		t.Fatalf("conflicting chunk accepted: %#v", r)
	}
	var count int
	if err := app.Store.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM telemetry_inbox").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rejected chunk persisted: %d rows", count)
	}
	if r := send("first", 2); !r.OK {
		t.Fatalf("idempotent retry failed: %s", r.Error)
	}
}
func TestMobileReporterAndAssignmentChecks(t *testing.T) {
	app := testApp(t, "production")
	now := time.Now().UTC()
	secret := "test-phone-secret"
	app.mu.Lock()
	app.sources = map[string]Source{"phone": {ID: "phone", Kind: "mobile", Purpose: "production", Enabled: true, MaxAgeSeconds: 90}}
	app.reporters = map[string]Reporter{"phone1": {ID: "phone1", SourceID: "phone", VehicleID: "bus1", TokenHash: SecretHash(secret), Enabled: true}}
	app.assignments = map[string]Assignment{"a1": {ID: "a1", ReporterID: "phone1", VehicleID: "bus1", ValidFrom: now.Add(-time.Hour), ValidTo: now.Add(time.Hour)}}
	app.mu.Unlock()
	batch := businput.Batch{Version: 1, ID: "batch", Events: []businput.Event{{Version: 1, ID: "one", Epoch: "phone", Type: "vehicle_observation", ObservedAt: now, Position: &businput.Position{VehicleID: "bus1", AssignmentID: "a1", Lat: 49.28, Lon: -123.12}}}}
	call := func(token, vehicle, assignment string) int {
		t.Helper()
		batch.Events[0].Position.VehicleID = vehicle
		batch.Events[0].Position.AssignmentID = assignment
		raw, _ := json.Marshal(batch)
		req := httptest.NewRequest(http.MethodPost, "/api/telemetry", bytes.NewReader(raw))
		req.Header.Set("X-Device-ID", "phone1")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, req)
		return w.Code
	}
	if code := call("wrong", "bus1", "a1"); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	if code := call(secret, "bus2", "a1"); code != 403 {
		t.Fatalf("foreign vehicle: %d", code)
	}
	if code := call(secret, "bus1", "other"); code != 403 {
		t.Fatalf("foreign assignment: %d", code)
	}
	if code := call(secret, "bus1", "a1"); code != 503 {
		t.Fatalf("valid reporter should reach transport: %d", code)
	}
}
