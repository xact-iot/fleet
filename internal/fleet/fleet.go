package fleet

import (
	"errors"
	"math"
	"regexp"
	"sort"
	"sync"
	"time"
)

var deviceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type Kind string

const (
	Tracking Kind = "fleet"
	Bus      Kind = "public_bus"
	Minibus  Kind = "minibus"
)

func ValidKind(k Kind) bool { return k == Tracking || k == Bus || k == Minibus }

type Telemetry struct {
	ID         string    `json:"id"`
	Kind       Kind      `json:"kind"`
	Lat        float64   `json:"lat"`
	Lon        float64   `json:"lon"`
	SpeedKPH   float64   `json:"speed_kph"`
	Heading    *float64  `json:"heading,omitempty"`
	Status     string    `json:"status,omitempty"`
	Problem    bool      `json:"problem,omitempty"`
	ObservedAt time.Time `json:"observed_at"`
}

type Vehicle struct {
	Telemetry
	HeadingDeg float64   `json:"heading_deg"`
	Stale      bool      `json:"stale"`
	Estimated  bool      `json:"estimated"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Bounds struct{ South, West, North, East float64 }

func (b Bounds) Valid() bool {
	return finite(b.South) && finite(b.North) && finite(b.West) && finite(b.East) && b.South >= -90 && b.North <= 90 && b.South < b.North && b.West >= -180 && b.East <= 180 && b.West < b.East
}

type Store struct {
	mu       sync.RWMutex
	vehicles map[string]Vehicle
	MaxAge   time.Duration
	Horizon  time.Duration
}

func NewStore() *Store {
	return &Store{vehicles: make(map[string]Vehicle), MaxAge: 30 * time.Second, Horizon: 10 * time.Second}
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func (s *Store) Put(t Telemetry, now time.Time) (Vehicle, error) {
	if !ValidKind(t.Kind) || !deviceID.MatchString(t.ID) || !finite(t.Lat) || !finite(t.Lon) || t.Lat < -90 || t.Lat > 90 || t.Lon < -180 || t.Lon > 180 || !finite(t.SpeedKPH) || t.SpeedKPH < 0 || t.SpeedKPH > 160 || (t.Heading != nil && (!finite(*t.Heading) || *t.Heading < 0 || *t.Heading > 360)) || t.ObservedAt.IsZero() || t.ObservedAt.After(now.Add(30*time.Second)) || t.ObservedAt.Before(now.Add(-5*time.Minute)) {
		return Vehicle{}, errors.New("invalid telemetry")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := string(t.Kind) + "/" + t.ID
	previous, exists := s.vehicles[key]
	if exists && !t.ObservedAt.After(previous.ObservedAt) {
		if t.ObservedAt.Equal(previous.ObservedAt) && sameTelemetry(t, previous.Telemetry) {
			previous.Stale = now.Sub(previous.ObservedAt) > s.MaxAge
			return previous, nil
		}
		return Vehicle{}, errors.New("telemetry is out of order")
	}
	heading := 0.0
	if t.Heading != nil {
		heading = *t.Heading
	} else if exists {
		heading = previous.HeadingDeg
		if t.SpeedKPH > 1 && (previous.Lat != t.Lat || previous.Lon != t.Lon) {
			heading = bearing(previous.Lat, previous.Lon, t.Lat, t.Lon)
		}
	}
	v := Vehicle{Telemetry: t, HeadingDeg: heading, UpdatedAt: now, Stale: now.Sub(t.ObservedAt) > s.MaxAge}
	s.vehicles[key] = v
	return v, nil
}

func sameTelemetry(a, b Telemetry) bool {
	if a.ID != b.ID || a.Kind != b.Kind || a.Lat != b.Lat || a.Lon != b.Lon || a.SpeedKPH != b.SpeedKPH || a.Status != b.Status || a.Problem != b.Problem || !a.ObservedAt.Equal(b.ObservedAt) {
		return false
	}
	if a.Heading == nil || b.Heading == nil {
		return a.Heading == nil && b.Heading == nil
	}
	return *a.Heading == *b.Heading
}

func (s *Store) Visible(kind Kind, b Bounds, now time.Time) []Vehicle {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Vehicle, 0)
	for _, current := range s.vehicles {
		if kind != "" && kind != current.Kind {
			continue
		}
		age := now.Sub(current.ObservedAt)
		if age < 0 {
			age = 0
		}
		current.Stale = age > s.MaxAge
		if !current.Stale && current.SpeedKPH > 0 && age > 0 {
			if age > s.Horizon {
				age = s.Horizon
			}
			current.Lat, current.Lon = advance(current.Lat, current.Lon, current.HeadingDeg, current.SpeedKPH*age.Hours())
			current.Estimated = true
		}
		if current.Lat >= b.South && current.Lat <= b.North && current.Lon >= b.West && current.Lon <= b.East {
			result = append(result, current)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func bearing(lat1, lon1, lat2, lon2 float64) float64 {
	a, c := lat1*math.Pi/180, lat2*math.Pi/180
	d := (lon2 - lon1) * math.Pi / 180
	y := math.Sin(d) * math.Cos(c)
	x := math.Cos(a)*math.Sin(c) - math.Sin(a)*math.Cos(c)*math.Cos(d)
	return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}

func advance(lat, lon, heading, km float64) (float64, float64) {
	const earthRadiusKM = 6371.0
	a, o, h, d := lat*math.Pi/180, lon*math.Pi/180, heading*math.Pi/180, km/earthRadiusKM
	nextLat := math.Asin(math.Sin(a)*math.Cos(d) + math.Cos(a)*math.Sin(d)*math.Cos(h))
	nextLon := o + math.Atan2(math.Sin(h)*math.Sin(d)*math.Cos(a), math.Cos(d)-math.Sin(a)*math.Sin(nextLat))
	return nextLat * 180 / math.Pi, nextLon * 180 / math.Pi
}
