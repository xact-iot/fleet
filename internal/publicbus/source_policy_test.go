package publicbus

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fleet-tracking/internal/businput"
)

func TestSourcePolicyCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"legacy phone", `{"kind":"mobile"}`, true},
		{"legacy feed", `{"kind":"external_provider"}`, false},
		{"explicit required", `{"require_assignment":true}`, true},
		{"explicit unassigned", `{"kind":"mobile","require_assignment":false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var src Source
			if err := json.Unmarshal([]byte(tc.raw), &src); err != nil {
				t.Fatal(err)
			}
			if src.RequireAssignment != tc.want {
				t.Fatalf("assignment policy: got %t, want %t", src.RequireAssignment, tc.want)
			}
			raw, err := json.Marshal(src)
			if err != nil || !strings.Contains(string(raw), `"require_assignment":`) {
				t.Fatalf("explicit policy not serialized: %s, %v", raw, err)
			}
			var restored Source
			if err := json.Unmarshal(raw, &restored); err != nil || restored.RequireAssignment != tc.want {
				t.Fatalf("policy changed on round trip: %#v, %v", restored, err)
			}
		})
	}
}

func TestSourceValidationUsesPurposeInsteadOfProducer(t *testing.T) {
	for _, kind := range []string{"", "mobile", "external_provider", "a_new_adapter"} {
		for _, assigned := range []bool{false, true} {
			src := Source{ID: "input", Kind: kind, Purpose: "production", Enabled: true, MaxAgeSeconds: 90, RequireAssignment: assigned}
			if err := ValidateSource(src, "production"); err != nil {
				t.Fatalf("producer metadata changes eligibility: %#v: %v", src, err)
			}
			for _, purpose := range []string{"demo", "test"} {
				src.Purpose = purpose
				if err := ValidateSource(src, "production"); err == nil {
					t.Fatalf("production accepted %s data: %#v", purpose, src)
				}
				if err := ValidateSource(src, purpose); err != nil {
					t.Fatalf("isolated environment rejected its source: %v", err)
				}
			}
		}
	}
}

func TestFeedAndAssignedSourcesShareObservationProcessing(t *testing.T) {
	for _, assigned := range []bool{false, true} {
		t.Run(map[bool]string{false: "feed", true: "assigned"}[assigned], func(t *testing.T) {
			app, now := lifecycleApp(t)
			src := app.sources["phone"]
			src.Kind = "a_new_adapter"
			src.RequireAssignment = assigned
			app.sources["phone"] = src
			var batch businput.Batch
			if err := json.Unmarshal(phoneBatch(now, .2, "first"), &batch); err != nil {
				t.Fatal(err)
			}
			if !assigned {
				batch.Events[0].Position.AssignmentID = ""
				batch.Events[0].Position.Trip = app.assignments["a1"].Trip
				app.reporters = map[string]Reporter{}
				app.assignments = map[string]Assignment{}
			}
			raw, _ := json.Marshal(batch)
			if reply := app.Accept(context.Background(), "phone", raw, now); !reply.OK {
				t.Fatal(reply.Error)
			}
			track := app.engine.Tracks["phone/bus1"]
			if track == nil || !track.Active() || track.Trip.TripID != "t" || track.Trip.RouteID != "r" {
				t.Fatalf("common observation not processed: %#v", track)
			}
		})
	}
}

func TestAssignmentPolicyCannotBeBypassedWithProducerMetadata(t *testing.T) {
	app, now := lifecycleApp(t)
	src := app.sources["phone"]
	src.Kind = "a_new_adapter"
	app.sources["phone"] = src
	var batch businput.Batch
	_ = json.Unmarshal(phoneBatch(now, .2, "unassigned"), &batch)
	batch.Events[0].Position.AssignmentID = "missing"
	raw, _ := json.Marshal(batch)
	app.Accept(context.Background(), "phone", raw, now)
	if len(app.engine.Vehicles) != 0 || app.engine.Counts["unassigned"] != 1 {
		t.Fatal("missing assignment created a live vehicle")
	}
	for _, event := range []businput.Event{
		{Version: 1, ID: "alert", Source: "phone", Epoch: "reporter", Type: "service_alert", ObservedAt: now, Alert: &businput.Alert{ID: "alert", Text: "unauthorized"}},
		{Version: 1, ID: "delete", Source: "phone", Epoch: "reporter", Type: "vehicle_observation", ObservedAt: now, EntityID: "bus1", Deleted: true},
	} {
		batch.ID = event.ID
		batch.Events = []businput.Event{event}
		raw, _ = json.Marshal(batch)
		if reply := app.Accept(context.Background(), "phone", raw, now); reply.OK {
			t.Fatalf("assignment policy accepted unauthorized event: %#v", event)
		}
	}
	batch = businput.Batch{Version: 1, ID: "snapshot", Snapshot: &businput.Snapshot{ID: "snapshot", Stream: "positions", Full: true, Chunks: 1, Timestamp: now}}
	raw, _ = json.Marshal(batch)
	if reply := app.Accept(context.Background(), "phone", raw, now); reply.OK {
		t.Fatal("assignment policy accepted a snapshot that could retire other vehicles")
	}
}

func TestLegacyPhoneSourceRetainsAssignmentPolicyOnReload(t *testing.T) {
	app, _ := lifecycleApp(t)
	_, err := app.Store.Exec(context.Background(), `UPDATE config_value SET data=? WHERE kind='source' AND id='phone'`, `{"id":"phone","kind":"mobile","purpose":"production","enabled":true,"max_age_seconds":90}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !app.sources["phone"].RequireAssignment {
		t.Fatal("upgrading a stored phone source removed its assignment policy")
	}
	if w := driverCall(t, app, "GET", "/api/driver/bootstrap", "driver", "secret", nil); w.Code != 200 {
		t.Fatalf("legacy credentials stopped working: %d %s", w.Code, w.Body.String())
	}
}

func TestLoadDeploymentMetadataFromEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bootstrap.json")
	if err := os.WriteFile(path, []byte(`{"reporters":[{"id":"phone"}],"sources":[{"id":"old"}],"feeds":[{"id":"old"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PUBLIC_BUS_BOOTSTRAP", path)
	t.Setenv("PUBLIC_BUS_SOURCES", `[{"id":"gateway","name":"Live fleet","purpose":"production","enabled":true,"max_age_seconds":90,"require_assignment":false}]`)
	t.Setenv("PUBLIC_BUS_FEEDS", `[{"id":"schedule","name":"Operator schedule","url":"https://example.org/gtfs.zip","attribution":"Operator attribution"}]`)
	b, err := LoadBootstrapFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Sources) != 1 || b.Sources[0].ID != "gateway" || b.Sources[0].Name != "Live fleet" || len(b.Reporters) != 1 || b.Reporters[0].ID != "phone" || len(b.Feeds) != 1 || b.Feeds[0].Attribution != "Operator attribution" {
		t.Fatalf("deployment metadata not merged: %#v", b)
	}
	t.Setenv("PUBLIC_BUS_FEEDS", "not-json")
	if _, err := LoadBootstrapFromEnv(); err == nil || !strings.Contains(err.Error(), "PUBLIC_BUS_FEEDS") {
		t.Fatalf("invalid feed metadata accepted: %v", err)
	}
}
