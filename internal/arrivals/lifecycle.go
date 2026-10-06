package arrivals

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"strings"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

// Policy thresholds are deliberately independent of the source ETA freshness.
type Policy struct {
	Inactivity        time.Duration `json:"inactivity"`
	TerminalEnabled   bool          `json:"terminal_enabled"`
	DeviationEnabled  bool          `json:"deviation_enabled"`
	TerminalRadius    float64       `json:"terminal_radius_m"`
	TerminalDwell     time.Duration `json:"terminal_dwell"`
	DeviationDistance float64       `json:"deviation_distance_m"`
	DeviationDuration time.Duration `json:"deviation_duration"`
	RecoveryDistance  float64       `json:"recovery_distance_m"`
	RecoveryDuration  time.Duration `json:"recovery_duration"`
}

func DefaultPolicy() Policy {
	return Policy{time.Hour, true, true, 100, 90 * time.Second, 150, 60 * time.Second, 75, 30 * time.Second}
}

type Track struct {
	DatasetID          string           `json:"dataset_id"`
	VehicleID          string           `json:"vehicle_id"`
	Source             string           `json:"source"`
	Session            string           `json:"session"`
	DeviceName         string           `json:"device_name"`
	Trip               businput.TripRef `json:"trip"`
	AssignmentID       string           `json:"assignment_id,omitempty"`
	State              string           `json:"state"`
	Reason             string           `json:"reason,omitempty"`
	StartedAt          time.Time        `json:"started_at"`
	ObservedAt         time.Time        `json:"observed_at"`
	ChangedAt          time.Time        `json:"changed_at"`
	Progress           float64          `json:"progress_m"`
	Remaining          float64          `json:"remaining_m"`
	NextStop           string           `json:"next_stop_id"`
	NextSequence       int              `json:"next_stop_sequence"`
	Delay              int              `json:"delay_seconds"`
	Confidence         string           `json:"confidence"`
	Deviation          bool             `json:"deviation"`
	Distance           float64          `json:"distance_from_route_m"`
	DeviationSince     time.Time        `json:"deviation_since,omitempty"`
	MatchedAt          time.Time        `json:"matched_at,omitempty"`
	matchCount         int
	evidenceAt         time.Time
	initialProgress    float64
	terminalSince      time.Time
	terminalCount      int
	terminalObservedAt time.Time
	offSince           time.Time
	offCount           int
	recoverySince      time.Time
}

func (t *Track) Active() bool { return t.State == "active" || t.State == "stale" }
func SessionName(vehicle string) (string, string) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	session := hex.EncodeToString(b[:])
	var name strings.Builder
	for _, c := range vehicle {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			name.WriteRune(c)
		} else {
			name.WriteByte('_')
		}
		if name.Len() >= 30 {
			break
		}
	}
	return session, "bus_" + name.String() + "_" + session
}
func (e *Engine) Age(source string) time.Duration {
	if age := e.SourceMaxAges[source]; age > 0 {
		return age
	}
	return e.MaxAge
}
func (e *Engine) Retire(key, reason string, now time.Time) {
	t := e.Tracks[key]
	if t == nil || !t.Active() {
		return
	}
	t.State = "inactive"
	if reason == "terminal" || reason == "terminal_stale" {
		t.State = "completed"
		e.Completed[t.Trip.Key()] = true
	}
	t.Reason = reason
	t.ChangedAt = now
	t.Confidence = "unavailable"
	e.Outcomes = append(e.Outcomes, t)
	e.Counts["retired_"+reason]++
	delete(e.Estimates, t.Trip.Key())
	delete(e.Vehicles, key)
}

// TerminalCompletionDue also lets the publisher wake at a terminal deadline
// after a shorter source freshness limit has already made the track stale.
func (e *Engine) TerminalCompletionDue(t *Track, now time.Time) bool {
	age := now.Sub(t.ObservedAt)
	return t.Active() && e.Policy.TerminalEnabled && !t.terminalObservedAt.IsZero() && t.terminalObservedAt.Equal(t.ObservedAt) && age > e.Age(t.Source) && age >= e.Policy.TerminalDwell
}

func (e *Engine) Advance(now time.Time) {
	for key, t := range e.Tracks {
		if !t.Active() {
			continue
		}
		age := now.Sub(t.ObservedAt)
		// A final-stop observation followed by silence is a different outcome
		// from losing telemetry mid-route. Evaluate it before publishing stale.
		if e.TerminalCompletionDue(t, now) {
			e.Retire(key, "terminal_stale", now)
		} else if age >= e.Policy.Inactivity {
			e.Retire(key, "inactivity", now)
		} else if age > e.Age(t.Source) && t.State != "stale" {
			t.State = "stale"
			e.Counts["stale"]++
			t.ChangedAt = now
			delete(e.Estimates, t.Trip.Key())
		}
	}
}
func (e *Engine) beginObservation(v businput.Event, now time.Time) bool {
	p := v.Position
	key := v.Source + "/" + p.VehicleID
	t := e.Tracks[key]
	if t != nil && !v.ObservedAt.After(t.ObservedAt) {
		e.Counts["out_of_order"]++
		return false
	}
	if now.Sub(v.ObservedAt) > e.Age(v.Source) || e.Completed[p.Trip.Key()] {
		e.Counts["historical_only"]++
		return false
	}
	if t == nil || !t.Active() || t.Trip.Key() != p.Trip.Key() || t.AssignmentID != p.AssignmentID {
		if t != nil && t.Active() {
			e.Retire(key, "next_trip", now)
		}
		session, name := SessionName(p.VehicleID)
		datasetID := ""
		if e.Dataset != nil {
			datasetID = e.Dataset.ID
		}
		t = &Track{DatasetID: datasetID, VehicleID: p.VehicleID, Source: v.Source, Session: session, DeviceName: name, Trip: p.Trip, AssignmentID: p.AssignmentID, StartedAt: now, ChangedAt: now, Confidence: "unavailable"}
		e.Tracks[key] = t
		e.Counts["activated"]++
	}
	if t.State != "active" {
		t.ChangedAt = now
	}
	t.State = "active"
	t.Reason = ""
	t.ObservedAt = v.ObservedAt
	return true
}

// NormalizeTrip gives every calculation the same route and frequency-instance clock.
func NormalizeTrip(d *gtfs.Dataset, ref businput.TripRef) (businput.TripRef, int, bool) {
	if d == nil {
		return ref, 0, false
	}
	if _, err := time.Parse("2006-01-02", ref.ServiceDate); err != nil || d.Start != "" && ref.ServiceDate < d.Start || d.End != "" && ref.ServiceDate > d.End {
		return ref, 0, false
	}
	t := d.Trips[ref.TripID]
	if t == nil || ref.ServiceDate == "" || !d.ServiceActive(t.ServiceID, ref.ServiceDate) || ref.RouteID != "" && ref.RouteID != t.RouteID {
		return ref, 0, false
	}
	ref.RouteID = t.RouteID
	times := gtfs.EffectiveTimes(t)
	if len(times) < 2 || times[0] < 0 {
		return ref, 0, false
	}
	hasFrequency := false
	for _, f := range d.Frequencies {
		if f.TripID != t.ID {
			continue
		}
		hasFrequency = true
		start, err := gtfs.ParseTime(ref.StartTime)
		if err == nil && start != nil && f.Exact && f.Headway > 0 && *start >= f.Start && *start < f.End && (*start-f.Start)%f.Headway == 0 {
			return ref, *start - times[0], true
		}
	}
	if hasFrequency {
		return ref, 0, false
	}
	if ref.StartTime != "" {
		start, err := gtfs.ParseTime(ref.StartTime)
		if err != nil || start == nil || *start != times[0] {
			return ref, 0, false
		}
		ref.StartTime = ""
	}
	return ref, 0, true
}
func (e *Engine) quality(v businput.Event, t *gtfs.Trip, track *Track, progress, distance float64, matched bool) {
	p := v.Position
	at := v.ObservedAt
	track.terminalObservedAt = time.Time{}
	if !track.evidenceAt.IsZero() && at.Sub(track.evidenceAt) > e.Age(v.Source) {
		track.terminalSince = time.Time{}
		track.terminalCount = 0
		track.offSince = time.Time{}
		track.offCount = 0
		track.recoverySince = time.Time{}
	}
	track.evidenceAt = at
	accuracy := 0.0
	if p.Accuracy != nil {
		accuracy = *p.Accuracy
	}
	track.Confidence = "unavailable"
	track.NextStop = ""
	track.NextSequence = 0
	if math.IsInf(distance, 0) || math.IsNaN(distance) {
		distance = 0
	}
	track.Distance = distance
	shapeOK := len(e.Dataset.Shapes[t.ShapeID]) >= 2
	if accuracy > 100 {
		e.Counts["poor_accuracy"]++
		track.offSince = time.Time{}
		track.offCount = 0
		track.recoverySince = time.Time{}
		track.terminalSince = time.Time{}
		track.terminalCount = 0
		delete(e.Estimates, p.Trip.Key())
		return
	}
	if e.Policy.DeviationEnabled && shapeOK {
		if distance-accuracy > e.Policy.DeviationDistance {
			if track.offSince.IsZero() {
				track.offSince = at
			}
			track.offCount++
			track.recoverySince = time.Time{}
			if track.offCount >= 3 && at.Sub(track.offSince) >= e.Policy.DeviationDuration {
				if !track.Deviation {
					track.ChangedAt = at
				}
				track.Deviation = true
				track.DeviationSince = track.offSince
			}
		} else {
			track.offSince = time.Time{}
			track.offCount = 0
			if track.Deviation && distance+accuracy < e.Policy.RecoveryDistance {
				if track.recoverySince.IsZero() {
					track.recoverySince = at
				}
				if at.Sub(track.recoverySince) >= e.Policy.RecoveryDuration {
					track.Deviation = false
					track.ChangedAt = at
					track.DeviationSince = time.Time{}
				}
			} else {
				track.recoverySince = time.Time{}
			}
		}
	}
	if !matched || distance > 100 || track.Deviation {
		e.Counts["unmatched"]++
		e.updateTerminal(v, t, track, false)
		delete(e.Estimates, p.Trip.Key())
		return
	}
	if !track.MatchedAt.IsZero() {
		elapsed := at.Sub(track.MatchedAt).Seconds()
		if elapsed <= 0 || progress-track.Progress > math.Max(100, elapsed*45) {
			delete(e.Estimates, p.Trip.Key())
			track.terminalSince = time.Time{}
			track.terminalCount = 0
			return
		}
	}
	if track.matchCount == 0 {
		track.initialProgress = progress
	}
	track.matchCount++
	track.Progress = math.Max(track.Progress, progress)
	track.MatchedAt = at
	stops := e.tripProgress(t)
	if len(stops) < 2 {
		return
	}
	track.Remaining = math.Max(0, stops[len(stops)-1]-track.Progress)
	track.Confidence = "matched"
	if !shapeOK {
		track.Confidence = "approximate"
	}
	for i, sp := range stops {
		if sp >= track.Progress-20 {
			track.NextStop = t.Stops[i].StopID
			track.NextSequence = t.Stops[i].Sequence
			break
		}
	}
	e.updateTerminal(v, t, track, true)
}

// Final no-pickup stops form a terminal area, including a last passenger
// drop-off followed by a nearby operational endpoint. Ordinary stops earlier
// in the trip cannot supply terminal evidence merely by being close on a map.
func (e *Engine) updateTerminal(v businput.Event, trip *gtfs.Trip, track *Track, matched bool) {
	p := v.Position
	terminal := e.Policy.TerminalEnabled && len(trip.Stops) >= 2 && !track.Deviation && track.Distance <= 100
	accuracy := 0.0
	if p.Accuracy != nil {
		accuracy = *p.Accuracy
	}
	terminal = terminal && accuracy <= 100 && (p.Speed == nil || *p.Speed <= 2)
	stops := e.tripProgress(trip)
	if len(stops) < 2 {
		terminal = false
	} else {
		terminal = terminal && track.matchCount >= 3 && track.Progress-track.initialProgress >= math.Min(200, (stops[len(stops)-1]-stops[0])*0.25)
	}
	if terminal {
		last := len(trip.Stops) - 1
		final := e.Dataset.Stops[trip.Stops[last].StopID]
		first := last
		for first > 0 && trip.Stops[first-1].Pickup == 1 {
			stop := e.Dataset.Stops[trip.Stops[first-1].StopID]
			if Distance(stop.Lat, stop.Lon, final.Lat, final.Lon) > e.Policy.TerminalRadius {
				break
			}
			first--
		}
		// Provider stop sequence disambiguates repeated route geometry, where
		// the position matcher can lag behind the bus. Without it, require
		// a current successful match into the terminal's along-route window.
		if p.Sequence != nil {
			terminal = *p.Sequence >= trip.Stops[first].Sequence && *p.Sequence <= trip.Stops[last].Sequence
		} else {
			terminal = matched && track.Progress >= stops[first]-e.Policy.TerminalRadius
		}
		radius := math.Max(25, e.Policy.TerminalRadius-accuracy)
		near := false
		for i := first; i <= last; i++ {
			stop := e.Dataset.Stops[trip.Stops[i].StopID]
			near = near || Distance(p.Lat, p.Lon, stop.Lat, stop.Lon) <= radius
		}
		terminal = terminal && near
	}
	if !terminal {
		track.terminalSince = time.Time{}
		track.terminalCount = 0
		return
	}
	track.terminalObservedAt = v.ObservedAt
	if track.terminalSince.IsZero() {
		track.terminalSince = v.ObservedAt
	}
	track.terminalCount++
	if track.terminalCount >= 3 && v.ObservedAt.Sub(track.terminalSince) >= e.Policy.TerminalDwell {
		e.Retire(v.Source+"/"+p.VehicleID, "terminal", v.ObservedAt)
	}
}
