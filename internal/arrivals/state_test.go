package arrivals

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestCloneStateIsolatesGeometryCacheGrowth(t *testing.T) {
	for _, warm := range []bool{false, true} {
		t.Run(fmt.Sprintf("warm=%t", warm), func(t *testing.T) {
			e := New(fixture())
			trip := e.Dataset.Trips["t"]
			if warm {
				e.tripProgress(trip)
			}
			clone := e.CloneState()
			if warm && (!slices.Equal(clone.stopProgress[trip.ID], e.stopProgress[trip.ID]) || !slices.Equal(clone.shapeDistances["trip/"+trip.ID], e.shapeDistances["trip/"+trip.ID])) {
				t.Fatal("clone lost cached geometry")
			}
			for _, item := range []struct {
				id           string
				writer, peer *Engine
			}{
				{"snapshot-trip", clone, e},
				{"live-trip", e, clone},
			} {
				next := *trip
				next.ID = item.id
				progress := item.writer.tripProgress(&next)
				if len(progress) != len(trip.Stops) || progress[len(progress)-1] <= 0 {
					t.Fatal("new trip geometry was not calculated")
				}
				if _, ok := item.peer.shapeDistances["trip/"+item.id]; ok {
					t.Error("geometry cache growth leaked into the other engine")
				}
				if _, ok := item.peer.stopProgress[item.id]; ok {
					t.Error("stop progress cache growth leaked into the other engine")
				}
			}
		})
	}
}

func TestCloneStateBoardsConcurrentWithNewTripObservations(t *testing.T) {
	e, now := liveFixture()
	const trips = 64
	for i := 0; i < trips; i++ {
		trip := *e.Dataset.Trips["t"]
		trip.ID = fmt.Sprintf("new-trip-%d", i)
		trip.ShapeID = trip.ID
		e.Dataset.Trips[trip.ID] = &trip
		e.Dataset.Shapes[trip.ShapeID] = e.Dataset.Shapes["shape"]
	}
	e.Apply(observation(now, .2))
	clone := e.CloneState()
	start := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-start
		for i := 0; i < trips; i++ {
			rows := clone.Boards(now, func(string, string) bool { return true })["s2"]["r"]
			if len(rows) == 0 || rows[0].Source != "estimated" {
				t.Error("snapshot lost its original live estimate")
				return
			}
		}
	}()
	close(start)
	for i := 0; i < trips; i++ {
		v := observation(now.Add(time.Duration(i+1)*time.Second), .2)
		v.Position.Trip.TripID = fmt.Sprintf("new-trip-%d", i)
		e.Apply(v)
	}
	<-done
	if len(e.stopProgress) != trips+1 || len(e.shapeDistances) != trips+1 {
		t.Fatal("observations did not populate new geometry cache entries")
	}
}
