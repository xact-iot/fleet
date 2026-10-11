package publicbus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func TestEnrolledPhoneCanDriveDifferentBusesOnSuccessiveTrips(t *testing.T) {
	app, input := driverFixture(t)
	ctx := context.Background()
	// Persist two selectable trips so the second trip can be recovered on restart.
	d := app.engine.Dataset
	second := *d.Trips["t"]
	second.ID = "second-trip"
	d.Trips[second.ID] = &second
	d.SHA256 = "driver-bus-switching"
	if _, err := app.Store.SaveDataset(ctx, d, gtfs.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Store.Exec(ctx, `UPDATE configuration SET active_dataset=? WHERE id=1`, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := app.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	input.DatasetID = d.ID
	input.VehicleID = "first-bus"
	boot := driverCall(t, app, "GET", "/api/driver/bootstrap", "driver", "secret", nil)
	var bootstrap map[string]any
	if err := json.Unmarshal(boot.Body.Bytes(), &bootstrap); err != nil || boot.Code != 200 {
		t.Fatal(boot.Body.String())
	}
	if _, exists := bootstrap["vehicle_id"]; exists {
		t.Fatal("bootstrap still allocates a permanent bus")
	}
	started := driverCall(t, app, "POST", "/api/driver/start", "driver", "secret", input)
	if started.Code != 200 {
		t.Fatal(started.Code, started.Body.String())
	}
	var first driverSession
	if err := json.Unmarshal(started.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	next := input
	next.RequestID, next.VehicleID, next.Trip.TripID = "next-start", "second-bus", second.ID
	if w := driverCall(t, app, "POST", "/api/driver/start", "driver", "secret", next); w.Code != 409 {
		t.Fatal("phone claimed two active buses", w.Code)
	}
	app.mu.Lock()
	app.reporters["second-phone"] = Reporter{ID: "second-phone", SourceID: "phone", TokenHash: SecretHash("other"), Enabled: true}
	app.mu.Unlock()
	conflict := next
	conflict.VehicleID = "first-bus"
	if w := driverCall(t, app, "POST", "/api/driver/start", "second-phone", "other", conflict); w.Code != 409 {
		t.Fatal("bus claimed by two phones", w.Code)
	}
	observe := func(a *App, s driverSession, id string) {
		t.Helper()
		at := time.Now().UTC()
		batch := businput.Batch{Version: 1, ID: id, Events: []businput.Event{{Version: 1, ID: id, Source: "phone", Epoch: s.ID, Type: "vehicle_observation", ObservedAt: at, Position: &businput.Position{VehicleID: s.Assignment.VehicleID, AssignmentID: s.Assignment.ID, Lat: 15.302, Lon: -61.398}}}}
		// HTTPS checks authorize the bus through the assignment, reaching NATS.
		if w := driverCall(t, a, "POST", "/api/telemetry", "driver", "secret", batch); w.Code != 503 {
			t.Fatal("assignment-authorized phone did not reach transport", w.Code, w.Body.String())
		}
		raw, _ := json.Marshal(batch)
		if reply := a.Accept(ctx, "phone", raw, at); !reply.OK {
			t.Fatal(reply.Error)
		}
		w := driverCall(t, a, "GET", "/api/driver/session/"+s.ID, "driver", "secret", nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"active"`) {
			t.Fatal("feedback used the wrong bus", w.Body.String())
		}
		batch.Events[0].Position.VehicleID = "unauthorized-bus"
		if w := driverCall(t, a, "POST", "/api/telemetry", "driver", "secret", batch); w.Code != 403 {
			t.Fatal("phone reported for a bus outside its assignment", w.Code)
		}
	}
	observe(app, first, "first-position")
	if w := driverCall(t, app, "POST", "/api/driver/session/"+first.ID+"/end", "driver", "secret", nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if app.engine.Tracks["phone/first-bus"].Active() {
		t.Fatal("ending a trip left the selected bus active")
	}
	started = driverCall(t, app, "POST", "/api/driver/start", "driver", "secret", next)
	if started.Code != 200 {
		t.Fatal("same phone cannot switch buses", started.Code, started.Body.String())
	}
	var current driverSession
	if err := json.Unmarshal(started.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if current.Assignment.VehicleID != "second-bus" {
		t.Fatal("trip did not use chosen bus")
	}
	// The existing token and selected second bus survive an application restart.
	app.Close()
	restarted, err := New(ctx, app.Store, app.Tenant, app.Scope, app.Environment)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)
	boot = driverCall(t, restarted, "GET", "/api/driver/bootstrap", "driver", "secret", nil)
	var recovered struct {
		Session driverSession `json:"session"`
	}
	if err := json.Unmarshal(boot.Body.Bytes(), &recovered); err != nil || recovered.Session.Assignment.VehicleID != "second-bus" {
		t.Fatal("selected bus lost after restart", boot.Body.String())
	}
	observe(restarted, current, "second-position")
	// Ending the earlier session again must not retire the new bus.
	if w := driverCall(t, restarted, "POST", "/api/driver/session/"+first.ID+"/end", "driver", "secret", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if !restarted.engine.Tracks["phone/second-bus"].Active() {
		t.Fatal("old trip end retired the current bus")
	}
	if w := driverCall(t, restarted, "POST", "/api/driver/session/"+current.ID+"/end", "driver", "secret", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if restarted.engine.Tracks["phone/second-bus"].Active() {
		t.Fatal("current trip end failed to retire selected bus")
	}
}
