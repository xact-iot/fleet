package busconfig

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestEnrollmentMigrationPreservesCredentialsAndTripAssignments(t *testing.T) {
	ctx := context.Background()
	dsn := "sqlite:" + filepath.Join(t.TempDir(), "bus.db")
	store, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Reconstruct a version-1 database with a bus-bound phone enrollment.
	if _, err := store.Exec(ctx, `DELETE FROM schema_migration WHERE version=2`); err != nil {
		t.Fatal(err)
	}
	old := `{"id":"phone","token_hash":"keep-token-hash","source_id":"mobile","vehicle_id":"old-bus","enabled":true,"extra":"keep"}`
	assignment := `{"id":"trip","reporter_id":"phone","vehicle_id":"old-bus","trip":{"trip_id":"scheduled"}}`
	session := `{"id":"session","reporter_id":"phone","assignment":{"vehicle_id":"old-bus"}}`
	for kind, value := range map[string]string{"reporter": old, "assignment": assignment, "driver_session": session} {
		if _, err := store.Exec(ctx, `INSERT INTO config_value(kind,id,data) VALUES(?,?,?)`, kind, "phone", value); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()
	store, err = Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	values, err := store.Values(ctx, "reporter")
	if err != nil {
		t.Fatal(err)
	}
	var migrated map[string]any
	if err := json.Unmarshal(values["phone"], &migrated); err != nil {
		t.Fatal(err)
	}
	if _, exists := migrated["vehicle_id"]; exists {
		t.Fatal("migration retained permanent bus binding")
	}
	if migrated["token_hash"] != "keep-token-hash" || migrated["source_id"] != "mobile" || migrated["enabled"] != true || migrated["extra"] != "keep" {
		t.Fatal("migration changed phone credentials or metadata")
	}
	for kind, expected := range map[string]string{"assignment": assignment, "driver_session": session} {
		values, err := store.Values(ctx, kind)
		if err != nil || string(values["phone"]) != expected {
			t.Fatalf("migration changed %s: %s, %v", kind, values["phone"], err)
		}
	}
	first := string(values["phone"])
	store.Close()
	store, err = Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	values, err = store.Values(ctx, "reporter")
	if err != nil || string(values["phone"]) != first {
		t.Fatal("reopening changed migrated enrollment")
	}
	var count int
	if err := store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migration WHERE version=2`).Scan(&count); err != nil || count != 1 {
		t.Fatal("migration was not recorded exactly once")
	}
}
