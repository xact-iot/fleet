package arrivals

import (
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
	"testing"
	"time"
)

func liveFixture() (*Engine, time.Time) {
	d := fixture()
	d.ID = "fixture"
	d.Trips["t"].ShapeID = "shape"
	d.Shapes = map[string][]gtfs.Point{"shape": {{Lat: 49.28, Lon: -123.12}, {Lat: 49.29, Lon: -123.11}}}
	e := New(d)
	loc, _ := d.Timezone()
	return e, time.Date(2026, 9, 28, 10, 0, 0, 0, loc)
}
func observation(at time.Time, fraction float64) businput.Event {
	return businput.Event{Version: 1, ID: at.String(), Source: "phone", Epoch: "test", Type: "vehicle_observation", ObservedAt: at, Position: &businput.Position{VehicleID: "bus1", Lat: 49.28 + fraction*.01, Lon: -123.12 + fraction*.01, Trip: businput.TripRef{TripID: "t", ServiceDate: "2026-09-28"}}}
}
func TestVehicleFreshnessTimeoutAndNewSession(t *testing.T) {
	e, now := liveFixture()
	e.SourceMaxAges["phone"] = 30 * time.Second
	e.Apply(observation(now, .1))
	track := e.Tracks["phone/bus1"]
	session := track.Session
	e.Advance(now.Add(31 * time.Second))
	if track.State != "stale" || len(e.Estimates) != 0 || len(e.Vehicles) != 1 {
		t.Fatalf("freshness: %#v", track)
	}
	e.ApplyAt(observation(now, .2), now.Add(50*time.Minute))
	e.Advance(now.Add(time.Hour))
	if track.State != "inactive" || len(e.Vehicles) != 0 {
		t.Fatalf("timeout: %#v", track)
	}
	e.ApplyAt(observation(now.Add(59*time.Minute), .3), now.Add(time.Hour))
	if len(e.Vehicles) != 0 {
		t.Fatal("old offline upload activated vehicle")
	}
	e.ApplyAt(observation(now.Add(time.Hour+time.Second), .3), now.Add(time.Hour+time.Second))
	if e.Tracks["phone/bus1"].Session == session {
		t.Fatal("expired session reused")
	}
}
func TestTerminalCompletionSuppressesOnlyCompletedInstance(t *testing.T) {
	e, now := liveFixture()
	for i, f := range []float64{.1, .35, .7, 1, 1, 1, 1} {
		at := now.Add(time.Duration(i) * 30 * time.Second)
		e.Apply(observation(at, f))
	}
	track := e.Tracks["phone/bus1"]
	if track.State != "completed" || len(e.Vehicles) != 0 || len(e.Estimates) != 0 {
		t.Fatalf("completion: %#v", track)
	}
	e.Apply(observation(now.Add(5*time.Minute), .99))
	if len(e.Vehicles) != 0 {
		t.Fatal("completed trip reopened")
	}
	if rows := e.Boards(now.Add(4*time.Minute), func(string, string) bool { return true })["s2"]["r"]; len(rows) != 0 {
		t.Fatalf("completed schedule row: %#v", rows)
	}
	e.Completed = map[string]bool{}
	e.Apply(observation(now.Add(6*time.Minute), .1))
	if len(e.Vehicles) != 1 {
		t.Fatal("fresh next instance cannot activate")
	}
}
func TestTerminalProximityAndPoorAccuracyDoNotComplete(t *testing.T) {
	for _, poor := range []bool{false, true} {
		e, now := liveFixture()
		for i := 0; i < 8; i++ {
			v := observation(now.Add(time.Duration(i)*30*time.Second), 1)
			if poor {
				accuracy := 200.0
				v.Position.Accuracy = &accuracy
			}
			e.Apply(v)
		}
		if e.Tracks["phone/bus1"].State == "completed" {
			t.Fatal("terminal proximity alone completed trip")
		}
	}
}
func TestDeviationRequiresSustainedEvidenceAndRecovery(t *testing.T) {
	e, now := liveFixture()
	e.Apply(observation(now, .2))
	for i := 1; i <= 3; i++ {
		v := observation(now.Add(time.Duration(i)*30*time.Second), .2)
		v.Position.Lat += .004
		e.Apply(v)
	}
	track := e.Tracks["phone/bus1"]
	if !track.Deviation || len(e.Estimates) != 0 || track.State != "active" {
		t.Fatalf("deviation: %#v", track)
	}
	e.Apply(observation(now.Add(120*time.Second), .21))
	if !track.Deviation {
		t.Fatal("single recovery position cleared deviation")
	}
	e.Apply(observation(now.Add(150*time.Second), .22))
	if track.Deviation || len(e.Estimates) != 1 {
		t.Fatalf("recovery: %#v", track)
	}
}
func TestPoorGPSWithdrawsPreviousEstimate(t *testing.T) {
	e, now := liveFixture()
	e.Apply(observation(now, .3))
	if len(e.Estimates) != 1 {
		t.Fatal("fixture estimate missing")
	}
	v := observation(now.Add(10*time.Second), .31)
	accuracy := 200.0
	v.Position.Accuracy = &accuracy
	e.Apply(v)
	if len(e.Estimates) != 0 {
		t.Fatal("poor GPS retained live estimate")
	}
	if e.Tracks["phone/bus1"].State != "active" {
		t.Fatal("poor GPS incorrectly marked phone inactive")
	}
}
func TestFrequencyInstancesUseTheirOwnDeparture(t *testing.T) {
	e, now := liveFixture()
	e.Dataset.Frequencies = []gtfs.Frequency{{TripID: "t", Start: 10 * 3600, End: 11 * 3600, Headway: 600, Exact: true}}
	ref := businput.TripRef{TripID: "t", ServiceDate: "2026-09-28", StartTime: "10:10:00"}
	if _, offset, ok := NormalizeTrip(e.Dataset, ref); !ok || offset != 600 {
		t.Fatalf("offset=%d valid=%v", offset, ok)
	}
	v := observation(now.Add(15*time.Minute), .25)
	v.Position.Trip = ref
	e.Apply(v)
	estimate := e.Estimates[ref.Key()]
	if estimate.Delay < -3 || estimate.Delay > 3 {
		t.Fatalf("frequency delay=%d", estimate.Delay)
	}
	ref.StartTime = "10:11:00"
	if _, _, ok := NormalizeTrip(e.Dataset, ref); ok {
		t.Fatal("unscheduled frequency instance accepted")
	}
}
func TestLoopStartCannotMatchFinalStop(t *testing.T) {
	e, now := liveFixture()
	d := e.Dataset
	d.Stops["middle"] = gtfs.Stop{ID: "middle", Lat: 49.29, Lon: -123.11}
	d.Trips["t"].Stops = []gtfs.StopTime{{StopID: "s1", Sequence: 1, Arrival: sec(36000)}, {StopID: "middle", Sequence: 2, Arrival: sec(36600)}, {StopID: "s1", Sequence: 3, Arrival: sec(37200)}}
	d.Shapes["shape"] = []gtfs.Point{{Lat: 49.28, Lon: -123.12}, {Lat: 49.29, Lon: -123.11}, {Lat: 49.29, Lon: -123.12}, {Lat: 49.28, Lon: -123.12}}
	for i := 0; i < 6; i++ {
		e.Apply(observation(now.Add(time.Duration(i)*30*time.Second), 0))
	}
	track := e.Tracks["phone/bus1"]
	e.Advance(track.ObservedAt.Add(91 * time.Second))
	if track.State == "completed" || track.Progress > 100 {
		t.Fatalf("loop terminal jump: %#v", track)
	}
	stops := e.tripProgress(d.Trips["t"])
	if stops[2] <= stops[1] {
		t.Fatalf("loop stop progress: %v", stops)
	}
}

func TestAfterMidnightTripUsesPreviousServiceDate(t *testing.T) {
	e, _ := liveFixture()
	trip := e.Dataset.Trips["t"]
	trip.Stops[0].Arrival = sec(25 * 3600)
	trip.Stops[1].Arrival = sec(25*3600 + 1200)
	trip.Stops[0].Departure = trip.Stops[0].Arrival
	trip.Stops[1].Departure = trip.Stops[1].Arrival
	zone, _ := e.Dataset.Timezone()
	now := time.Date(2026, 9, 28, 1, 5, 0, 0, zone)
	v := observation(now, .25)
	v.Position.Trip.ServiceDate = "2026-09-27"
	e.Apply(v)
	estimate, ok := e.Estimates[v.Position.Trip.Key()]
	if !ok || abs(estimate.Delay) > 3 {
		t.Fatalf("after-midnight delay=%v valid=%v", estimate.Delay, ok)
	}
	rows := e.Boards(now, func(string, string) bool { return true })["s2"]["r"]
	if len(rows) != 1 || rows[0].Source != "estimated" || rows[0].Minutes < 14 || rows[0].Minutes > 16 {
		t.Fatalf("after-midnight board: %#v", rows)
	}
}

func TestLargeDelayDoesNotDisableRouteMatching(t *testing.T) {
	e, now := liveFixture()
	e.Apply(observation(now.Add(70*time.Minute), .25))
	track := e.Tracks["phone/bus1"]
	if track.Confidence != "matched" || len(e.Estimates) != 1 || track.Delay < 3600 {
		t.Fatalf("large genuine delay rejected: %#v", track)
	}
}
func TestWaitingAtFirstStopDoesNotPredictEarlyDepartures(t *testing.T) {
	e, now := liveFixture()
	at := now.Add(-30 * time.Minute)
	e.Apply(observation(at, 0))
	rows := e.Boards(at, func(string, string) bool { return true })["s2"]["r"]
	if len(rows) != 1 || rows[0].Source != "scheduled" || rows[0].At.Before(now.Add(20*time.Minute)) {
		t.Fatalf("parked bus shifted future schedule: %#v", rows)
	}
}

func TestTerminalSilenceCompletesBeforeStale(t *testing.T) {
	e, now := liveFixture()
	for i, f := range []float64{.1, .35, .7, .99} {
		at := now.Add(time.Duration(i) * 30 * time.Second)
		e.Apply(observation(at, f))
	}
	track := e.Tracks["phone/bus1"]
	last := track.ObservedAt
	e.Advance(last.Add(90 * time.Second))
	if track.State != "active" {
		t.Fatalf("completed before freshness deadline: %#v", track)
	}
	e.Advance(last.Add(91 * time.Second))
	if track.State != "completed" || track.Reason != "terminal_stale" || len(e.Vehicles) != 0 || !e.Completed[track.Trip.Key()] {
		t.Fatalf("terminal silence: %#v", track)
	}
	e.ApplyAt(observation(last, .99), last.Add(2*time.Minute))
	e.Apply(observation(last.Add(3*time.Minute), .99))
	if len(e.Vehicles) != 0 {
		t.Fatal("duplicate or later old-trip position reopened completed trip")
	}
	nextTrip := *e.Dataset.Trips["t"]
	nextTrip.ID = "return"
	e.Dataset.Trips[nextTrip.ID] = &nextTrip
	v := observation(last.Add(4*time.Minute), .1)
	v.Position.Trip.TripID = nextTrip.ID
	e.Apply(v)
	if len(e.Vehicles) != 1 || e.Tracks["phone/bus1"].Session == track.Session {
		t.Fatal("next trip did not create a fresh bus session")
	}
}

func TestTerminalSilenceRequiresProgressAndGoodFinalEvidence(t *testing.T) {
	for _, kind := range []string{"mid_route", "moving", "poor_gps", "early_sequence", "disabled", "terminal_proximity_only", "left_terminal"} {
		t.Run(kind, func(t *testing.T) {
			e, now := liveFixture()
			fractions := []float64{.1, .35, .7, .99}
			if kind == "terminal_proximity_only" {
				fractions = []float64{.99, .99, .99, .99}
			}
			if kind == "disabled" {
				e.Policy.TerminalEnabled = false
			}
			for i, f := range fractions {
				if kind == "mid_route" && i == 3 {
					f = .75
				}
				v := observation(now.Add(time.Duration(i)*30*time.Second), f)
				if i == 3 {
					switch kind {
					case "moving":
						speed := 5.0
						v.Position.Speed = &speed
					case "poor_gps":
						accuracy := 200.0
						v.Position.Accuracy = &accuracy
					case "early_sequence":
						seq := 1
						v.Position.Sequence = &seq
					}
				}
				e.Apply(v)
			}
			if kind == "left_terminal" {
				e.Apply(observation(now.Add(120*time.Second), .88))
			}
			track := e.Tracks["phone/bus1"]
			e.Advance(track.ObservedAt.Add(91 * time.Second))
			if track.State != "stale" || len(e.Vehicles) != 1 {
				t.Fatalf("incorrect terminal inference: %#v", track)
			}
		})
	}
}

func TestTerminalSilenceHonoursLongerDwell(t *testing.T) {
	e, now := liveFixture()
	e.Policy.TerminalDwell = 3 * time.Minute
	for i, f := range []float64{.1, .35, .7, .99} {
		e.Apply(observation(now.Add(time.Duration(i)*30*time.Second), f))
	}
	track := e.Tracks["phone/bus1"]
	e.Advance(track.ObservedAt.Add(91 * time.Second))
	if track.State != "stale" {
		t.Fatalf("ignored dwell: %#v", track)
	}
	e.Advance(track.ObservedAt.Add(3 * time.Minute))
	if track.State != "completed" {
		t.Fatalf("timer did not revisit stale terminal: %#v", track)
	}
}

func TestTerminalClusterUsesFinalNoPickupStopsAndSequence(t *testing.T) {
	for _, seq := range []int{2, 3} {
		t.Run(string(rune('0'+seq)), func(t *testing.T) {
			e, now := liveFixture()
			d := e.Dataset
			d.Trips["t"].Stops = []gtfs.StopTime{{StopID: "s1", Sequence: 1, Arrival: sec(36000)}, {StopID: "dropoff", Sequence: 2, Arrival: sec(37100), Pickup: 1}, {StopID: "s2", Sequence: 3, Arrival: sec(37200), Pickup: 1, DropOff: 1}}
			// Put the preceding drop-off 80 m from the bus and the endpoint 180 m
			// away. Its final no-pickup stop area, rather than endpoint distance,
			// is what establishes arrival.
			d.Stops["dropoff"] = gtfs.Stop{ID: "dropoff", Lat: 49.2894, Lon: -123.1106}
			for i, f := range []float64{.1, .35, .7, .87} {
				v := observation(now.Add(time.Duration(i)*30*time.Second), f)
				if i == 3 {
					v.Position.Sequence = &seq
				}
				e.Apply(v)
			}
			track := e.Tracks["phone/bus1"]
			e.Advance(track.ObservedAt.Add(91 * time.Second))
			if track.State != "completed" {
				t.Fatalf("terminal cluster not recognised: %#v", track)
			}
		})
	}
}

func TestTerminalSequenceCanRecoverLaggingGeometryMatch(t *testing.T) {
	e, now := liveFixture()
	for i, f := range []float64{.1, .3, .6} {
		e.Apply(observation(now.Add(time.Duration(i)*30*time.Second), f))
	}
	track := e.Tracks["phone/bus1"]
	// Simulate a track still constrained to an earlier part of a long trip.
	// Terminal recognition can use its provider's final stop sequence without
	// changing the route-matching position or manufacturing an ETA.
	track.Progress = 450
	v := observation(now.Add(90*time.Second), .99)
	seq := 2
	v.Position.Sequence = &seq
	e.quality(v, e.Dataset.Trips["t"], track, 0, 5, false)
	track.ObservedAt = v.ObservedAt
	e.Advance(v.ObservedAt.Add(91 * time.Second))
	if track.State != "completed" || track.Reason != "terminal_stale" {
		t.Fatalf("final sequence ignored: %#v", track)
	}
}

func TestBusDeviceNameIsExactlyVehicleIDAcrossSessions(t *testing.T) {
	for _, id := range []string{"81207", "00123", "BUS-7"} {
		first, name := SessionName(id)
		next, nextName := SessionName(id)
		if name != id || nextName != id || first == next || first == "" {
			t.Fatalf("vehicle ID %q: names %q %q, sessions %q %q", id, name, nextName, first, next)
		}
	}
}
