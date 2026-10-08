package publicbus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func TestVehiclesPublishBelowBusesAndIgnoreOldRootDevices(t *testing.T) {
	app := testApp(t, "demo")
	now := time.Now().UTC()
	app.engine = arrivals.New(&gtfs.Dataset{})
	app.sources["translink"] = Source{ID: "translink", Kind: "translink", Purpose: "demo", Enabled: true, MaxAgeSeconds: 90}
	app.engine.Apply(businput.Event{Version: 1, ID: "position", Source: "translink", Epoch: "test", Sequence: 1, Type: "vehicle_observation", ObservedAt: now, Position: &businput.Position{VehicleID: "bus1", Lat: 49.28, Lon: -123.12}})
	id := app.engine.Tracks["translink/bus1"].DeviceName
	snapshots := app.Snapshots(now)
	if len(snapshots) != 1 || snapshots[0].Type != busDeviceType || snapshots[0].ID != id {
		t.Fatalf("vehicle destination: %#v", snapshots)
	}
	if _, ok := snapshots[0].Groups["meta"]["orientation"].(float64); !ok {
		t.Fatal("bus snapshot omitted orientation")
	}
	app.engine.Apply(businput.Event{Source: "translink", Type: "vehicle_observation", ObservedAt: now.Add(time.Second), Position: &businput.Position{VehicleID: "bus1", Lat: 49.28, Lon: -123.119}})
	if heading := app.Snapshots(now)[0].Groups["meta"]["orientation"].(float64); heading < 89 || heading > 91 {
		t.Fatalf("derived orientation = %v", heading)
	}
	old := snapshot{Type: "PUBLIC_BUS", ID: id, Groups: snapshots[0].Groups}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = app.Store.Exec(ctx, `INSERT INTO device_sync_state(device_type,device_id,desired_json,desired_hash) VALUES(?,?,?,?)`, old.Type, id, string(raw), "old"); err != nil {
		t.Fatal(err)
	}
	app.runtime.set(syncKey{old.Type, id}, syncRecord{desired: string(raw), hash: "old"})
	publisher := &recordingPublisher{}
	app.Publisher = publisher
	if err = app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(publisher.devices) != 1 || publisher.devices[0] != busDeviceType+"/"+id {
		t.Fatalf("unexpected legacy publication: %#v", publisher.devices)
	}
}

func TestBusSnapshotPublishesVehicleLabelWithoutChangingDeviceName(t *testing.T) {
	app := testApp(t, "demo")
	now := time.Now().UTC()
	app.engine = arrivals.New(&gtfs.Dataset{})
	app.sources["translink"] = Source{ID: "translink", Kind: "translink", Purpose: "demo", Enabled: true, MaxAgeSeconds: 90}
	for i, label := range []string{"81207", "Bus 07 – Express", ""} {
		at := now.Add(time.Duration(i) * time.Second)
		app.engine.Apply(businput.Event{Source: "translink", Type: "vehicle_observation", ObservedAt: at, Position: &businput.Position{VehicleID: "internal-123", VehicleLabel: label, Lat: 49.28, Lon: -123.12}})
		snapshots := app.Snapshots(at)
		if len(snapshots) != 1 {
			t.Fatalf("snapshots: %#v", snapshots)
		}
		meta := snapshots[0].Groups["meta"]
		if snapshots[0].ID != "internal-123" || meta["vehicle_id"] != "internal-123" || meta["vehicle_label"] != label {
			t.Fatalf("public label and identity: %#v", snapshots[0])
		}
	}
}
