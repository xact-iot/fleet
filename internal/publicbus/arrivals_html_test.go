package publicbus

import (
	"fmt"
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
