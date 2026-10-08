package publicbus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/gtfs"
)

type acceptingPublisher struct{}

func (acceptingPublisher) PublishDevice(context.Context, string, string, map[string]map[string]any) error {
	return nil
}

type recordingPublisher struct {
	devices []string
	deleted []string
}

func (p *recordingPublisher) PublishDevice(_ context.Context, typ, id string, _ map[string]map[string]any) error {
	p.devices = append(p.devices, typ+"/"+id)
	return nil
}

func TestRoutesAndStopsBuildFromActiveDatasetAndReloadOverrides(t *testing.T) {
	ctx := context.Background()
	store, err := busconfig.Open(ctx, "sqlite:"+t.TempDir()+"/bus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	today := time.Now().UTC().Format("2006-01-02")
	d := &gtfs.Dataset{
		SHA256: "test-agencies", Start: today, End: today,
		Agencies: map[string]gtfs.Agency{"a": {ID: "a", Name: "Alpha Transit", Timezone: "UTC"}, "b": {ID: "b", Name: "Beta Bus", Timezone: "UTC"}},
		Routes:   map[string]gtfs.Route{"r1": {ID: "r1", AgencyID: "a", ShortName: "1", Color: "FF0000"}, "r2": {ID: "r2", AgencyID: "b", ShortName: "2"}},
		Stops:    map[string]gtfs.Stop{"s1": {ID: "s1", Name: "Central", Lat: 49.28, Lon: -123.12}, "s2": {ID: "s2", Name: "Harbour", Lat: 49.29, Lon: -123.11}},
		Trips: map[string]*gtfs.Trip{
			"t1": {ID: "t1", RouteID: "r1", ServiceID: "svc", ShapeID: "shape", Stops: []gtfs.StopTime{{StopID: "s1", Sequence: 1}, {StopID: "s2", Sequence: 2}}},
			"t2": {ID: "t2", RouteID: "r2", ServiceID: "svc", Stops: []gtfs.StopTime{{StopID: "s1", Sequence: 1}, {StopID: "s2", Sequence: 2}}},
		},
		Shapes: map[string][]gtfs.Point{"shape": {{Lat: 49.28, Lon: -123.12}, {Lat: 49.285, Lon: -123.115}, {Lat: 49.29, Lon: -123.11}}},
	}
	summary, err := store.SaveDataset(ctx, d, gtfs.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Exec(ctx, `UPDATE configuration SET active_dataset=? WHERE id=1`, summary.ID); err != nil {
		t.Fatal(err)
	}
	app, err := New(ctx, store, "alpha", "default", "demo")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	assertSnapshots := func(routeName string, routeCount int) {
		t.Helper()
		var routes, stops int
		for _, item := range app.Snapshots(time.Now()) {
			switch item.Type {
			case routeDeviceType:
				routes++
				if item.Groups["route"]["route_id"] == "r1" {
					g := item.Groups["route"]
					if g["name"] != routeName || g["color"] != "#FF0000" || g["zoom"] != routeAppearanceZoom || g["width"] != routeBaseWidth || len(g["coordinates"].([]float64)) != 6 {
						t.Fatalf("route tags: %#v", g)
					}
				}
			case stopDeviceType:
				stops++
				if item.Groups["meta"]["stop_id"] == "s1" {
					if !strings.Contains(item.Groups["meta"]["agency_name"].(string), "Alpha Transit, Beta Bus") ||
						!strings.Contains(item.Groups["meta"]["name"].(string), "Alpha Transit") {
						t.Fatalf("stop agency tags: %#v", item.Groups["meta"])
					}
					if route := item.Groups["route1"]; route != nil && !strings.Contains(route["name"].(string), "Transit ·") && !strings.Contains(route["name"].(string), "Bus ·") {
						t.Fatalf("stop route name lacks agency: %#v", route)
					}
				}
			}
		}
		if routes != routeCount || stops != 2 {
			t.Fatalf("got %d routes, %d stops", routes, stops)
		}
	}
	assertSnapshots("Alpha Transit · 1", 2)
	// Legacy sync records must never publish, including retirement and full
	// reconciliation, since ingest would recreate deleted top-level containers.
	legacy := []snapshot{
		{Type: "PUBLIC_BUS_ROUTE", ID: DeviceID("route", "r1"), Groups: map[string]map[string]any{"meta": {"online": true}, "route": {"width": 4}}},
		{Type: "PUBLIC_BUS_STOP", ID: DeviceID("stop", "s1"), Groups: map[string]map[string]any{"meta": {"online": true}, "status": {"active": true}}},
	}
	for _, item := range legacy {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Exec(ctx, `INSERT INTO device_sync_state(device_type,device_id,desired_json,desired_hash) VALUES(?,?,?,?)`, item.Type, item.ID, string(raw), "legacy"); err != nil {
			t.Fatal(err)
		}
		app.runtime.set(syncKey{item.Type, item.ID}, syncRecord{desired: string(raw), hash: "legacy"})
	}
	publisher := &recordingPublisher{}
	app.Publisher = publisher
	for _, now := range []time.Time{time.Now(), time.Now().Add(13 * time.Hour)} {
		if err := app.Publish(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	var publishedRoutes, publishedStops int
	for _, device := range publisher.devices {
		switch {
		case strings.HasPrefix(device, routeDeviceType+"/"):
			publishedRoutes++
		case strings.HasPrefix(device, stopDeviceType+"/"):
			publishedStops++
		default:
			t.Fatalf("unexpected device published: %s", device)
		}
	}
	if publishedRoutes == 0 || publishedStops == 0 {
		t.Fatalf("nested devices missing: %v", publisher.devices)
	}
	for _, item := range legacy {
		var raw string
		if err := store.DB.QueryRowContext(ctx, `SELECT desired_json FROM device_sync_state WHERE device_type=? AND device_id=?`, item.Type, item.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var retained snapshot
		if err := json.Unmarshal([]byte(raw), &retained); err != nil {
			t.Fatal(err)
		}
		if retained.Groups["meta"]["online"] != true {
			t.Fatalf("legacy sync record was modified: %#v", retained)
		}
	}
	shorter := routeSnapshots(d, map[string]Override{}, nil)
	for _, route := range shorter {
		if route.Groups["route"]["route_id"] == "r1" {
			route.Groups["route"]["coordinates"] = []float64{49.28, -123.12, 49.29, -123.11}
		}
	}
	if err := app.padRouteCoordinates(ctx, shorter); err != nil {
		t.Fatal(err)
	}
	for _, route := range shorter {
		if route.Groups["route"]["route_id"] == "r1" {
			coordinates := route.Groups["route"]["coordinates"].([]float64)
			if len(coordinates) != 6 || coordinates[4] != 49.29 || coordinates[5] != -123.11 {
				t.Fatalf("shortened array left stale XACT children: %v", coordinates)
			}
		}
	}
	if _, err := store.Exec(ctx, `INSERT INTO config_value(kind,id,data) VALUES('route','r1',?)`, `{"Enabled":true,"Name":"Express"}`); err != nil {
		t.Fatal(err)
	}
	if err := app.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	assertSnapshots("Alpha Transit · Express", 2)
	if _, err := store.Exec(ctx, `UPDATE config_value SET data=? WHERE kind='route' AND id='r1'`, `{"Enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if err := app.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	assertSnapshots("", 1)
	if err := app.Publish(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := app.flushRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := store.DB.QueryRowContext(ctx, `SELECT desired_json FROM device_sync_state WHERE device_type='PUBLIC_BUS.PUBLIC_BUS_ROUTE' AND device_id=?`, routeDeviceID(d, d.Routes["r1"])).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var retired snapshot
	if err := json.Unmarshal([]byte(raw), &retired); err != nil {
		t.Fatal(err)
	}
	if retired.Groups["route"]["width"] != float64(0) || len(retired.Groups["route"]["coordinates"].([]any)) != 6 {
		t.Fatalf("route was not hidden with its geometry retained: %#v", retired.Groups["route"])
	}
}

func (acceptingPublisher) DeleteDevice(context.Context, string, string) error { return nil }
func (p *recordingPublisher) DeleteDevice(_ context.Context, typ, id string) error {
	p.deleted = append(p.deleted, typ+"/"+id)
	return nil
}
