// Package gtfs contains provider-independent static transit data and service clocks.
package gtfs

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Agency struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Timezone string `json:"timezone"`
}
type Stop struct {
	ID           string  `json:"id"`
	Code         string  `json:"code"`
	Name         string  `json:"name"`
	Lat          float64 `json:"lat"`
	Lon          float64 `json:"lon"`
	LocationType int     `json:"location_type"`
	Parent       string  `json:"parent,omitempty"`
}
type Route struct {
	ID        string `json:"id"`
	AgencyID  string `json:"agency_id"`
	ShortName string `json:"short_name"`
	LongName  string `json:"long_name"`
	Type      int    `json:"type"`
	Color     string `json:"color,omitempty"`
}

func (r Route) Name() string { return strings.TrimSpace(r.ShortName + " " + r.LongName) }

type StopTime struct {
	StopID        string   `json:"stop_id"`
	Sequence      int      `json:"sequence"`
	Arrival       *int     `json:"arrival,omitempty"`
	Departure     *int     `json:"departure,omitempty"`
	Pickup        int      `json:"pickup"`
	DropOff       int      `json:"drop_off"`
	Timepoint     int      `json:"timepoint"`
	Headsign      string   `json:"headsign,omitempty"`
	ShapeDistance *float64 `json:"shape_distance,omitempty"`
}
type Trip struct {
	ID        string     `json:"id"`
	RouteID   string     `json:"route_id"`
	ServiceID string     `json:"service_id"`
	Headsign  string     `json:"headsign"`
	Direction *int       `json:"direction,omitempty"`
	ShapeID   string     `json:"shape_id,omitempty"`
	Stops     []StopTime `json:"stops"`
}
type Calendar struct {
	ID    string  `json:"id"`
	Days  [7]bool `json:"days"`
	Start string  `json:"start"`
	End   string  `json:"end"`
}
type Exception struct {
	ServiceID string `json:"service_id"`
	Date      string `json:"date"`
	Added     bool   `json:"added"`
}
type Point struct {
	Sequence int      `json:"sequence"`
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	Distance *float64 `json:"distance,omitempty"`
}
type Frequency struct {
	TripID  string `json:"trip_id"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Headway int    `json:"headway"`
	Exact   bool   `json:"exact"`
}
type Dataset struct {
	ID          string              `json:"id"`
	Version     string              `json:"version"`
	SHA256      string              `json:"sha256"`
	Start       string              `json:"start"`
	End         string              `json:"end"`
	ImportedAt  time.Time           `json:"imported_at"`
	Agencies    map[string]Agency   `json:"agencies"`
	Stops       map[string]Stop     `json:"stops"`
	Routes      map[string]Route    `json:"routes"`
	Trips       map[string]*Trip    `json:"trips"`
	Calendars   map[string]Calendar `json:"calendars"`
	Exceptions  []Exception         `json:"exceptions"`
	Shapes      map[string][]Point  `json:"shapes"`
	Frequencies []Frequency         `json:"frequencies"`
	Warnings    []string            `json:"warnings"`
}

func (d *Dataset) Timezone() (*time.Location, error) {
	for _, a := range d.Agencies {
		return time.LoadLocation(a.Timezone)
	}
	return nil, fmt.Errorf("no agency timezone")
}
func (d *Dataset) ServiceActive(id, date string) bool {
	for _, e := range d.Exceptions {
		if e.ServiceID == id && e.Date == date {
			return e.Added
		}
	}
	c, ok := d.Calendars[id]
	if !ok || date < c.Start || date > c.End {
		return false
	}
	t, err := time.Parse("2006-01-02", date)
	return err == nil && c.Days[int(t.Weekday())]
}

// ServiceTime follows GTFS's local noon minus twelve elapsed hours definition,
// rather than assuming that every service day begins at a civil midnight.
func ServiceTime(date string, seconds int, loc *time.Location) (time.Time, error) {
	t, e := time.ParseInLocation("2006-01-02", date, loc)
	if e != nil {
		return time.Time{}, e
	}
	noon := time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, loc)
	return noon.Add(time.Duration(seconds-43200) * time.Second), nil
}
func ParseTime(v string) (*int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	p := strings.Split(v, ":")
	if len(p) != 3 {
		return nil, fmt.Errorf("invalid GTFS time %q", v)
	}
	h, e := strconv.Atoi(p[0])
	m, e2 := strconv.Atoi(p[1])
	s, e3 := strconv.Atoi(p[2])
	if e != nil || e2 != nil || e3 != nil || h < 0 || h > 167 || m < 0 || m > 59 || s < 0 || s > 59 {
		return nil, fmt.Errorf("invalid GTFS time %q", v)
	}
	n := h*3600 + m*60 + s
	return &n, nil
}
func ParseDate(v string) (string, error) {
	t, e := time.Parse("20060102", v)
	if e != nil {
		return "", fmt.Errorf("invalid service date %q", v)
	}
	return t.Format("2006-01-02"), nil
}
func FormatTime(s *int) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("%02d:%02d:%02d", *s/3600, (*s/60)%60, *s%60)
}
func SortedKeys[V any](m map[string]V) []string {
	r := make([]string, 0, len(m))
	for k := range m {
		r = append(r, k)
	}
	sort.Strings(r)
	return r
}

// EffectiveTimes fills intermediate blank timepoints without changing source rows.
func EffectiveTimes(t *Trip) []int {
	r := make([]int, len(t.Stops))
	for i, s := range t.Stops {
		r[i] = -1
		if s.Arrival != nil {
			r[i] = *s.Arrival
		} else if s.Departure != nil {
			r[i] = *s.Departure
		}
	}
	for i := 0; i < len(r); i++ {
		if r[i] >= 0 {
			continue
		}
		l := i - 1
		j := i
		for j < len(r) && r[j] < 0 {
			j++
		}
		if l >= 0 && j < len(r) {
			for k := i; k < j; k++ {
				r[k] = r[l] + (r[j]-r[l])*(k-l)/(j-l)
			}
		}
		i = j - 1
	}
	return r
}
