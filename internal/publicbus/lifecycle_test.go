package publicbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func lifecycleApp(t *testing.T) (*App, time.Time) {
	t.Helper()
	app := testApp(t, "production")
	now := time.Now().UTC().Truncate(time.Second)
	date := now.Format("2006-01-02")
	first := now.Hour()*3600 + now.Minute()*60 + now.Second()
	last := first + 1200
	d := &gtfs.Dataset{SHA256: "lifecycle", Start: date, End: date, Agencies: map[string]gtfs.Agency{"a": {ID: "a", Timezone: "UTC"}}, Routes: map[string]gtfs.Route{"r": {ID: "r", ShortName: "1"}}, Stops: map[string]gtfs.Stop{"s1": {ID: "s1", Name: "First", Lat: 15.3, Lon: -61.4}, "s2": {ID: "s2", Name: "Terminal", Lat: 15.31, Lon: -61.39}}, Trips: map[string]*gtfs.Trip{"t": {ID: "t", RouteID: "r", ServiceID: "daily", ShapeID: "shape", Stops: []gtfs.StopTime{{StopID: "s1", Sequence: 1, Arrival: &first}, {StopID: "s2", Sequence: 2, Arrival: &last}}}}, Shapes: map[string][]gtfs.Point{"shape": {{Lat: 15.3, Lon: -61.4}, {Lat: 15.31, Lon: -61.39}}}, Calendars: map[string]gtfs.Calendar{"daily": {ID: "daily", Start: date, End: date, Days: [7]bool{true, true, true, true, true, true, true}}}}
	ctx := context.Background()
	if _, err := app.Store.SaveDataset(ctx, d, gtfs.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Store.Exec(ctx, `UPDATE configuration SET active_dataset=? WHERE id=1`, d.ID); err != nil {
		t.Fatal(err)
	}
	ref := businput.TripRef{TripID: "t", RouteID: "r", ServiceDate: date}
	if err := app.Bootstrap(ctx, Bootstrap{Sources: []Source{{ID: "phone", Kind: "mobile", Purpose: "production", Enabled: true, MaxAgeSeconds: 90}}, Reporters: []Reporter{{ID: "driver", SourceID: "phone", VehicleID: "bus1", TokenHash: SecretHash("secret"), Enabled: true}}, Assignments: []Assignment{{ID: "a1", VehicleID: "bus1", ReporterID: "driver", Trip: ref, ValidFrom: now.Add(-time.Hour), ValidTo: now.Add(4 * time.Hour)}}}); err != nil {
		t.Fatal(err)
	}
	if err := app.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	return app, now
}
func phoneBatch(at time.Time, fraction float64, id string) []byte {
	raw, _ := json.Marshal(businput.Batch{Version: 1, ID: id, Events: []businput.Event{{Version: 1, ID: id, Source: "phone", Epoch: "driver", Type: "vehicle_observation", ObservedAt: at, Position: &businput.Position{VehicleID: "bus1", AssignmentID: "a1", Lat: 15.3 + .01*fraction, Lon: -61.4 + .01*fraction}}}})
	return raw
}

type retryDeletePublisher struct {
	recordingPublisher
	fail bool
}

func (p *retryDeletePublisher) DeleteDevice(ctx context.Context, typ, id string) error {
	if p.fail {
		return errors.New("delete unavailable")
	}
	return p.recordingPublisher.DeleteDevice(ctx, typ, id)
}
func TestPhoneLifecycleDeleteRetryAndRecreation(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	pub := &retryDeletePublisher{}
	app.Publisher = pub
	raw := phoneBatch(now, .2, "first")
	if r := app.Accept(ctx, "phone", raw, now); !r.OK {
		t.Fatal(r.Error)
	}
	first := app.engine.Tracks["phone/bus1"].DeviceName
	firstSession := app.engine.Tracks["phone/bus1"].Session
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if r := app.Accept(ctx, "phone", raw, now.Add(50*time.Minute)); !r.OK {
		t.Fatal(r.Error)
	}
	pub.fail = true
	if err := app.Publish(ctx, now.Add(time.Hour)); err == nil {
		t.Fatal("delete failure ignored")
	}
	var count int
	app.Store.DB.QueryRow(`SELECT COUNT(*) FROM device_sync_state WHERE device_type=? AND device_id=?`, busDeviceType, first).Scan(&count)
	if count != 1 {
		t.Fatal("failed delete lost retry state")
	}
	pub.fail = false
	if err := app.Publish(ctx, now.Add(time.Hour+time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(pub.deleted) != 1 || pub.deleted[0] != busDeviceType+"/"+first {
		t.Fatalf("wrong deleted device: %v", pub.deleted)
	}
	if r := app.Accept(ctx, "phone", phoneBatch(now.Add(time.Hour+2*time.Second), .3, "new"), now.Add(time.Hour+2*time.Second)); !r.OK {
		t.Fatal(r.Error)
	}
	if app.engine.Tracks["phone/bus1"].DeviceName != first || app.engine.Tracks["phone/bus1"].Session == firstSession {
		t.Fatal("vehicle name must stay stable while the session changes")
	}
	if err := app.Publish(ctx, now.Add(time.Hour+2*time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, s := range app.Snapshots(now.Add(time.Hour + 2*time.Second)) {
		if s.Type == busDeviceType && s.Groups["status"]["route_id"] != "r" {
			t.Fatal("phone-supplied trip was not resolved from assignment")
		}
	}
}
func TestCompletedPhoneTripSurvivesRestartWithoutPositions(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	app.Publisher = &recordingPublisher{}
	for i, f := range []float64{.1, .3, .7, 1, 1, 1, 1} {
		at := now.Add(time.Duration(i) * 30 * time.Second)
		if r := app.Accept(ctx, "phone", phoneBatch(at, f, at.String()), at); !r.OK {
			t.Fatal(r.Error)
		}
	}
	if err := app.Publish(ctx, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(ctx, app.Store, app.Tenant, app.Scope, app.Environment)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if len(restarted.engine.Vehicles) != 0 || len(restarted.engine.Estimates) != 0 || !restarted.engine.Completed[app.assignments["a1"].Trip.Key()] {
		t.Fatal("restart lost completion or restored live positions")
	}
	at := now.Add(4 * time.Minute)
	if r := restarted.Accept(ctx, "phone", phoneBatch(at, .99, "late"), at); !r.OK {
		t.Fatal(r.Error)
	}
	if len(restarted.engine.Vehicles) != 0 {
		t.Fatal("completed instance reopened after restart")
	}
}
func TestStartupDeletesPreviousDevicesAndBufferedBatchesStayHistorical(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	app.Publisher = &recordingPublisher{}
	app.Accept(ctx, "phone", phoneBatch(now, .2, "first"), now)
	first := app.engine.Tracks["phone/bus1"].DeviceName
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(ctx, app.Store, app.Tenant, app.Scope, app.Environment)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	pub := &recordingPublisher{}
	restarted.Publisher = pub
	if err := restarted.Publish(ctx, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(pub.deleted) != 1 || pub.deleted[0] != busDeviceType+"/"+first {
		t.Fatal("startup left old bus in RTDB")
	}
	restarted.Accept(ctx, "phone", phoneBatch(now.Add(time.Second), .3, "buffered"), now.Add(3*time.Minute))
	if len(restarted.engine.Vehicles) != 0 {
		t.Fatal("old buffered batch activated a bus")
	}
}
func TestAssignmentsRequireUniqueTripInstanceAndCanonicalRoute(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	state, err := app.Store.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reporter := Reporter{ID: "driver2", SourceID: "phone", VehicleID: "bus2", TokenHash: SecretHash("second"), Enabled: true}
	if _, err = app.Store.Mutate(ctx, "system", "enroll", "enroll", state.Revision, "test", func(tx *sql.Tx, _ int64) (any, error) {
		return nil, app.Store.SetValue(ctx, tx, "reporter", reporter.ID, reporter)
	}); err != nil {
		t.Fatal(err)
	}
	if err = app.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	state, _ = app.Store.State(ctx)
	a := Assignment{ID: "second", VehicleID: "bus2", ReporterID: "driver2", Trip: businput.TripRef{TripID: "t", ServiceDate: now.Format("2006-01-02")}, ValidFrom: now.Add(-time.Minute), ValidTo: now.Add(time.Hour)}
	raw, _ := json.Marshal(a)
	if _, err = app.mutate(ctx, "set_assignment", Request{ID: "conflict", Revision: &state.Revision, Payload: raw}, "operator", state); err == nil {
		t.Fatal("second production bus assigned same instance")
	}
	ref, _, ok := arrivals.NormalizeTrip(app.engine.Dataset, a.Trip)
	if !ok || ref.RouteID != "r" {
		t.Fatal("route not normalized")
	}
	a.Trip.RouteID = "wrong"
	raw, _ = json.Marshal(a)
	if _, err = app.mutate(ctx, "set_assignment", Request{ID: "route", Revision: &state.Revision, Payload: raw}, "operator", state); err == nil {
		t.Fatal("conflicting route accepted")
	}
}

func TestRestartMayReacceptRecentEventButInProcessRetryIsDuplicate(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	raw := phoneBatch(now, .2, "first")
	if r := app.Accept(ctx, "phone", raw, now); !r.OK {
		t.Fatal(r.Error)
	}
	restarted, err := New(ctx, app.Store, app.Tenant, app.Scope, app.Environment)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	var b businput.Batch
	json.Unmarshal(raw, &b)
	b.ID = "different-batch"
	raw, _ = json.Marshal(b)
	if r := restarted.Accept(ctx, "phone", raw, now.Add(10*time.Second)); !r.OK || r.Results[0].Status != "accepted" {
		t.Fatalf("restart acceptance: %#v", r)
	}
	if len(restarted.engine.Vehicles) != 1 {
		t.Fatal("restart did not rebuild live state from recent feed")
	}
	if r := restarted.Accept(ctx, "phone", raw, now.Add(11*time.Second)); !r.OK || r.Results[0].Status != "duplicate" {
		t.Fatalf("in-process retry: %#v", r)
	}
}
func TestCompletionFailureRollsBackMemoryAndRemainsRetryable(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	for i, f := range []float64{.1, .3, .7, 1, 1, 1} {
		at := now.Add(time.Duration(i) * 30 * time.Second)
		if r := app.Accept(ctx, "phone", phoneBatch(at, f, at.String()), at); !r.OK {
			t.Fatal(r.Error)
		}
	}
	if _, err := app.Store.Exec(ctx, `CREATE TRIGGER fail_completion BEFORE INSERT ON config_value WHEN NEW.kind='trip_completion' BEGIN SELECT RAISE(ABORT,'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	at := now.Add(3 * time.Minute)
	raw := phoneBatch(at, 1, "completion")
	if r := app.Accept(ctx, "phone", raw, at); r.OK {
		t.Fatal("completion storage failure acknowledged")
	}
	if app.engine.Tracks["phone/bus1"].State == "completed" {
		t.Fatal("failed completion did not roll back")
	}
	app.Store.Exec(ctx, `DROP TRIGGER fail_completion`)
	if r := app.Accept(ctx, "phone", raw, at); !r.OK || r.Results[0].Status != "accepted" {
		t.Fatalf("rolled-back batch was not retryable: %#v", r)
	}
	if app.engine.Tracks["phone/bus1"].State != "completed" {
		t.Fatal("retry did not complete trip")
	}
}
func TestExpiredAssignmentRetiresWithoutAnotherObservation(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	app.Accept(ctx, "phone", phoneBatch(now, .2, "first"), now)
	assignment := app.assignments["a1"]
	assignment.ValidTo = now.Add(time.Minute)
	app.assignments["a1"] = assignment
	app.Publisher = &recordingPublisher{}
	if err := app.Publish(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	track := app.engine.Tracks["phone/bus1"]
	if track.State != "inactive" || track.Reason != "assignment_ended" {
		t.Fatalf("assignment expiry: %#v", track)
	}
}

func TestSilentTerminalCompletionPersistsBeforeDeleteAndSurvivesRestart(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	pub := &recordingPublisher{}
	app.Publisher = pub
	for i, f := range []float64{.1, .35, .7, .99} {
		at := now.Add(time.Duration(i) * 30 * time.Second)
		if r := app.Accept(ctx, "phone", phoneBatch(at, f, at.String()), at); !r.OK {
			t.Fatal(r.Error)
		}
	}
	first := app.engine.Tracks["phone/bus1"].DeviceName
	if err := app.Publish(ctx, now.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Store.Exec(ctx, `CREATE TRIGGER fail_terminal_timer BEFORE INSERT ON config_value WHEN NEW.kind='trip_completion' BEGIN SELECT RAISE(ABORT,'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	at := now.Add(181 * time.Second)
	if err := app.Publish(ctx, at); err == nil {
		t.Fatal("timer completion storage failure ignored")
	}
	if len(pub.deleted) != 0 {
		t.Fatal("deleted before completion was durable")
	}
	if _, err := app.Store.Exec(ctx, `DROP TRIGGER fail_terminal_timer`); err != nil {
		t.Fatal(err)
	}
	if err := app.Publish(ctx, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	track := app.engine.Tracks["phone/bus1"]
	if track.State != "completed" || track.Reason != "terminal_stale" || len(pub.deleted) != 1 || pub.deleted[0] != busDeviceType+"/"+first {
		t.Fatalf("timer completion/delete: %#v %v", track, pub.deleted)
	}
	restarted, err := New(ctx, app.Store, app.Tenant, app.Scope, app.Environment)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	at = now.Add(4 * time.Minute)
	if r := restarted.Accept(ctx, "phone", phoneBatch(at, .99, "old-trip-after-restart"), at); !r.OK {
		t.Fatal(r.Error)
	}
	if len(restarted.engine.Vehicles) != 0 {
		t.Fatal("completed trip reactivated after restart")
	}
}

func TestTerminalDeadlineWakesPublisherAfterFreshnessExpiry(t *testing.T) {
	app, now := lifecycleApp(t)
	app.engine.Policy.TerminalDwell = 3 * time.Minute
	ctx := context.Background()
	for i, f := range []float64{.1, .35, .7, .99} {
		at := now.Add(time.Duration(i) * 30 * time.Second)
		if r := app.Accept(ctx, "phone", phoneBatch(at, f, at.String()), at); !r.OK {
			t.Fatal(r.Error)
		}
	}
	last := app.engine.Tracks["phone/bus1"].ObservedAt
	app.engine.Advance(last.Add(91 * time.Second))
	if app.lifecycleDue(last.Add(179 * time.Second)) {
		t.Fatal("publisher woke before terminal dwell")
	}
	if !app.lifecycleDue(last.Add(180 * time.Second)) {
		t.Fatal("stale terminal deadline did not wake publisher")
	}
}

type sessionRecordingPublisher struct {
	recordingPublisher
	retiredSessions []string
	publishedGroups []map[string]map[string]any
}

func (p *sessionRecordingPublisher) DeleteDeviceSession(ctx context.Context, typ, id, session string) error {
	p.retiredSessions = append(p.retiredSessions, session)
	return p.recordingPublisher.DeleteDevice(ctx, typ, id)
}
func (p *sessionRecordingPublisher) PublishDevice(ctx context.Context, typ, id string, groups map[string]map[string]any) error {
	raw, _ := json.Marshal(groups)
	var copied map[string]map[string]any
	json.Unmarshal(raw, &copied)
	if typ == busDeviceType {
		p.publishedGroups = append(p.publishedGroups, copied)
	}
	return p.recordingPublisher.PublishDevice(ctx, typ, id, groups)
}

func TestVehicleNameMigrationAndNewSessionFullSnapshot(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	if r := app.Accept(ctx, "phone", phoneBatch(now, .2, "initial"), now); !r.OK {
		t.Fatal(r.Error)
	}
	track := app.engine.Tracks["phone/bus1"]
	if track.DeviceName != track.VehicleID || track.DeviceName != "bus1" {
		t.Fatalf("device name is not vehicle_id: %q", track.DeviceName)
	}
	originalSession := track.Session
	previous := app.busSnapshots(now)[0]
	previous.ID = "bus_bus1_legacy_session"
	previous.Groups["meta"]["session"] = "legacy_session"
	raw, _ := json.Marshal(previous)
	if _, err := app.Store.Exec(ctx, `INSERT INTO device_sync_state(device_type,device_id,desired_json,desired_hash) VALUES(?,?,?,?)`, busDeviceType, previous.ID, string(raw), "old"); err != nil {
		t.Fatal(err)
	}
	app.runtime.set(syncKey{busDeviceType, previous.ID}, syncRecord{desired: string(raw), hash: "old"})
	pub := &sessionRecordingPublisher{}
	app.Publisher = pub
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(pub.deleted) != 1 || pub.deleted[0] != busDeviceType+"/"+previous.ID || len(pub.retiredSessions) != 1 || pub.retiredSessions[0] != "legacy_session" {
		t.Fatalf("migration retirement: %v %v", pub.deleted, pub.retiredSessions)
	}
	if len(pub.publishedGroups) != 1 || pub.publishedGroups[0]["meta"]["session"] != originalSession {
		t.Fatal("vehicle_id path did not receive current session")
	}
	// Same vehicle and coordinates, but a fresh session: unchanged values must
	// still be included so the RTDB can hydrate the new trip completely.
	app.engine.Retire("phone/bus1", "source_removed", now.Add(time.Second))
	at := now.Add(2 * time.Second)
	if r := app.Accept(ctx, "phone", phoneBatch(at, .2, "next-session"), at); !r.OK {
		t.Fatal(r.Error)
	}
	if app.engine.Tracks["phone/bus1"].DeviceName != "bus1" || app.engine.Tracks["phone/bus1"].Session == originalSession {
		t.Fatal("stable name/new session invariant failed")
	}
	if err := app.Publish(ctx, at); err != nil {
		t.Fatal(err)
	}
	if len(pub.publishedGroups) != 2 {
		t.Fatal("new session not published")
	}
	if _, ok := pub.publishedGroups[1]["meta"]["lat"]; !ok {
		t.Fatal("new session sent a delta instead of full coordinates")
	}
	if len(pub.deleted) != 1 {
		t.Fatal("trip transition deleted the reusable vehicle path")
	}
	app.engine.Retire("phone/bus1", "source_removed", at.Add(time.Second))
	finalSession := app.engine.Tracks["phone/bus1"].Session
	if err := app.Publish(ctx, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(pub.retiredSessions) != 2 || pub.retiredSessions[1] != finalSession {
		t.Fatalf("retirement did not carry current session: %v", pub.retiredSessions)
	}
}
