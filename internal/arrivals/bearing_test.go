package arrivals

import (
	"math"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func TestMissingBearingUsesMovementAndRetainsHeadingAtRest(t *testing.T) {
	for _, test := range []struct {
		name           string
		lat, lon, want float64
	}{
		{"north", 49.281, -123.12, 0}, {"east", 49.28, -123.119, 90}, {"south", 49.279, -123.12, 180}, {"west", 49.28, -123.121, 270},
	} {
		t.Run(test.name, func(t *testing.T) {
			engine := New(nil)
			event := businput.Event{Source: "feed", Type: "vehicle_observation", ObservedAt: time.Now(), Position: &businput.Position{VehicleID: "bus", Lat: 49.28, Lon: -123.12}}
			engine.Apply(event)
			moved := event
			moved.ObservedAt = event.ObservedAt.Add(30 * time.Second)
			moved.Position = &businput.Position{VehicleID: "bus", Lat: test.lat, Lon: test.lon}
			engine.Apply(moved)
			heading := engine.Vehicles["feed/bus"].Position.Bearing
			if heading == nil || math.Abs(*heading-test.want) > .01 {
				t.Fatalf("heading %v, want %v", heading, test.want)
			}
			if moved.Position.Bearing != nil {
				t.Fatal("input event was mutated")
			}
			stopped := moved
			stopped.ObservedAt = moved.ObservedAt.Add(30 * time.Second)
			stopped.Position = &businput.Position{VehicleID: "bus", Lat: test.lat + .000001, Lon: test.lon}
			engine.Apply(stopped)
			if got := engine.Vehicles["feed/bus"].Position.Bearing; got == nil || *got != *heading {
				t.Fatal("stationary GPS jitter changed heading")
			}
			provided := 0.0
			stopped.ObservedAt = stopped.ObservedAt.Add(30 * time.Second)
			stopped.Position = &businput.Position{VehicleID: "bus", Lat: test.lat, Lon: test.lon, Bearing: &provided}
			engine.Apply(stopped)
			if got := engine.Vehicles["feed/bus"].Position.Bearing; got == nil || *got != 0 {
				t.Fatal("provider north bearing was ignored")
			}
		})
	}
}

func TestInitialBearingUsesTripDirectionAndChangesWithTrip(t *testing.T) {
	engine := New(&gtfs.Dataset{Trips: map[string]*gtfs.Trip{"north": {ShapeID: "north"}, "south": {ShapeID: "south"}}, Shapes: map[string][]gtfs.Point{
		"north": {{Lat: 49.28, Lon: -123.12}, {Lat: 49.29, Lon: -123.12}},
		"south": {{Lat: 49.29, Lon: -123.12}, {Lat: 49.28, Lon: -123.12}},
	}})
	event := businput.Event{Source: "feed", Type: "vehicle_observation", ObservedAt: time.Now(), Position: &businput.Position{VehicleID: "bus", Lat: 49.285, Lon: -123.12, Trip: businput.TripRef{TripID: "north"}}}
	engine.Apply(event)
	if h := engine.Vehicles["feed/bus"].Position.Bearing; h == nil || *h != 0 {
		t.Fatal("initial shape heading missing")
	}
	event.ObservedAt = event.ObservedAt.Add(30 * time.Second)
	event.Position = &businput.Position{VehicleID: "bus", Lat: 49.285, Lon: -123.12, Trip: businput.TripRef{TripID: "south"}}
	engine.Apply(event)
	if h := engine.Vehicles["feed/bus"].Position.Bearing; h == nil || *h != 180 {
		t.Fatal("new trip retained the opposite heading")
	}
}
