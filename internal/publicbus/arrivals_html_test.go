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

func TestStopHTMLGroupsTimestampedArrivalsByRoute(t *testing.T) {
	zone, err := time.LoadLocation("America/Vancouver")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 5, 45, 0, 0, zone)
	for _, scenario := range []string{"arrivals", "no arrivals", "inactive"} {
		t.Run(scenario, func(t *testing.T) {
			d := &gtfs.Dataset{
				Start: "2026-10-07", End: "2026-10-07",
				Agencies: map[string]gtfs.Agency{"agency": {Name: "Transit agency", Timezone: "America/Vancouver"}},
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
			e.Apply(businput.Event{Source: "feed", Type: "service_alert", EntityID: "notice", ObservedAt: now, Alert: &businput.Alert{Text: "Lost property office closed; stop on another route closed"}})
			app := &App{
				engine: e,
				Feeds:  []Feed{{ID: "feed"}},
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
			got := snapshots[0].Groups["display"]["arrivals_html"].(string)
			if scenario != "arrivals" {
				if got != "" {
					t.Fatalf("expected empty HTML, got %s", got)
				}
				return
			}
			if strings.Count(got, "<h3 ") != 2 || strings.Count(got, ">017 Oak</h3>") != 1 || strings.Count(got, ">099 Other</h3>") != 1 {
				t.Fatalf("expected one heading per route with arrivals, got %s", got)
			}
			if !strings.HasPrefix(got, `<section style="font:inherit;line-height:1.4;color:inherit;`) || !strings.Contains(got, "background:#f3f8fb;color:#19394a;") {
				t.Fatalf("expected theme-colored headings and dark text on light cards, got %s", got)
			}
			for _, want := range []string{">05:50</div>", ">06:05</div>", ">06:20</div>", ">06:10</div>", ">To Marine Dr Station</div>", "&lt;Other&gt; &amp; destination", ">Scheduled</div>"} {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %s", want, got)
				}
			}
			for _, unwanted := range []string{"06:35", "17 Oak/To", ">N15 Cambie</h3>", "Transit agency", "Lost property", "No arrivals", "<Other>", "Bus </div>"} {
				if strings.Contains(got, unwanted) {
					t.Errorf("unexpected %q in %s", unwanted, got)
				}
			}
			if strings.Index(got, ">017 Oak</h3>") > strings.Index(got, ">05:50</div>") || strings.Index(got, ">06:20</div>") > strings.Index(got, ">099 Other</h3>") || strings.Index(got, ">099 Other</h3>") > strings.Index(got, ">06:10</div>") {
				t.Fatalf("headings and arrivals are out of route order: %s", got)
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
				reporters: map[string]Reporter{"reporter": {SourceID: "phone", Enabled: true}},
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
			wantSource := map[string]string{"scheduled": "Scheduled", "estimated": "Live estimate", "realtime": "Live prediction"}[scenario.wantSource]
			if !strings.Contains(got, ">Terminal</div>") || !strings.Contains(got, ">"+wantSource+"</div>") {
				t.Fatalf("missing destination or %q source in %s", wantSource, got)
			}
			if scenario.wantBus != "" {
				bus := scenario.wantBus
				if !strings.HasPrefix(bus, "Bus ") {
					bus = "Bus " + bus
				}
				if !strings.Contains(got, ">"+bus+"</div>") {
					t.Fatalf("missing bus %q in %s", bus, got)
				}
				if !strings.Contains(got, `>Terminal</div><div style="font-size:0.85em;color:#596b75;overflow-wrap:anywhere">`+bus+`</div></div><div style="flex-shrink:0;text-align:right">`) {
					t.Fatalf("bus %q must appear beneath the destination in the left column: %s", bus, got)
				}
			} else if strings.Contains(got, ">Bus ") || strings.Contains(got, "Wrong bus") {
				t.Fatalf("unexpected bus in %s", got)
			}
		})
	}
}

func TestArrivalDestinationRetainsDistinctDestinations(t *testing.T) {
	route := gtfs.Route{ShortName: "017", LongName: "Oak"}
	for _, example := range []struct{ headsign, want string }{
		{"017 Oak/To Marine Dr Station", "To Marine Dr Station"},
		{"17 Oak/To Marine Dr Station", "To Marine Dr Station"},
		{"17 Oak – Downtown", "Downtown"},
		{"17 Downtown", "Downtown"},
		{"Oak: Central Station", "Central Station"},
		{"017 Oak", ""},
		{"Central Station", "Central Station"},
		{"Oakridge Station", "Oakridge Station"},
		{"Oak Street Station", "Oak Street Station"},
		{"170 Express", "170 Express"},
		{"", ""},
	} {
		if got := arrivalDestination(route, example.headsign); got != example.want {
			t.Errorf("destination %q: got %q, want %q", example.headsign, got, example.want)
		}
	}
}

func TestArrivalHTMLIsEscapedAndHandlesLongOrMissingLabels(t *testing.T) {
	var row, group strings.Builder
	writeArrivalHTML(&row, `<script>alert("destination")</script>`, "14:08", `B204 <img src=x onerror=alert(1)>`, "estimated")
	writeRouteHTML(&group, `Route <1> & "Express"`, row.String())
	got := group.String()
	for _, want := range []string{"Route &lt;1&gt; &amp; &#34;Express&#34;", "&lt;script&gt;", "Bus B204 &lt;img", ">14:08</div>", ">Live estimate</div>", "overflow-wrap:anywhere"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing escaped content or layout %q in %s", want, got)
		}
	}
	if strings.Contains(got, "<script>") || strings.Contains(got, "<img ") {
		t.Fatalf("unescaped HTML: %s", got)
	}
	row.Reset()
	writeArrivalHTML(&row, "", "14:20", "", "scheduled")
	if !strings.Contains(row.String(), ">Arrival</div>") || strings.Contains(row.String(), ">Bus ") {
		t.Fatalf("missing-label fallback: %s", row.String())
	}
}
