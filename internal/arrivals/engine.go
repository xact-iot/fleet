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
	Trip         businput.TripRef
	VehicleID    string
	VehicleLabel string
	Delay        int
	Passed       int
	ObservedAt   time.Time
	Progress     float64
	Source       string
	Confidence   string
}
type Arrival struct {
	TripID       string    `json:"trip_id"`
	VehicleID    string    `json:"vehicle_id,omitempty"`
	VehicleLabel string    `json:"vehicle_label,omitempty"`
	Sequence     int       `json:"stop_sequence"`
	At           time.Time `json:"at"`
	Minutes      int       `json:"minutes"`
	Destination  string    `json:"destination"`
	Source       string    `json:"source"`
	Delay        int       `json:"delay_seconds"`
	Confidence   string    `json:"confidence"`
	ObservedAt   time.Time `json:"observed_at,omitempty"`
}
type Board map[string]map[string][]Arrival
type Engine struct {
	Outcomes            []*Track
	Counts              map[string]int
	Policy              Policy
	Tracks              map[string]*Track
	Completed           map[string]bool
	SourceMaxAges       map[string]time.Duration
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
	return &Engine{Counts: map[string]int{}, Policy: DefaultPolicy(), Tracks: map[string]*Track{}, Completed: map[string]bool{}, SourceMaxAges: map[string]time.Duration{}, Dataset: d, Estimates: map[string]Estimate{}, Updates: map[string]businput.Event{}, Vehicles: map[string]businput.Event{}, Alerts: map[string]businput.Event{}, MaxAge: 90 * time.Second, Horizon: 2 * time.Hour, shapeDistances: map[string][]float64{}, stopProgress: map[string][]float64{}}
}
func (e *Engine) Apply(v businput.Event) { e.ApplyAt(v, v.ObservedAt) }
func (e *Engine) ApplyAt(v businput.Event, now time.Time) {
	e.Advance(now)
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
					e.Retire(k, "source_removed", now)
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
		normalized, _, valid := NormalizeTrip(e.Dataset, v.Position.Trip)
		if valid {
			pos := *v.Position
			pos.Trip = normalized
			v.Position = &pos
		}
		key := v.Source + "/" + v.Position.VehicleID
		if !e.beginObservation(v, now) {
			return
		}
		old, ok := e.Vehicles[key]
		if ok && !v.ObservedAt.After(old.ObservedAt) {
			return
		}
		v.Position = e.withBearing(v, old)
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
				e.Retire(k, "source_removed", at)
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
	prev, has := e.Estimates[p.Trip.Key()]
	delete(e.Estimates, p.Trip.Key())
	ref, offset, valid := NormalizeTrip(e.Dataset, p.Trip)
	t := e.Dataset.Trips[p.Trip.TripID]
	track := e.Tracks[v.Source+"/"+p.VehicleID]
	if track == nil {
		return
	}
	track.Confidence = "unavailable"
	if !valid {
		return
	}

	loc, err := e.Dataset.Timezone()
	if err != nil {
		return
	}
	times := gtfs.EffectiveTimes(t)
	for i := range times {
		if times[i] >= 0 {
			times[i] += offset
		}
	}
	base, err := gtfs.ServiceTime(p.Trip.ServiceDate, 0, loc)
	if err != nil {
		return
	}
	elapsed := int(v.ObservedAt.Sub(base).Seconds())
	if len(times) < 2 {
		return
	}
	key := ref.Key()
	if has && !v.ObservedAt.After(prev.ObservedAt) {
		return
	}
	delete(e.Estimates, key)
	previous := track.Progress
	hasProgress := track.matchCount > 0
	var heading *float64
	if p.Speed != nil && *p.Speed > 2 {
		heading = p.Bearing
	}
	progress, dist, ok := e.match(t, p.Lat, p.Lon, previous, hasProgress, heading)
	points, _ := e.geometry(t)
	distance := math.Inf(1)
	for i := 1; i < len(points); i++ {
		_, candidate := project(p.Lat, p.Lon, points[i-1].Lat, points[i-1].Lon, points[i].Lat, points[i].Lon)
		distance = math.Min(distance, candidate)
	}
	e.quality(v, t, track, progress, distance, ok && dist <= 100)
	if !track.Active() || track.Confidence == "unavailable" {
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
		from := times[index-1]
		if departure := t.Stops[index-1].Departure; departure != nil && *departure+offset >= from && *departure+offset <= times[index] {
			from = *departure + offset
		}
		scheduled = float64(from) + ratio*float64(times[index]-from)
	}
	if scheduled < 0 {
		track.Confidence = "unavailable"
		return
	}
	delay := elapsed - int(scheduled)
	if has && v.ObservedAt.Sub(prev.ObservedAt) <= e.Age(v.Source) && abs(delay-prev.Delay) < 120 {
		delay = (delay + prev.Delay) / 2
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
	track.Delay = delay
	e.Estimates[key] = Estimate{Trip: ref, VehicleID: p.VehicleID, VehicleLabel: p.VehicleLabel, Delay: delay, Passed: passed, ObservedAt: v.ObservedAt, Progress: progress, Source: v.Source, Confidence: track.Confidence}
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
		if i == len(t.Stops)-1 && len(points) > 1 && Distance(s.Lat, s.Lon, points[len(points)-1].Lat, points[len(points)-1].Lon) < 50 {
			at = dist[len(dist)-1]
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
func (e *Engine) match(t *gtfs.Trip, lat, lon, previous float64, has bool, heading ...*float64) (float64, float64, bool) {
	points, dist := e.geometry(t)
	best := math.Inf(1)
	progress := 0.0
	ambiguous := false
	for i := 1; i < len(points); i++ {
		f, d := project(lat, lon, points[i-1].Lat, points[i-1].Lon, points[i].Lat, points[i].Lon)
		p := dist[i-1] + f*(dist[i]-dist[i-1])
		if len(heading) > 0 && heading[0] != nil {
			angle := math.Abs(bearing(points[i-1].Lat, points[i-1].Lon, points[i].Lat, points[i].Lon) - *heading[0])
			if angle > 180 {
				angle = 360 - angle
			}
			if angle > 100 {
				continue
			}
		}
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
	if !has && ambiguous && len(t.Stops) > 0 {
		first := e.Dataset.Stops[t.Stops[0].StopID]
		if Distance(lat, lon, first.Lat, first.Lon) < 50 && progress < 100 {
			ambiguous = false
		}
	}
	return progress, best, !ambiguous && !math.IsInf(best, 1)
}
func (e *Engine) Boards(now time.Time, enabled func(string, string) bool) Board {
	e.Advance(now)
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
	// Keep the bus identity available for schedule fallback while its trip
	// remains active, even when GPS quality cannot support an estimate.
	vehicleByTrip := map[string]businput.Event{}
	for key, v := range e.Vehicles {
		track := e.Tracks[key]
		if v.Position == nil || track == nil || !track.Active() {
			continue
		}
		ref, _, valid := NormalizeTrip(d, v.Position.Trip)
		if !valid {
			continue
		}
		if prior, ok := vehicleByTrip[ref.Key()]; !ok || v.ObservedAt.After(prior.ObservedAt) {
			vehicleByTrip[ref.Key()] = v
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
				if e.Completed[ref.Key()] {
					continue
				}
				estimate, hasEstimate := e.Estimates[ref.Key()]
				if !hasEstimate && len(freq[id]) == 0 {
					estimate, hasEstimate = estimateByTripDate[id+"/"+date]
				}
				freshEstimate := hasEstimate && now.Sub(estimate.ObservedAt) <= e.Age(estimate.Source)
				update, hasUpdate := e.Updates[ref.Key()]
				if !hasUpdate && len(freq[id]) == 0 {
					update, hasUpdate = updateByTripDate[id+"/"+date]
				}
				freshUpdate := hasUpdate && now.Sub(update.ObservedAt) <= e.Age(update.Source)
				vehicleID, vehicleLabel := "", ""
				if v, ok := vehicleByTrip[ref.Key()]; ok {
					vehicleID, vehicleLabel = v.Position.VehicleID, v.Position.VehicleLabel
				} else if freshUpdate {
					vehicleID, vehicleLabel = update.Update.VehicleID, update.Update.VehicleLabel
				}
				if freshEstimate {
					vehicleID, vehicleLabel = estimate.VehicleID, estimate.VehicleLabel
				}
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
						remaining := math.Max(0, e.tripProgress(t)[i]-estimate.Progress)
						earliest := estimate.ObservedAt.Add(time.Duration(remaining/30) * time.Second)
						if at.Before(earliest) {
							at = earliest
						}
						source = "estimated"
						if departure := t.Stops[0].Departure; departure != nil && estimate.Progress <= e.tripProgress(t)[0]+20 && estimate.ObservedAt.Before(base.Add(time.Duration(*departure+offset)*time.Second)) {
							at = scheduled
							source = "scheduled"
						}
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
					arrivalVehicleID, arrivalVehicleLabel := vehicleID, vehicleLabel
					if source == "realtime" && (update.Update.VehicleID != "" || update.Update.VehicleLabel != "") {
						arrivalVehicleID, arrivalVehicleLabel = update.Update.VehicleID, update.Update.VehicleLabel
					}
					out[st.StopID][t.RouteID] = append(out[st.StopID][t.RouteID], Arrival{TripID: fmt.Sprintf("%s/%s/%s", id, date, ref.StartTime), VehicleID: arrivalVehicleID, VehicleLabel: arrivalVehicleLabel, Sequence: st.Sequence, At: at, Minutes: mins, Destination: head, Source: source, Delay: int(at.Sub(scheduled).Seconds()), Confidence: func() string {
						if source == "estimated" {
							return estimate.Confidence
						}
						return source
					}(), ObservedAt: func() time.Time {
						if source == "estimated" {
							return estimate.ObservedAt
						}
						if source == "realtime" {
							return update.ObservedAt
						}
						return time.Time{}
					}()})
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
