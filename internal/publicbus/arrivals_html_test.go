package publicbus

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func TestStopHTMLContainsOnlyTimestampedArrivals(t *testing.T) {
	zone, err := time.LoadLocation("America/Vancouver")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 5, 45, 0, 0, zone)
	for _, scenario := range []string{"arrivals", "no arrivals", "inactive"} {
		t.Run(scenario, func(t *testing.T) {
			d := &gtfs.Dataset{
				Start: "2026-10-07", End: "2026-10-07",
				Agencies: map[string]gtfs.Agency{"agency": {Name: "TransLink", Timezone: "America/Vancouver"}},
				Stops:    map[string]gtfs.Stop{"stop": {ID: "stop", Name: "Eastbound Nelson St @ Cambie St"}},
				Routes: map[string]gtfs.Route{
					"oak":   {ID: "oak", AgencyID: "agency", ShortName: "017", LongName: "Oak"},
					"night": {ID: "night", AgencyID: "agency", ShortName: "N15", LongName: "Cambie"},
					"other": {ID: "other", AgencyID: "agency", ShortName: "099", LongName: "Other"},
				},
				Trips:      map[string]*gtfs.Trip{},
				Exceptions: []gtfs.Exception{{ServiceID: "daily", Date: "2026-10-07", Added: true}},
			}
			if scenario != "no arrivals" {
				for i, seconds := range []int{5*3600 + 50*60, 6*3600 + 5*60, 6*3600 + 20*60, 6*3600 + 35*60} {
					id := fmt.Sprintf("oak%d", i)
					d.Trips[id] = &gtfs.Trip{ID: id, RouteID: "oak", ServiceID: "daily", Headsign: "17 Oak/To Marine Dr Station", Stops: []gtfs.StopTime{{StopID: "stop", Sequence: 1, Arrival: &seconds}}}
				}
				seconds := 6*3600 + 10*60
				d.Trips["other"] = &gtfs.Trip{ID: "other", RouteID: "other", ServiceID: "daily", Headsign: "99 <Other> & destination", Stops: []gtfs.StopTime{{StopID: "stop", Sequence: 1, Arrival: &seconds}}}
			}
			e := arrivals.New(d)
			e.Apply(businput.Event{Source: "translink", Type: "service_alert", EntityID: "notice", ObservedAt: now, Alert: &businput.Alert{Text: "Lost property office closed; stop on another route closed"}})
			app := &App{
				engine: e,
				Feeds:  []Feed{{ID: "translink"}},
				slots: []busconfig.Slot{
					{StopID: "stop", RouteID: "other", Number: 3, Active: scenario != "inactive"},
					{StopID: "stop", RouteID: "night", Number: 2, Active: scenario != "inactive"},
					{StopID: "stop", RouteID: "oak", Number: 1, Active: scenario != "inactive"},
				},
			}
			snapshots := app.Snapshots(now.UTC())
			if len(snapshots) != 1 {
				t.Fatalf("expected one stop, got %d snapshots", len(snapshots))
			}
			want := ""
			if scenario == "arrivals" {
				want = `<section style="font:inherit;color:inherit;padding:8px">` +
					`<div>05:50 <small>17 Oak/To Marine Dr Station · scheduled</small></div>` +
					`<div>06:05 <small>17 Oak/To Marine Dr Station · scheduled</small></div>` +
					`<div>06:20 <small>17 Oak/To Marine Dr Station · scheduled</small></div>` +
					`<div>06:10 <small>99 &lt;Other&gt; &amp; destination · scheduled</small></div></section>`
			}
			if got := snapshots[0].Groups["display"]["arrivals_html"]; got != want {
				t.Fatalf("arrival HTML:\ngot  %s\nwant %s", got, want)
			}
		})
	}
}

func TestStopHTMLIncludesBusForMatchingTrip(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		label       string
		position    bool
		stale       bool
		update      bool
		predictions bool
		waiting     bool
		poorGPS     bool
		assignment  bool
		otherTrip   bool
		expired     bool
		wantSource  string
		wantBus     string
	}{
		{name: "estimated label", position: true, label: "Bus 07", wantSource: "estimated", wantBus: "Bus 07"},
		{name: "estimated escaped label", position: true, label: "Bus <07> & Express", wantSource: "estimated", wantBus: "Bus &lt;07&gt; &amp; Express"},
		{name: "estimated ID fallback", position: true, wantSource: "estimated", wantBus: "bus1"},
		{name: "scheduled stale position", position: true, stale: true, label: "Bus 07", wantSource: "scheduled", wantBus: "Bus 07"},
		{name: "scheduled trip update", update: true, label: "Bus 08", wantSource: "scheduled", wantBus: "Bus 08"},
		{name: "realtime trip update", update: true, predictions: true, label: "Bus 08", wantSource: "realtime", wantBus: "Bus 08"},
		{name: "stale trip update", update: true, stale: true, label: "Bus 08", wantSource: "scheduled"},
		{name: "scheduled before departure", position: true, waiting: true, label: "Bus 07", wantSource: "scheduled", wantBus: "Bus 07"},
		{name: "scheduled poor GPS", position: true, poorGPS: true, label: "Bus 07", wantSource: "scheduled", wantBus: "Bus 07"},
		{name: "scheduled assignment", assignment: true, wantSource: "scheduled", wantBus: "bus1"},
		{name: "scheduled unknown bus", wantSource: "scheduled"},
		{name: "unrelated observation", position: true, otherTrip: true, label: "Wrong bus", wantSource: "scheduled"},
		{name: "unrelated assignment", assignment: true, otherTrip: true, wantSource: "scheduled"},
		{name: "expired assignment", assignment: true, expired: true, wantSource: "scheduled"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			now := time.Date(2026, 10, 7, 10, 5, 0, 0, time.UTC)
			if scenario.waiting {
				now = now.Add(-10 * time.Minute)
			}
			first, last := 10*3600, 10*3600+20*60
			d := &gtfs.Dataset{
				Start: "2026-10-07", End: "2026-10-07",
				Agencies: map[string]gtfs.Agency{"a": {Timezone: "UTC"}},
				Routes:   map[string]gtfs.Route{"r": {ID: "r", AgencyID: "a"}},
				Stops:    map[string]gtfs.Stop{"first": {ID: "first", Lat: 49.28, Lon: -123.12}, "stop": {ID: "stop", Lat: 49.29, Lon: -123.11}},
				Trips: map[string]*gtfs.Trip{"trip": {ID: "trip", RouteID: "r", ServiceID: "daily", Headsign: "Terminal", Stops: []gtfs.StopTime{
					{StopID: "first", Sequence: 1, Arrival: &first, Departure: &first}, {StopID: "stop", Sequence: 2, Arrival: &last},
				}}},
				Exceptions: []gtfs.Exception{{ServiceID: "daily", Date: "2026-10-07", Added: true}},
			}
			ref := businput.TripRef{TripID: "trip", ServiceDate: "2026-10-07"}
			if scenario.otherTrip {
				// The same trip on another service day must not supply its bus.
				ref.ServiceDate = "2026-10-08"
			}
			e := arrivals.New(d)
			e.ProviderPredictions = scenario.predictions
			if scenario.position {
				position := &businput.Position{
					VehicleID: "bus1", VehicleLabel: scenario.label, Trip: ref, Lat: 49.285, Lon: -123.115,
				}
				if scenario.waiting {
					position.Lat, position.Lon = 49.28, -123.12
				}
				if scenario.poorGPS {
					accuracy := 150.0
					position.Accuracy = &accuracy
				}
				e.Apply(businput.Event{Source: "phone", Type: "vehicle_observation", ObservedAt: now, Position: position})
			}
			if scenario.update {
				delay := 60
				e.Apply(businput.Event{Source: "phone", Type: "trip_update", ObservedAt: now, Update: &businput.TripUpdate{
					Trip: ref, VehicleID: "bus1", VehicleLabel: scenario.label, Delay: &delay,
				}})
			}
			app := &App{engine: e, slots: []busconfig.Slot{{StopID: "stop", RouteID: "r", Number: 1, Active: true}},
				sources:   map[string]Source{"phone": {Enabled: true, MaxAgeSeconds: 90}},
				reporters: map[string]Reporter{"reporter": {SourceID: "phone", VehicleID: "bus1", Enabled: true}},
			}
			if scenario.assignment {
				until := now.Add(time.Hour)
				if scenario.expired {
					until = now
				}
				app.assignments = map[string]Assignment{"assignment": {VehicleID: "bus1", ReporterID: "reporter", Trip: ref, ValidFrom: now.Add(-time.Hour), ValidTo: until}}
			}
			if scenario.stale {
				now = now.Add(2 * time.Minute)
			}
			var got string
			for _, snapshot := range app.Snapshots(now) {
				if snapshot.Type == stopDeviceType {
					got = snapshot.Groups["display"]["arrivals_html"].(string)
				}
			}
			want := "Terminal · " + scenario.wantSource
			if scenario.wantBus != "" {
				want += " · " + scenario.wantBus
			}
			want += "</small></div>"
			if !strings.Contains(got, want) {
				t.Fatalf("want arrival containing %q, got %q", want, got)
			}
		})
	}
}
