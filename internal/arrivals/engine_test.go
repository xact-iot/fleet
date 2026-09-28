package arrivals

import (
	"context"
	"fleet-tracking/internal/busconfig"
	"os"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func sec(v int) *int { return &v }
func fixture() *gtfs.Dataset {
	return &gtfs.Dataset{
		Start: "2026-09-01", End: "2026-12-31", Agencies: map[string]gtfs.Agency{"a": {ID: "a", Timezone: "America/Vancouver"}},
		Routes:    map[string]gtfs.Route{"r": {ID: "r", ShortName: "1"}},
		Stops:     map[string]gtfs.Stop{"s1": {ID: "s1", Lat: 49.28, Lon: -123.12}, "s2": {ID: "s2", Lat: 49.29, Lon: -123.11}},
		Trips:     map[string]*gtfs.Trip{"t": {ID: "t", RouteID: "r", ServiceID: "daily", Headsign: "Terminal", Stops: []gtfs.StopTime{{StopID: "s1", Sequence: 1, Arrival: sec(10 * 3600), Departure: sec(10 * 3600)}, {StopID: "s2", Sequence: 2, Arrival: sec(10*3600 + 20*60), Departure: sec(10*3600 + 20*60)}}}},
		Calendars: map[string]gtfs.Calendar{"daily": {ID: "daily", Start: "2026-09-01", End: "2026-12-31", Days: [7]bool{true, true, true, true, true, true, true}}},
	}
}
func TestSchedulePhoneEstimateAndFallback(t *testing.T) {
	d := fixture()
	e := New(d)
	loc, _ := d.Timezone()
	now := time.Date(2026, 9, 28, 10, 5, 0, 0, loc)
	enabled := func(string, string) bool { return true }
	board := e.Boards(now, enabled)
	if len(board["s2"]["r"]) != 1 || board["s2"]["r"][0].Minutes != 15 || board["s2"]["r"][0].Source != "scheduled" {
		t.Fatalf("unexpected schedule: %#v", board["s2"]["r"])
	}
	ref := businput.TripRef{TripID: "t", ServiceDate: "2026-09-28"}
	e.Apply(businput.Event{Version: 1, ID: "p1", Source: "phone", Epoch: "e", Sequence: 1, Type: "vehicle_observation", ObservedAt: now, EntityID: "bus1", Position: &businput.Position{VehicleID: "bus1", Lat: 49.285, Lon: -123.115, Trip: ref}})
	board = e.Boards(now, enabled)
	if len(board["s2"]["r"]) != 1 || (board["s2"]["r"][0].Minutes < 10 || board["s2"]["r"][0].Minutes > 11) || board["s2"]["r"][0].Source != "estimated" {
		t.Fatalf("unexpected phone estimate: %#v", board["s2"]["r"])
	}
	later := now.Add(2 * time.Minute)
	board = e.Boards(later, enabled)
	if board["s2"]["r"][0].Source != "scheduled" || board["s2"]["r"][0].Minutes != 13 {
		t.Fatalf("stale position should fall back to schedule: %#v", board["s2"]["r"])
	}
}
func TestCancellationSuppressesTrip(t *testing.T) {
	d := fixture()
	e := New(d)
	loc, _ := d.Timezone()
	now := time.Date(2026, 9, 28, 10, 5, 0, 0, loc)
	e.Apply(businput.Event{Version: 1, ID: "cancel", Source: "provider", Epoch: "e", Type: "trip_update", ObservedAt: now, Update: &businput.TripUpdate{Trip: businput.TripRef{TripID: "t", ServiceDate: "2026-09-28", Relationship: "CANCELED"}}})
	if got := e.Boards(now, func(string, string) bool { return true })["s2"]["r"]; len(got) != 0 {
		t.Fatalf("canceled trip shown: %#v", got)
	}
}

// Run with PUBLIC_BUS_TEST_DATABASE_URL to profile a real imported feed.
func BenchmarkFullFeedBoards(b *testing.B) {
	dsn := os.Getenv("PUBLIC_BUS_TEST_DATABASE_URL")
	if dsn == "" {
		b.Skip("set PUBLIC_BUS_TEST_DATABASE_URL")
	}
	store, err := busconfig.Open(context.Background(), dsn)
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	var id string
	if err = store.DB.QueryRow("SELECT id FROM dataset LIMIT 1").Scan(&id); err != nil {
		b.Fatal(err)
	}
	d, err := store.Dataset(context.Background(), id)
	if err != nil {
		b.Fatal(err)
	}
	e := New(d)
	now := time.Now()
	allow := func(string, string) bool { return true }
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = e.Boards(now, allow)
	}
}
