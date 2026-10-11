package gtfsrealtime

import (
	"context"
	"os"
	"testing"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/busconfig"
)

// Opt-in live smoke test; production tests do not depend on a provider key.
func TestLiveFeedMatchesCurrentSchedule(t *testing.T) {
	endpoint, dsn := os.Getenv("GTFS_RT_POSITIONS_URL"), os.Getenv("PUBLIC_BUS_TEST_DATABASE_URL")
	if endpoint == "" || dsn == "" {
		t.Skip("set GTFS_RT_POSITIONS_URL and PUBLIC_BUS_TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := busconfig.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var id string
	if err = store.DB.QueryRowContext(ctx, "SELECT id FROM dataset LIMIT 1").Scan(&id); err != nil {
		t.Fatal(err)
	}
	d, err := store.Dataset(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.Fetch(ctx, "positions")
	if err != nil {
		t.Fatal(err)
	}
	batches, err := Normalize(raw, "feed", "positions")
	if err != nil {
		t.Fatal(err)
	}
	e := arrivals.New(d)
	events := 0
	for _, b := range batches {
		for _, v := range b.Events {
			events++
			e.Apply(v)
		}
	}
	t.Logf("positions=%d matched_trip_estimates=%d", events, len(e.Estimates))
	if events == 0 || len(e.Estimates) == 0 {
		t.Fatal("live positions did not match current static trips")
	}
}
