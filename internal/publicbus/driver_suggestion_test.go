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

func suggestionFixture(t *testing.T) (*App, time.Time, driverSuggestionInput) {
	t.Helper()
	a, _ := driverFixture(t)
	now := time.Date(2026, 10, 11, 10, 0, 0, 0, time.UTC)
	d := a.engine.Dataset
	d.Agencies["a"] = gtfs.Agency{ID: "a", Timezone: "UTC"}
	d.Calendars["daily"] = gtfs.Calendar{ID: "daily", Start: "2026-10-01", End: "2026-10-31", Days: [7]bool{true, true, true, true, true, true, true}}
	d.Routes["other"] = gtfs.Route{ID: "other", ShortName: "2"}
	d.Stops["far"] = gtfs.Stop{ID: "far", Lat: 16.3, Lon: -61.4}
	d.Trips = map[string]*gtfs.Trip{}
	addSuggestionTrip(a, "near-time", "r", "far", 10*3600)
	addSuggestionTrip(a, "near-stop", "other", "s1", 10*3600+600)
	return a, now, driverSuggestionInput{VehicleID: "bus1"}
}

func addSuggestionTrip(a *App, id, route, origin string, first int) {
	last := first + 1200
	a.engine.Dataset.Trips[id] = &gtfs.Trip{ID: id, RouteID: route, ServiceID: "daily", Stops: []gtfs.StopTime{{StopID: origin, Sequence: 1, Arrival: &first}, {StopID: "s2", Sequence: 2, Arrival: &last}}}
}

func suggestForTest(t *testing.T, a *App, in driverSuggestionInput, now time.Time, sessions map[string]driverSession) driverSuggestionResult {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	result, err := a.suggestDriverTripLocked(a.reporters["driver"], in, now, sessions)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestDriverSuggestionPrioritiesAndOverrides(t *testing.T) {
	a, now, in := suggestionFixture(t)
	assertTrip := func(want string, result driverSuggestionResult) {
		t.Helper()
		if result.Choice == nil || result.Choice.Trip.TripID != want {
			t.Fatalf("want %s, got %+v", want, result)
		}
	}
	assertTrip("near-time", suggestForTest(t, a, in, now, nil))
	ended := now.Add(-time.Hour)
	sessions := map[string]driverSession{"old": {ReporterID: "driver", EndedAt: &ended, Assignment: Assignment{VehicleID: "bus1", Trip: businput.TripRef{RouteID: "other"}}}}
	assertTrip("near-stop", suggestForTest(t, a, in, now, sessions))
	in.Lat, in.Lon, in.Accuracy, in.ObservedAt = 15.3, -61.4, 5, now
	assertTrip("near-stop", suggestForTest(t, a, in, now, nil))
	for _, invalidGPS := range []driverSuggestionInput{
		{VehicleID: "bus1", Lat: 15.3, Lon: -61.4, Accuracy: 5, ObservedAt: now.Add(-2 * time.Minute)},
		{VehicleID: "bus1", Lat: 15.3, Lon: -61.4, Accuracy: 200, ObservedAt: now},
	} {
		assertTrip("near-time", suggestForTest(t, a, invalidGPS, now, nil))
	}
	ref := businput.TripRef{TripID: "near-time", RouteID: "r", ServiceDate: "2026-10-11"}
	a.assignments["dispatch"] = Assignment{ID: "dispatch", VehicleID: "bus1", ReporterID: "driver", Trip: ref, ValidFrom: now.Add(-time.Hour), ValidTo: now.Add(time.Hour)}
	result := suggestForTest(t, a, in, now, nil)
	assertTrip("near-time", result)
	if !strings.Contains(result.Reason, "assignment") {
		t.Fatal(result.Reason)
	}
	delete(a.assignments, "dispatch")
	in.RouteID, in.Date = "r", "2026-10-11"
	assertTrip("near-time", suggestForTest(t, a, in, now, sessions))
	in.Date = "2026-10-12"
	if result := suggestForTest(t, a, in, now, sessions); result.Choice != nil || result.ServiceDate != in.Date {
		t.Fatalf("explicit future date replaced: %+v", result)
	}
}

func TestDriverSuggestionExcludesUnavailableTrips(t *testing.T) {
	for _, kind := range []string{"completed", "disabled", "calendar exception", "non-exact frequency", "bus conflict", "trip conflict", "reporter conflict", "outside window"} {
		t.Run(kind, func(t *testing.T) {
			a, now, in := suggestionFixture(t)
			delete(a.engine.Dataset.Trips, "near-stop")
			ref := businput.TripRef{TripID: "near-time", RouteID: "r", ServiceDate: "2026-10-11"}
			switch kind {
			case "completed":
				a.engine.Completed[ref.Key()] = true
			case "disabled":
				a.routeOverrides["r"] = Override{Enabled: false}
			case "calendar exception":
				a.engine.Dataset.Exceptions = []gtfs.Exception{{ServiceID: "daily", Date: in.Date, Added: false}, {ServiceID: "daily", Date: ref.ServiceDate, Added: false}}
			case "non-exact frequency":
				a.engine.Dataset.Frequencies = []gtfs.Frequency{{TripID: "near-time", Start: 36000, End: 38000, Headway: 600, Exact: false}}
			case "bus conflict", "trip conflict", "reporter conflict":
				other := Assignment{ID: "other", VehicleID: "bus1", ReporterID: "another", Trip: ref, ValidFrom: now.Add(-time.Hour), ValidTo: now.Add(time.Hour)}
				if kind == "bus conflict" {
					other.Trip.TripID = "another-trip"
				}
				if kind == "trip conflict" {
					other.VehicleID = "bus2"
				}
				if kind == "reporter conflict" {
					other.VehicleID, other.ReporterID, other.Trip.TripID = "bus2", "driver", "another-trip"
				}
				a.assignments[other.ID] = other
			case "outside window":
				now = now.Add(-3 * time.Hour)
			}
			if result := suggestForTest(t, a, in, now, nil); result.Choice != nil {
				t.Fatalf("unavailable trip suggested: %+v", result)
			}
		})
	}
}

func TestDriverSuggestionOvernightAndExactFrequency(t *testing.T) {
	a, _, in := suggestionFixture(t)
	a.engine.Dataset.Trips = map[string]*gtfs.Trip{}
	addSuggestionTrip(a, "overnight", "r", "s1", 25*3600)
	now := time.Date(2026, 10, 12, 1, 0, 0, 0, time.UTC)
	result := suggestForTest(t, a, in, now, nil)
	if result.Choice == nil || result.ServiceDate != "2026-10-11" || result.Choice.Departure != "25:00:00" {
		t.Fatalf("overnight date lost: %+v", result)
	}
	// Agency date differs from UTC, and the exact frequency start stays explicit.
	a.engine.Dataset.Agencies["a"] = gtfs.Agency{ID: "a", Timezone: "America/Dominica"}
	a.engine.Dataset.Frequencies = []gtfs.Frequency{{TripID: "overnight", Start: 25 * 3600, End: 26 * 3600, Headway: 600, Exact: true}}
	now = time.Date(2026, 10, 12, 5, 10, 0, 0, time.UTC)
	result = suggestForTest(t, a, in, now, nil)
	if result.Choice == nil || result.ServiceDate != "2026-10-11" || result.Choice.Trip.StartTime != "25:10:00" || result.Choice.DepartureAt != now.UnixMilli() {
		t.Fatalf("frequency instance lost: %+v", result)
	}
}

func TestDriverSuggestionPartialRouteWithoutDeparture(t *testing.T) {
	a, now, in := suggestionFixture(t)
	a.engine.Dataset.Trips = map[string]*gtfs.Trip{}
	delete(a.engine.Dataset.Routes, "other")
	result := suggestForTest(t, a, in, now, nil)
	if result.Choice != nil || result.RouteID != "r" || result.ServiceDate != "2026-10-11" {
		t.Fatalf("single route/date not inferred: %+v", result)
	}
}

func TestDriverSuggestionEndpointIsAuthenticatedAndReadOnly(t *testing.T) {
	a, _ := driverFixture(t)
	for _, test := range []struct {
		path, secret string
		code         int
	}{
		{"/api/driver/suggestion?vehicle_id=bus1", "wrong", 401},
		{"/api/driver/suggestion?vehicle_id=bad%20bus", "secret", 400},
		{"/api/driver/suggestion?vehicle_id=bus1&date=wrong", "secret", 400},
		{"/api/driver/suggestion?vehicle_id=bus1", "secret", 200},
	} {
		w := driverCall(t, a, "GET", test.path, "driver", test.secret, nil)
		if w.Code != test.code {
			t.Fatal(test.path, w.Code, w.Body.String())
		}
		if test.code == 200 {
			var result driverSuggestionResult
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Choice == nil {
				t.Fatal(w.Body.String())
			}
		}
	}
	sessions, err := decodeValues[driverSession](context.Background(), a.Store, "driver_session")
	if err != nil || len(sessions) != 0 || len(a.assignments) != 0 || len(a.engine.Tracks) != 0 {
		t.Fatal("suggestion created a session, assignment or live bus", err)
	}
}
