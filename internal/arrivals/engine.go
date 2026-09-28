// Package arrivals calculates source-independent stop boards from schedules and observations.
package arrivals

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

type Estimate struct {
	Trip       businput.TripRef
	Delay      int
	Passed     int
	ObservedAt time.Time
	Progress   float64
	Source     string
}
type Arrival struct {
	TripID      string    `json:"trip_id"`
	Sequence    int       `json:"stop_sequence"`
	At          time.Time `json:"at"`
	Minutes     int       `json:"minutes"`
	Destination string    `json:"destination"`
	Source      string    `json:"source"`
}
type Board map[string]map[string][]Arrival
type Engine struct {
	Dataset             *gtfs.Dataset
	Estimates           map[string]Estimate
	Updates             map[string]businput.Event
	Vehicles            map[string]businput.Event
	Alerts              map[string]businput.Event
	MaxAge              time.Duration
	Horizon             time.Duration
	ProviderPredictions bool
	shapeDistances      map[string][]float64
	stopProgress        map[string][]float64
}

func New(d *gtfs.Dataset) *Engine {
	return &Engine{Dataset: d, Estimates: map[string]Estimate{}, Updates: map[string]businput.Event{}, Vehicles: map[string]businput.Event{}, Alerts: map[string]businput.Event{}, MaxAge: 90 * time.Second, Horizon: 2 * time.Hour, shapeDistances: map[string][]float64{}, stopProgress: map[string][]float64{}}
}
func (e *Engine) Apply(v businput.Event) {
	if v.Deleted {
		switch v.Type {
		case "trip_update":
			for k, old := range e.Updates {
				if old.Source == v.Source && old.EntityID == v.EntityID {
					delete(e.Updates, k)
				}
			}
		case "vehicle_observation":
			for k, old := range e.Vehicles {
				if old.Source == v.Source && old.EntityID == v.EntityID {
					delete(e.Vehicles, k)
				}
			}
		case "service_alert":
			delete(e.Alerts, v.Source+"/"+v.EntityID)
		}
		return
	}
	switch v.Type {
	case "vehicle_observation":
		if v.Position == nil {
			return
		}
		key := v.Source + "/" + v.Position.VehicleID
		old, ok := e.Vehicles[key]
		if ok && !v.ObservedAt.After(old.ObservedAt) {
			return
		}
		e.Vehicles[key] = v
		e.observe(v)
	case "trip_update":
		if v.Update == nil {
			return
		}
		key := v.Update.Trip.Key()
		old, ok := e.Updates[key]
		if !ok || v.ObservedAt.After(old.ObservedAt) {
			e.Updates[key] = v
		}
	case "service_alert":
		old, ok := e.Alerts[v.Source+"/"+v.EntityID]
		if !ok || v.ObservedAt.After(old.ObservedAt) {
			e.Alerts[v.Source+"/"+v.EntityID] = v
		}
	}
}
func (e *Engine) CompleteSnapshot(source, stream string, seen map[string]bool, at time.Time) {
	switch stream {
	case "positions":
		for k, v := range e.Vehicles {
			if v.Source == source && !seen[v.EntityID] && !v.ObservedAt.After(at) {
				delete(e.Vehicles, k)
			}
		}
	case "trips":
		for k, v := range e.Updates {
			if v.Source == source && !seen[v.EntityID] && !v.ObservedAt.After(at) {
				if v.Update != nil && v.Update.Trip.Relationship == "CANCELED" {
					continue
				}
				delete(e.Updates, k)
			}
		}
	case "alerts":
		for k, v := range e.Alerts {
			if v.Source == source && !seen[v.EntityID] && !v.ObservedAt.After(at) {
				delete(e.Alerts, k)
			}
		}
	}
}
func (e *Engine) observe(v businput.Event) {
	if e.Dataset == nil {
		return
	}
	p := v.Position
	t := e.Dataset.Trips[p.Trip.TripID]
	if t == nil || p.Trip.ServiceDate == "" || !e.Dataset.ServiceActive(t.ServiceID, p.Trip.ServiceDate) {
		return
	}
	if p.Accuracy != nil && *p.Accuracy > 100 {
		return
	}
	loc, err := e.Dataset.Timezone()
	if err != nil {
		return
	}
	times := gtfs.EffectiveTimes(t)
	base, err := gtfs.ServiceTime(p.Trip.ServiceDate, 0, loc)
	if err != nil {
		return
	}
	elapsed := int(v.ObservedAt.Sub(base).Seconds())
	if len(times) < 2 || elapsed < times[0]-3600 || elapsed > times[len(times)-1]+3600 {
		return
	}
	key := p.Trip.Key()
	prev, has := e.Estimates[key]
	if has && !v.ObservedAt.After(prev.ObservedAt) {
		return
	}
	progress, dist, ok := e.match(t, p.Lat, p.Lon, prev.Progress, has)
	if !ok || dist > 100 {
		return
	}
	stops := e.tripProgress(t)
	index := sort.Search(len(stops), func(i int) bool { return stops[i] >= progress })
	if index >= len(stops) {
		index = len(stops) - 1
	}
	scheduled := float64(times[index])
	if index > 0 && stops[index] > stops[index-1] && times[index] >= 0 && times[index-1] >= 0 {
		ratio := (progress - stops[index-1]) / (stops[index] - stops[index-1])
		scheduled = float64(times[index-1]) + ratio*float64(times[index]-times[index-1])
	}
	if scheduled < 0 {
		return
	}
	delay := elapsed - int(scheduled)
	if abs(delay) > 2700 {
		return
	}
	passed := -1
	for i, sp := range stops {
		if progress > sp+50 {
			passed = i
		}
	}
	if has && passed < prev.Passed {
		passed = prev.Passed
	}
	e.Estimates[key] = Estimate{Trip: p.Trip, Delay: delay, Passed: passed, ObservedAt: v.ObservedAt, Progress: progress, Source: v.Source}
}
func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
func Distance(lat1, lon1, lat2, lon2 float64) float64 {
	x := (lon2 - lon1) * 111320 * math.Cos((lat1+lat2)*math.Pi/360)
	y := (lat2 - lat1) * 111320
	return math.Hypot(x, y)
}
func project(lat, lon, aLat, aLon, bLat, bLon float64) (float64, float64) {
	scale := math.Cos(lat * math.Pi / 180)
	ax := (aLon - lon) * 111320 * scale
	ay := (aLat - lat) * 111320
	bx := (bLon - lon) * 111320 * scale
	by := (bLat - lat) * 111320
	dx, dy := bx-ax, by-ay
	f := 0.0
	if dx*dx+dy*dy > 0 {
		f = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/(dx*dx+dy*dy)))
	}
	return f, math.Hypot(ax+f*dx, ay+f*dy)
}
func (e *Engine) geometry(t *gtfs.Trip) ([]gtfs.Point, []float64) {
	points := e.Dataset.Shapes[t.ShapeID]
	key := "shape/" + t.ShapeID
	if len(points) < 2 {
		key = "trip/" + t.ID
		points = make([]gtfs.Point, len(t.Stops))
		for i, st := range t.Stops {
			s := e.Dataset.Stops[st.StopID]
			points[i] = gtfs.Point{Lat: s.Lat, Lon: s.Lon}
		}
	}
	dist, ok := e.shapeDistances[key]
	if !ok {
		dist = make([]float64, len(points))
		for i := 1; i < len(points); i++ {
			dist[i] = dist[i-1] + Distance(points[i-1].Lat, points[i-1].Lon, points[i].Lat, points[i].Lon)
		}
		e.shapeDistances[key] = dist
	}
	return points, dist
}
func (e *Engine) tripProgress(t *gtfs.Trip) []float64 {
	if p, ok := e.stopProgress[t.ID]; ok {
		return p
	}
	points, dist := e.geometry(t)
	out := make([]float64, len(t.Stops))
	min := 0.0
	for i, st := range t.Stops {
		s := e.Dataset.Stops[st.StopID]
		best := math.Inf(1)
		at := min
		for j := 1; j < len(points); j++ {
			f, d := project(s.Lat, s.Lon, points[j-1].Lat, points[j-1].Lon, points[j].Lat, points[j].Lon)
			p := dist[j-1] + f*(dist[j]-dist[j-1])
			if p+5 < min {
				continue
			}
			if d < best {
				best = d
				at = p
			}
		}
		out[i] = at
		min = at
		if i > 0 && st.StopID == t.Stops[i-1].StopID {
			out[i] = out[i-1]
		}
	}
	e.stopProgress[t.ID] = out
	return out
}
func (e *Engine) match(t *gtfs.Trip, lat, lon, previous float64, has bool) (float64, float64, bool) {
	points, dist := e.geometry(t)
	best := math.Inf(1)
	progress := 0.0
	ambiguous := false
	for i := 1; i < len(points); i++ {
		f, d := project(lat, lon, points[i-1].Lat, points[i-1].Lon, points[i].Lat, points[i].Lon)
		p := dist[i-1] + f*(dist[i]-dist[i-1])
		if has && (p < previous-50 || p > previous+3000) {
			continue
		}
		if d < best-5 {
			best = d
			progress = p
			ambiguous = false
		} else if !has && math.Abs(d-best) < 5 && math.Abs(p-progress) > 200 {
			ambiguous = true
		}
	}
	return progress, best, !ambiguous && !math.IsInf(best, 1)
}
func (e *Engine) Boards(now time.Time, enabled func(string, string) bool) Board {
	out := Board{}
	d := e.Dataset
	if d == nil {
		return out
	}
	loc, err := d.Timezone()
	if err != nil {
		return out
	}
	today := now.In(loc)
	maxSeconds := 0
	for _, t := range d.Trips {
		for _, v := range t.Stops {
			if v.Arrival != nil && *v.Arrival > maxSeconds {
				maxSeconds = *v.Arrival
			}
		}
	}
	lookback := maxSeconds/86400 + 1
	// Resolve service exceptions and realtime fallbacks once per board, rather
	// than scanning all exceptions and updates for every one of the feed's trips.
	active := map[string]map[string]bool{}
	for day := -lookback; day <= 1; day++ {
		local := today.AddDate(0, 0, day)
		date := local.Format("2006-01-02")
		active[date] = map[string]bool{}
		for id, c := range d.Calendars {
			active[date][id] = date >= c.Start && date <= c.End && c.Days[int(local.Weekday())]
		}
	}
	for _, x := range d.Exceptions {
		if byDate, ok := active[x.Date]; ok {
			byDate[x.ServiceID] = x.Added
		}
	}
	estimateByTripDate := map[string]Estimate{}
	for _, v := range e.Estimates {
		key := v.Trip.TripID + "/" + v.Trip.ServiceDate
		if prior, ok := estimateByTripDate[key]; !ok || v.ObservedAt.After(prior.ObservedAt) {
			estimateByTripDate[key] = v
		}
	}
	updateByTripDate := map[string]businput.Event{}
	for _, v := range e.Updates {
		if v.Update == nil {
			continue
		}
		key := v.Update.Trip.TripID + "/" + v.Update.Trip.ServiceDate
		if prior, ok := updateByTripDate[key]; !ok || v.ObservedAt.After(prior.ObservedAt) {
			updateByTripDate[key] = v
		}
	}
	freq := map[string][]gtfs.Frequency{}
	for _, f := range d.Frequencies {
		freq[f.TripID] = append(freq[f.TripID], f)
	}
	for _, id := range gtfs.SortedKeys(d.Trips) {
		t := d.Trips[id]
		times := gtfs.EffectiveTimes(t)
		for day := -lookback; day <= 1; day++ {
			date := today.AddDate(0, 0, day).Format("2006-01-02")
			if date < d.Start || date > d.End || !active[date][t.ServiceID] {
				continue
			}
			base, _ := gtfs.ServiceTime(date, 0, loc)
			offsets := []int{0}
			if len(freq[id]) > 0 {
				offsets = nil
				for _, f := range freq[id] {
					for start := f.Start; start < f.End; start += f.Headway {
						offsets = append(offsets, start-times[0])
					}
				}
			}
			for _, offset := range offsets {
				ref := businput.TripRef{TripID: id, ServiceDate: date}
				if len(freq[id]) > 0 {
					x := times[0] + offset
					ref.StartTime = gtfs.FormatTime(&x)
				}
				estimate, hasEstimate := e.Estimates[ref.Key()]
				if !hasEstimate && len(freq[id]) == 0 {
					estimate, hasEstimate = estimateByTripDate[id+"/"+date]
				}
				freshEstimate := hasEstimate && now.Sub(estimate.ObservedAt) <= e.MaxAge
				update, hasUpdate := e.Updates[ref.Key()]
				if !hasUpdate && len(freq[id]) == 0 {
					update, hasUpdate = updateByTripDate[id+"/"+date]
				}
				freshUpdate := hasUpdate && now.Sub(update.ObservedAt) <= e.MaxAge
				if !freshEstimate && !freshUpdate {
					first := base.Add(time.Duration(times[0]+offset) * time.Second)
					last := base.Add(time.Duration(times[len(times)-1]+offset) * time.Second)
					if last.Before(now.Add(-45*time.Minute)) || first.After(now.Add(3*time.Hour)) {
						continue
					}
				}
				if hasUpdate && update.Update.Trip.Relationship == "CANCELED" {
					continue
				}
				if freshUpdate && update.Update.Trip.Relationship != "" && update.Update.Trip.Relationship != "SCHEDULED" {
					continue
				}
				propagated := (*int)(nil)
				if freshUpdate && e.ProviderPredictions {
					propagated = update.Update.Delay
				}
				for i, st := range t.Stops {
					scheduled := base.Add(time.Duration(times[i]+offset) * time.Second)
					at := scheduled
					source := "scheduled"
					skip := false
					var su *businput.StopUpdate
					if freshUpdate {
						for j := range update.Update.Stops {
							v := &update.Update.Stops[j]
							if (v.Sequence != nil && *v.Sequence == st.Sequence) || (v.Sequence == nil && v.StopID == st.StopID && uniqueStop(t, st.StopID)) {
								su = v
								break
							}
						}
					}
					if su != nil && su.Relationship == "SKIPPED" {
						skip = true
					}
					if freshEstimate {
						if i <= estimate.Passed {
							skip = true
						}
						at = scheduled.Add(time.Duration(estimate.Delay) * time.Second)
						source = "estimated"
					}
					if freshUpdate && e.ProviderPredictions {
						if su != nil && su.Relationship == "NO_DATA" {
							propagated = nil
							at = scheduled
							source = "scheduled"
						} else {
							if su != nil && !skip {
								if su.Arrival != nil {
									at = time.Unix(*su.Arrival, 0)
									delay := int(at.Sub(scheduled).Seconds())
									propagated = &delay
									source = "realtime"
								} else if su.ArrivalDelay != nil {
									propagated = su.ArrivalDelay
									at = scheduled.Add(time.Duration(*propagated) * time.Second)
									source = "realtime"
								} else {
									propagated = nil
								}
								if su.DepartureDelay != nil {
									propagated = su.DepartureDelay
								} else if su.Departure != nil {
									dep := times[i]
									if st.Departure != nil {
										dep = *st.Departure
									}
									delay := int(time.Unix(*su.Departure, 0).Sub(base.Add(time.Duration(dep+offset) * time.Second)).Seconds())
									propagated = &delay
								}
							} else if propagated != nil {
								at = scheduled.Add(time.Duration(*propagated) * time.Second)
								source = "realtime"
							}
						}
					}
					if skip || times[i] < 0 || st.Pickup != 0 || !enabled(st.StopID, t.RouteID) || at.Before(now.Add(-30*time.Second)) || at.After(now.Add(e.Horizon)) {
						continue
					}
					mins := 0
					if at.Sub(now) > time.Minute {
						mins = int(math.Ceil(at.Sub(now).Minutes()))
					}
					head := t.Headsign
					if st.Headsign != "" {
						head = st.Headsign
					}
					if out[st.StopID] == nil {
						out[st.StopID] = map[string][]Arrival{}
					}
					out[st.StopID][t.RouteID] = append(out[st.StopID][t.RouteID], Arrival{fmt.Sprintf("%s/%s/%s", id, date, ref.StartTime), st.Sequence, at, mins, head, source})
				}
			}
		}
	}
	for _, routes := range out {
		for id, list := range routes {
			sort.Slice(list, func(i, j int) bool {
				if list[i].At.Equal(list[j].At) {
					return list[i].TripID < list[j].TripID
				}
				return list[i].At.Before(list[j].At)
			})
			if len(list) > 3 {
				list = list[:3]
			}
			routes[id] = list
		}
	}
	return out
}
func uniqueStop(t *gtfs.Trip, id string) bool {
	n := 0
	for _, st := range t.Stops {
		if st.StopID == id {
			n++
		}
	}
	return n == 1
}
func (e *Engine) updateFor(ref businput.TripRef, frequency bool) (businput.Event, bool) {
	if v, ok := e.Updates[ref.Key()]; ok {
		return v, true
	}
	if frequency {
		return businput.Event{}, false
	}
	var result businput.Event
	found := false
	for _, v := range e.Updates {
		r := v.Update.Trip
		if r.TripID == ref.TripID && r.ServiceDate == ref.ServiceDate {
			if !found || v.ObservedAt.After(result.ObservedAt) {
				result = v
				found = true
			}
		}
	}
	return result, found
}
func (e *Engine) AlertText(stop, route string, now time.Time) string {
	var out []string
	for _, v := range e.Alerts {
		a := v.Alert
		if a == nil || now.Sub(v.ObservedAt) > 10*time.Minute || (a.Starts != nil && now.Unix() < *a.Starts) || (a.Ends != nil && now.Unix() > *a.Ends) {
			continue
		}
		matched := len(a.StopIDs) == 0 && len(a.RouteIDs) == 0
		for _, id := range a.StopIDs {
			matched = matched || id == stop
		}
		for _, id := range a.RouteIDs {
			matched = matched || id == route
		}
		if matched {
			out = append(out, a.Text)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " · ")
}
