package arrivals

import (
	"math"
	"time"

	"fleet-tracking/internal/businput"
)

// withBearing keeps input events immutable while filling missing map headings.
func (e *Engine) withBearing(v, old businput.Event) *businput.Position {
	p := *v.Position
	if p.Bearing != nil {
		heading := math.Mod(*p.Bearing, 360)
		p.Bearing = &heading
		return &p
	}
	if previous := old.Position; previous != nil {
		sameTrip := previous.Trip.TripID == p.Trip.TripID
		threshold := 10.0 // Ignore stationary GPS jitter.
		for _, accuracy := range []*float64{previous.Accuracy, p.Accuracy} {
			if accuracy != nil {
				threshold = math.Max(threshold, *accuracy)
			}
		}
		elapsed := v.ObservedAt.Sub(old.ObservedAt)
		if sameTrip && elapsed > 0 && elapsed <= 5*time.Minute && Distance(previous.Lat, previous.Lon, p.Lat, p.Lon) >= threshold {
			heading := bearing(previous.Lat, previous.Lon, p.Lat, p.Lon)
			p.Bearing = &heading
		} else if sameTrip && previous.Bearing != nil {
			heading := *previous.Bearing
			p.Bearing = &heading
		}
	}
	if p.Bearing == nil && e.Dataset != nil {
		if trip := e.Dataset.Trips[p.Trip.TripID]; trip != nil {
			points, _ := e.geometry(trip)
			nearest := 100.0
			for i := 1; i < len(points); i++ {
				a, b := points[i-1], points[i]
				if Distance(a.Lat, a.Lon, b.Lat, b.Lon) < 1 {
					continue
				}
				_, distance := project(p.Lat, p.Lon, a.Lat, a.Lon, b.Lat, b.Lon)
				if distance < nearest {
					nearest = distance
					heading := bearing(a.Lat, a.Lon, b.Lat, b.Lon)
					p.Bearing = &heading
				}
			}
		}
	}
	return &p
}

// bearing returns clockwise degrees from north.
func bearing(lat1, lon1, lat2, lon2 float64) float64 {
	a, b := lat1*math.Pi/180, lat2*math.Pi/180
	delta := (lon2 - lon1) * math.Pi / 180
	y := math.Sin(delta) * math.Cos(b)
	x := math.Cos(a)*math.Sin(b) - math.Sin(a)*math.Cos(b)*math.Cos(delta)
	return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}
