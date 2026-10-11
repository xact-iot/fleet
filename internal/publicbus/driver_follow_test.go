package publicbus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func followFixture(t *testing.T) (*App, driverStartInput, businput.Event) {
	t.Helper()
	a, input := driverFixture(t)
	a.Environment = "demo"
	// Unassigned feed sources come from deployment keys, including on reload.
	a.inputKeyHashes = map[string]string{"feed": SecretHash("feed-test-key")}
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	event := businput.Event{Version: 1, ID: "feed-1", Source: "feed", Type: "vehicle_observation", ObservedAt: time.Now().UTC().Add(-10 * time.Second), Position: &businput.Position{VehicleID: "provider:123", VehicleLabel: "B123", Trip: input.Trip, Lat: 15.302, Lon: -61.398}}
	a.engine.ApplyAt(event, time.Now().UTC())
	input.VehicleID = event.Position.VehicleID
	input.Follow = &driverFollowRef{SourceID: event.Source, VehicleID: event.Position.VehicleID, Trip: input.Trip}
	return a, input, event
}

func startFollowForTest(t *testing.T, a *App, input driverStartInput) driverSession {
	t.Helper()
	w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", input)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var session driverSession
	if err := json.Unmarshal(w.Body.Bytes(), &session); err != nil || session.Follow == nil {
		t.Fatal(w.Body.String(), err)
	}
	return session
}

func TestLiveFollowJourneyIsIsolatedAndRecoverable(t *testing.T) {
	a, input, event := followFixture(t)
	w := driverCall(t, a, "GET", "/api/driver/live-bus?vehicle_id=B123", "driver", "secret", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var preview struct {
		Follow *driverFollowRef `json:"follow"`
		Choice tripChoice       `json:"choice"`
		Fresh  bool             `json:"fresh"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil || preview.Follow.VehicleID != input.VehicleID || !preview.Fresh || preview.Choice.Trip.Key() != input.Trip.Key() {
		t.Fatal(w.Body.String(), err)
	}
	sessions, _ := decodeValues[driverSession](context.Background(), a.Store, "driver_session")
	if len(sessions) != 0 || len(a.assignments) != 0 {
		t.Fatal("preview started a trip")
	}
	s := startFollowForTest(t, a, input)
	if len(a.assignments) != 0 {
		t.Fatal("demo claimed a live assignment")
	}
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", input); w.Code != 200 {
		t.Fatal("start retry is not idempotent", w.Code)
	}
	status := driverCall(t, a, "GET", "/api/driver/session/"+s.ID, "driver", "secret", nil)
	var feedback struct {
		State      string            `json:"state"`
		Delay      *int              `json:"delay_seconds"`
		ObservedAt time.Time         `json:"observed_at"`
		Position   businput.Position `json:"position"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &feedback); err != nil || feedback.State != "active" || feedback.Delay == nil || !feedback.ObservedAt.Equal(event.ObservedAt) || feedback.Position.Lat != event.Position.Lat {
		t.Fatal("mid-trip follow not active with original observation", status.Body.String(), err)
	}
	private := a.driverFollowers[s.ID].Engine
	track := private.Tracks["feed/"+input.VehicleID]
	progress := track.Progress
	if progress <= 0 || a.engine.Tracks["feed/"+input.VehicleID].AssignmentID != "" || len(a.engine.Tracks) != 1 {
		t.Fatal("follow did not begin mid-trip or changed live tracking")
	}
	_ = driverCall(t, a, "GET", "/api/driver/session/"+s.ID, "driver", "secret", nil)
	if track.Progress != progress || !track.ObservedAt.Equal(event.ObservedAt) {
		t.Fatal("duplicate polling advanced the sample clock")
	}
	// Restart/reload rebuilds private progress from the current provider sample.
	a.driverFollowers = nil
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	boot := driverCall(t, a, "GET", "/api/driver/bootstrap", "driver", "secret", nil)
	var b struct {
		Session *driverSession `json:"session"`
		Enabled bool           `json:"live_follow_enabled"`
	}
	if err := json.Unmarshal(boot.Body.Bytes(), &b); err != nil || b.Session == nil || b.Session.ID != s.ID || !b.Enabled {
		t.Fatal("follow session not recovered", boot.Body.String(), err)
	}
	if w := driverCall(t, a, "GET", "/api/driver/session/"+s.ID, "driver", "secret", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	for attempt := 0; attempt < 2; attempt++ {
		w := driverCall(t, a, "POST", "/api/driver/session/"+s.ID+"/end", "driver", "secret", nil)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if a.engine.Completed[input.Trip.Key()] || len(a.assignments) != 0 || a.driverFollowers[s.ID] != nil || !a.engine.Tracks["feed/"+input.VehicleID].Active() {
		t.Fatal("ending follow changed the provider trip")
	}
	completions, _ := decodeValues[completion](context.Background(), a.Store, "trip_completion")
	if len(completions) != 0 {
		t.Fatal("follow wrote a shared completion watermark")
	}
}

func TestLiveFollowFreshnessHandoverAndAuthorization(t *testing.T) {
	a, input, event := followFixture(t)
	if w := driverCall(t, a, "GET", "/api/driver/live-bus?vehicle_id=B123", "driver", "wrong", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	s := startFollowForTest(t, a, input)
	result := a.driverFollowStatusLocked(s, event.ObservedAt.Add(2*time.Minute))
	if result["state"] != "stale" || result["delay_seconds"] != nil || result["observed_at"] != event.ObservedAt {
		t.Fatal("stale feed re-timestamped or given a live delay", result)
	}
	changed := *event.Position
	changed.Trip.TripID = "another-trip"
	event.Position = &changed
	a.engine.Vehicles["feed/"+input.VehicleID] = event
	if result := a.driverFollowStatusLocked(s, time.Now()); result["state"] != "trip_changed" || result["delay_seconds"] != nil {
		t.Fatal("follow silently switched to a different trip", result)
	}
	delete(a.engine.Vehicles, "feed/"+input.VehicleID)
	if result := a.driverFollowStatusLocked(s, time.Now()); result["state"] != "feed_unavailable" {
		t.Fatal(result)
	}
	a.Environment = "production"
	if w := driverCall(t, a, "GET", "/api/driver/live-bus?vehicle_id=B123", "driver", "secret", nil); w.Code != 403 {
		t.Fatal("production exposed live-follow lookup", w.Code)
	}
	input.RequestID = "another-start"
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", input); w.Code != 403 {
		t.Fatal("production accepted a demo session", w.Code)
	}
}

func TestLiveFollowLookupAmbiguityAndStartValidation(t *testing.T) {
	a, input, event := followFixture(t)
	a.sources["other"] = Source{ID: "other", Purpose: "demo", Enabled: true, MaxAgeSeconds: 90}
	copy := event
	copy.Source = "other"
	a.engine.Vehicles["other/"+input.VehicleID] = copy
	if w := driverCall(t, a, "GET", "/api/driver/live-bus?vehicle_id=B123", "driver", "secret", nil); w.Code != 409 {
		t.Fatal("ambiguous label accepted", w.Code)
	}
	if w := driverCall(t, a, "GET", "/api/driver/live-bus?vehicle_id=B123&source_id=feed", "driver", "secret", nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	old := event
	old.ObservedAt = time.Now().Add(-2 * time.Minute)
	a.engine.Vehicles["feed/"+input.VehicleID] = old
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", input); w.Code != 409 {
		t.Fatal("stale feed accepted at start", w.Code)
	}
	a.engine.Vehicles["feed/"+input.VehicleID] = event
	// Two demos may observe the same bus, but a phone cannot own two sessions.
	first := startFollowForTest(t, a, input)
	input.RequestID = "another-start"
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", input); w.Code != 409 {
		t.Fatal("phone acquired two sessions", w.Code)
	}
	if w := driverCall(t, a, "POST", "/api/driver/session/"+first.ID+"/end", "driver", "secret", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	input.Follow.Trip.TripID = "changed-before-start"
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", input); w.Code != 409 {
		t.Fatal("stale trip preview accepted", w.Code)
	}
}

func TestLiveFollowVancouverOvernightTripChoice(t *testing.T) {
	a, _, event := followFixture(t)
	d := a.engine.Dataset
	zone, _ := time.LoadLocation("America/Vancouver")
	local := time.Now().In(zone)
	date := local.AddDate(0, 0, -1).Format("2006-01-02")
	d.Agencies["a"] = gtfs.Agency{ID: "a", Timezone: zone.String()}
	d.Start, d.End = date, local.Format("2006-01-02")
	d.Calendars["daily"] = gtfs.Calendar{ID: "daily", Start: d.Start, End: d.End, Days: [7]bool{true, true, true, true, true, true, true}}
	first, last := 25*3600, 26*3600
	d.Trips["t"].Stops[0].Arrival, d.Trips["t"].Stops[1].Arrival = &first, &last
	event.Position.Trip.ServiceDate = date
	a.engine.Vehicles["feed/"+event.Position.VehicleID] = event
	w := driverCall(t, a, "GET", "/api/driver/live-bus?vehicle_id=B123", "driver", "secret", nil)
	var preview struct {
		Date   string     `json:"service_date"`
		Choice tripChoice `json:"choice"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil || w.Code != 200 || preview.Date != date || preview.Choice.Departure != "25:00:00" {
		t.Fatal("Vancouver service date or scheduled departure changed", w.Body.String(), err)
	}
}
