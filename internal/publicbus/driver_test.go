package publicbus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func driverCall(t *testing.T, a *App, method, path, device, secret string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("X-Device-ID", device)
	r.Header.Set("Authorization", "Bearer "+secret)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}
func driverFixture(t *testing.T) (*App, driverStartInput) {
	t.Helper()
	a, now := lifecycleApp(t)
	// Remove dispatcher assignment to exercise driver-created assignments.
	_, err := a.Store.Exec(context.Background(), `DELETE FROM config_value WHERE kind='assignment'`)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, driverStartInput{RequestID: "start1", DriverID: "employee42", VehicleID: "bus1", DatasetID: a.engine.Dataset.ID, Trip: businput.TripRef{TripID: "t", RouteID: "r", ServiceDate: now.Format("2006-01-02")}}
}
func TestDriverJourneyAndRecovery(t *testing.T) {
	a, input := driverFixture(t)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		return driverCall(t, a, method, path, "driver", "secret", body)
	}
	for _, path := range []string{"/api/driver/bootstrap", "/api/driver/departures?date=" + input.Trip.ServiceDate + "&route_id=r", "/api/driver/trip?dataset_id=" + input.DatasetID + "&trip_id=t&date=" + input.Trip.ServiceDate} {
		w := call("GET", path, nil)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	w := call("POST", "/api/driver/start", input)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var s driverSession
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.DriverID != "employee42" || s.Assignment.VehicleID != "bus1" {
		t.Fatalf("bad session: %#v", s)
	}
	// Lost response and app/server restart recover the same session.
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	retry := call("POST", "/api/driver/start", input)
	if retry.Code != 200 || retry.Body.String() != w.Body.String() {
		t.Fatalf("non-idempotent start: %s", retry.Body.String())
	}
	boot := call("GET", "/api/driver/bootstrap", nil)
	var b struct {
		Session *driverSession `json:"session"`
	}
	json.Unmarshal(boot.Body.Bytes(), &b)
	if b.Session == nil || b.Session.ID != s.ID {
		t.Fatal("session not recovered")
	}
	// Feed a phone-format observation through the same application consumer.
	at := time.Now().UTC()
	event := businput.Event{Version: 1, ID: "gps1", Source: "phone", Epoch: s.ID, Sequence: 1, Type: "vehicle_observation", ObservedAt: at, Position: &businput.Position{VehicleID: "bus1", AssignmentID: s.Assignment.ID, Lat: 15.302, Lon: -61.398}}
	raw, _ := json.Marshal(businput.Batch{Version: 1, ID: "gps1", Events: []businput.Event{event}})
	if reply := a.Accept(context.Background(), "phone", raw, at); !reply.OK {
		t.Fatal(reply.Error)
	}
	status := call("GET", "/api/driver/session/"+s.ID, nil)
	var feedback struct {
		State string `json:"state"`
		Delay *int   `json:"delay_seconds"`
	}
	json.Unmarshal(status.Body.Bytes(), &feedback)
	if feedback.State != "active" || feedback.Delay == nil {
		t.Fatalf("missing signed feedback: %s", status.Body.String())
	}
	// Stale/unmatched estimates must not appear as current adherence.
	a.mu.Lock()
	track := a.engine.Tracks["phone/bus1"]
	track.ObservedAt = at.Add(-2 * time.Minute)
	a.mu.Unlock()
	stale := call("GET", "/api/driver/session/"+s.ID, nil)
	json.Unmarshal(stale.Body.Bytes(), &feedback)
	if feedback.State != "stale" || feedback.Delay != nil {
		t.Fatalf("stale delay: %s", stale.Body.String())
	}
	ended := call("POST", "/api/driver/session/"+s.ID+"/end", nil)
	if ended.Code != 200 {
		t.Fatal(ended.Code, ended.Body.String())
	}
	again := call("POST", "/api/driver/session/"+s.ID+"/end", nil)
	if again.Body.String() != ended.Body.String() {
		t.Fatal("end retry changed result")
	}
	if !a.engine.Completed[input.Trip.Key()] || track.State != "completed" {
		t.Fatal("end did not retire trip")
	}
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !a.engine.Completed[input.Trip.Key()] {
		t.Fatal("completion lost after reload")
	}
	// Old phone positions cannot reopen a driver-completed trip.
	event.ID = "gps2"
	event.ObservedAt = time.Now().UTC()
	raw, _ = json.Marshal(businput.Batch{Version: 1, ID: "gps2", Events: []businput.Event{event}})
	a.Accept(context.Background(), "phone", raw, time.Now())
	if a.engine.Tracks["phone/bus1"].Active() {
		t.Fatal("completed trip reopened")
	}
	input.RequestID = "start2"
	if w := call("POST", "/api/driver/start", input); w.Code != 409 {
		t.Fatal("completed trip selectable", w.Code)
	}
}
func TestDriverAuthorizationAndConflicts(t *testing.T) {
	a, input := driverFixture(t)
	if w := driverCall(t, a, "GET", "/api/driver/bootstrap", "driver", "bad", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	bad := input
	bad.VehicleID = "another-bus"
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", bad); w.Code != 400 {
		t.Fatal(w.Code)
	}
	bad = input
	bad.DatasetID = "old-dataset"
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", bad); w.Code != 409 {
		t.Fatal(w.Code)
	}
	bad = input
	bad.Trip.RouteID = "wrong"
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", bad); w.Code != 409 {
		t.Fatal(w.Code)
	}
	a.mu.Lock()
	a.reporters["second"] = Reporter{ID: "second", SourceID: "phone", VehicleID: "bus2", TokenHash: SecretHash("other"), Enabled: true}
	a.mu.Unlock()
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", input); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// Other enrolled devices cannot read or end this driver's session.
	for _, action := range []struct{ method, path string }{{"GET", "/api/driver/session/start1"}, {"POST", "/api/driver/session/start1/end"}} {
		if w := driverCall(t, a, action.method, action.path, "second", "other", nil); w.Code != 404 {
			t.Fatal(w.Code)
		}
	}
	bad = input
	bad.RequestID = "second-start"
	bad.VehicleID = "bus2"
	if w := driverCall(t, a, "POST", "/api/driver/start", "second", "other", bad); w.Code != 409 {
		t.Fatal("trip claimed twice", w.Code)
	}
	bad = input
	bad.DriverID = "changed"
	if w := driverCall(t, a, "POST", "/api/driver/start", "driver", "secret", bad); w.Code != 409 {
		t.Fatal("request reused", w.Code)
	}
}
func TestConcurrentDriverStartsClaimDepartureOnce(t *testing.T) {
	a, input := driverFixture(t)
	a.mu.Lock()
	a.reporters["second"] = Reporter{ID: "second", SourceID: "phone", VehicleID: "bus2", TokenHash: SecretHash("other"), Enabled: true}
	a.mu.Unlock()
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := input
			v.RequestID = fmt.Sprintf("request%d", i)
			device, secret := "driver", "secret"
			if i == 1 {
				device, secret = "second", "other"
				v.VehicleID = "bus2"
			}
			codes <- driverCall(t, a, "POST", "/api/driver/start", device, secret, v).Code
		}(i)
	}
	wg.Wait()
	close(codes)
	success, conflict := 0, 0
	for code := range codes {
		if code == 200 {
			success++
		}
		if code == 409 {
			conflict++
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("claims: success=%d conflict=%d", success, conflict)
	}
}
func TestDriverTripUsesSelectedBranchAndExtendedServiceTime(t *testing.T) {
	a, input := driverFixture(t)
	a.mu.Lock()
	d := a.engine.Dataset
	first, last := 25*3600, 26*3600
	d.Trips["overnight"] = &gtfs.Trip{ID: "overnight", RouteID: "r", ServiceID: "daily", Stops: []gtfs.StopTime{{StopID: "s1", Arrival: &first}, {StopID: "s2", Arrival: &last}}, ShapeID: "branch"}
	d.Shapes["branch"] = []gtfs.Point{{Lat: 10, Lon: 20}, {Lat: 11, Lon: 21}}
	a.mu.Unlock()
	w := driverCall(t, a, http.MethodGet, "/api/driver/trip?dataset_id="+input.DatasetID+"&trip_id=overnight&date="+input.Trip.ServiceDate, "driver", "secret", nil)
	var geometry struct {
		Path [][2]float64 `json:"path"`
	}
	json.Unmarshal(w.Body.Bytes(), &geometry)
	if w.Code != 200 || len(geometry.Path) != 2 || geometry.Path[0][0] != 10 {
		t.Fatal("wrong branch", w.Body.String())
	}
	w = driverCall(t, a, "GET", "/api/driver/departures?date="+input.Trip.ServiceDate+"&route_id=r", "driver", "secret", nil)
	var page struct {
		Rows []tripChoice `json:"rows"`
	}
	json.Unmarshal(w.Body.Bytes(), &page)
	found := false
	for _, row := range page.Rows {
		if row.Trip.TripID == "overnight" {
			found = row.Departure == "25:00:00"
		}
	}
	if !found {
		t.Fatal("extended GTFS departure missing", w.Body.String())
	}
}

func TestDriverEndDoesNotCompleteExpiredAssignment(t *testing.T) {
	app, input := driverFixture(t)
	w := driverCall(t, app, "POST", "/api/driver/start", "driver", "secret", input)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var s driverSession
	json.Unmarshal(w.Body.Bytes(), &s)
	app.mu.Lock()
	assignment := app.assignments[s.Assignment.ID]
	expired := time.Now().Add(-time.Second)
	assignment.ValidTo = expired
	app.assignments[assignment.ID] = assignment
	app.mu.Unlock()
	w = driverCall(t, app, "POST", "/api/driver/session/"+s.ID+"/end", "driver", "secret", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if app.engine.Completed[input.Trip.Key()] {
		t.Fatal("expired trip marked completed")
	}
	if !app.assignments[assignment.ID].ValidTo.Equal(expired) {
		t.Fatal("expiry extended by late end")
	}
}
