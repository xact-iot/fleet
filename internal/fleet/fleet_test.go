package fleet

import (
	"math"
	"testing"
	"time"
)

func TestHeadingProjectionAndStale(t *testing.T) {
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	s := NewStore()
	first := Telemetry{ID: "BUS-01", Kind: Bus, Lat: 15.3000, Lon: -61.3900, SpeedKPH: 36, ObservedAt: now.Add(-10 * time.Second)}
	if _, err := s.Put(first, now.Add(-10*time.Second)); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Lat = 15.3005
	second.ObservedAt = now
	if _, err := s.Put(second, now); err != nil {
		t.Fatal(err)
	}
	b := Bounds{South: 15.29, West: -61.40, North: 15.32, East: -61.37}
	v := s.Visible(Bus, b, now.Add(5*time.Second))
	if len(v) != 1 || !v[0].Estimated || v[0].Stale || v[0].Lat <= second.Lat || math.Abs(v[0].HeadingDeg) > 1 {
		t.Fatalf("unexpected projected vehicle: %+v", v)
	}
	v = s.Visible(Bus, b, now.Add(40*time.Second))
	if len(v) != 1 || !v[0].Stale || v[0].Estimated || v[0].Lat != second.Lat {
		t.Fatalf("stale vehicle must stay at last observed point: %+v", v)
	}
	if got := s.Visible(Minibus, b, now); len(got) != 0 {
		t.Fatalf("kind filter failed: %+v", got)
	}
}

func TestRejectOutOfOrderAndBadCoordinates(t *testing.T) {
	now := time.Now().UTC()
	s := NewStore()
	v := Telemetry{ID: "A", Kind: Bus, Lat: 15.3, Lon: -61.39, SpeedKPH: 12, ObservedAt: now}
	if _, err := s.Put(v, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(v, now); err != nil {
		t.Fatalf("identical retry rejected: %v", err)
	}
	changed := v
	changed.Lat += 0.001
	if _, err := s.Put(changed, now); err == nil {
		t.Fatal("accepted changed report with duplicate timestamp")
	}
	v.ObservedAt = now.Add(time.Second)
	v.Lat = math.NaN()
	if _, err := s.Put(v, now); err == nil {
		t.Fatal("accepted NaN coordinate")
	}
}
