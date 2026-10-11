package publicbus

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

// Driver identification is a driver-entered name, audited against the
// authenticated enrolled device. It is not an independent login credential.
type driverSession struct {
	ID         string           `json:"id"`
	ReporterID string           `json:"reporter_id"`
	DriverID   string           `json:"driver_id"`
	DatasetID  string           `json:"dataset_id"`
	Assignment Assignment       `json:"assignment"`
	StartedAt  time.Time        `json:"started_at"`
	EndedAt    *time.Time       `json:"ended_at,omitempty"`
	Follow     *driverFollowRef `json:"follow,omitempty"`
}
type driverStartInput struct {
	RequestID string           `json:"request_id"`
	DriverID  string           `json:"driver_id"`
	VehicleID string           `json:"vehicle_id"`
	DatasetID string           `json:"dataset_id"`
	Trip      businput.TripRef `json:"trip"`
	Follow    *driverFollowRef `json:"follow,omitempty"`
}

func driverJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(data)
}
func driverDecode(w http.ResponseWriter, r *http.Request, v any) bool {
	defer r.Body.Close()
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid driver request", 400)
		return false
	}
	return true
}

// Locked reads and writes keep assignment validation and lifecycle changes
// atomic with respect to ingestion. Store.Mutate also checks the configuration
// revision so a concurrent dispatcher edit cannot overwrite a driver's start.
func (a *App) driverAuth(w http.ResponseWriter, r *http.Request) (Reporter, bool) {
	reporter, ok := a.mobileReporter(r)
	if !ok {
		http.Error(w, "unauthorized", 401)
	}
	return reporter, ok
}
func (a *App) driverBootstrap(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reporter, ok := a.driverAuth(w, r)
	if !ok {
		return
	}
	d := a.engine.Dataset
	if d == nil {
		http.Error(w, "schedule not active", 503)
		return
	}
	zone, err := d.Timezone()
	if err != nil {
		http.Error(w, "invalid service timezone", 503)
		return
	}
	routes := []map[string]string{}
	for id, route := range d.Routes {
		if enabled(a.routeOverrides, a.stopOverrides, "", id) && manualEnabled(a.manualStops, a.manualRoutes, "", id) {
			name := manualName(a.manualRoutes[id], route)
			if override := a.routeOverrides[id]; override.Name != "" {
				name = override.Name
			}
			routes = append(routes, map[string]string{"id": id, "name": name})
		}
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i]["name"] < routes[j]["name"] })
	sessions, err := decodeValues[driverSession](r.Context(), a.Store, "driver_session")
	if err != nil {
		http.Error(w, "session storage unavailable", 503)
		return
	}
	var current *driverSession
	now := time.Now()
	for _, s := range sessions {
		if a.driverSessionCurrentLocked(s, reporter.ID, now) && (current == nil || s.StartedAt.After(current.StartedAt)) {
			copy := s
			current = &copy
		}
	}
	followSources := a.driverFollowSourcesLocked()
	driverJSON(w, map[string]any{"dataset_id": d.ID, "service_date": now.In(zone).Format("2006-01-02"), "timezone": zone.String(), "source_id": reporter.SourceID, "routes": routes, "session": current, "report_interval_seconds": 10, "max_age_seconds": a.sources[reporter.SourceID].MaxAgeSeconds, "live_follow_enabled": a.driverFollowEnabled(), "live_follow_sources": followSources})
}
func (a *App) driverDepartures(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	_, ok := a.driverAuth(w, r)
	a.mu.Unlock()
	if !ok {
		return
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	raw, _ := json.Marshal(Filter{Date: r.URL.Query().Get("date"), RouteID: r.URL.Query().Get("route_id"), Offset: offset, Limit: 100})
	choices, err := a.tripChoices(r.Context(), raw)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	driverJSON(w, choices)
}
func (a *App) driverTripData(ref businput.TripRef) map[string]any {
	d := a.engine.Dataset
	if d == nil {
		return nil
	}
	t := d.Trips[ref.TripID]
	if t == nil {
		return nil
	}
	path := [][2]float64{}
	for _, p := range d.Shapes[t.ShapeID] {
		path = append(path, [2]float64{p.Lat, p.Lon})
	}
	stops := []gtfs.Stop{}
	for _, s := range t.Stops {
		if stop, ok := d.Stops[s.StopID]; ok {
			stops = append(stops, stop)
		}
	}
	if len(path) < 2 {
		for _, s := range stops {
			path = append(path, [2]float64{s.Lat, s.Lon})
		}
	}
	return map[string]any{"dataset_id": d.ID, "trip": ref, "route_name": d.Routes[t.RouteID].Name(), "destination": t.Headsign, "path": path, "stops": stops}
}
func (a *App) driverTrip(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.driverAuth(w, r); !ok {
		return
	}
	d := a.engine.Dataset
	if d == nil || r.URL.Query().Get("dataset_id") != d.ID {
		http.Error(w, "schedule changed; reload departures", 409)
		return
	}
	ref := businput.TripRef{TripID: r.URL.Query().Get("trip_id"), ServiceDate: r.URL.Query().Get("date"), StartTime: r.URL.Query().Get("start_time")}
	ref, _, ok := arrivals.NormalizeTrip(d, ref)
	if !ok || !enabled(a.routeOverrides, a.stopOverrides, "", ref.RouteID) || !manualEnabled(a.manualStops, a.manualRoutes, "", ref.RouteID) {
		http.Error(w, "trip unavailable", 404)
		return
	}
	driverJSON(w, a.driverTripData(ref))
}
func (a *App) driverStart(w http.ResponseWriter, r *http.Request) {
	var input driverStartInput
	if !driverDecode(w, r, &input) {
		return
	}
	a.configMu.Lock()
	defer a.configMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	reporter, ok := a.driverAuth(w, r)
	if !ok {
		return
	}
	input.DriverID = strings.TrimSpace(input.DriverID)
	validBus := businput.Token.MatchString(input.VehicleID) && len(input.VehicleID) <= 64
	if input.Follow != nil {
		validBus = validFollowVehicle(input.VehicleID)
		if !a.driverFollowEnabled() {
			http.Error(w, "live follow requires a demo or test backend", 403)
			return
		}
	}
	if !businput.Token.MatchString(input.RequestID) || input.DriverID == "" || len(input.DriverID) > 128 || !validBus {
		http.Error(w, "driver name and valid bus ID required", 400)
		return
	}
	sessions, err := decodeValues[driverSession](r.Context(), a.Store, "driver_session")
	if err != nil {
		http.Error(w, "session storage unavailable", 503)
		return
	}
	if s, exists := sessions[input.RequestID]; exists {
		if s.ReporterID != reporter.ID || s.DriverID != input.DriverID || s.DatasetID != input.DatasetID || s.Assignment.VehicleID != input.VehicleID || s.Assignment.Trip.Key() != input.Trip.Key() || s.Assignment.Trip.RouteID != input.Trip.RouteID || !sameDriverFollow(s.Follow, input.Follow) {
			http.Error(w, "request ID reused", 409)
			return
		}
		driverJSON(w, s)
		return
	}
	d := a.engine.Dataset
	ref, offset, valid := arrivals.NormalizeTrip(d, input.Trip)
	if !valid || d.ID != input.DatasetID || a.engine.Completed[ref.Key()] || !enabled(a.routeOverrides, a.stopOverrides, "", ref.RouteID) || !manualEnabled(a.manualStops, a.manualRoutes, "", ref.RouteID) {
		http.Error(w, "trip unavailable; reload departures", 409)
		return
	}
	zone, err := d.Timezone()
	if err != nil {
		http.Error(w, "invalid service timezone", 503)
		return
	}
	times := gtfs.EffectiveTimes(d.Trips[ref.TripID])
	if len(times) < 2 {
		http.Error(w, "trip has no schedule", 409)
		return
	}
	first, _ := gtfs.ServiceTime(ref.ServiceDate, times[0]+offset, zone)
	last, _ := gtfs.ServiceTime(ref.ServiceDate, times[len(times)-1]+offset, zone)
	now := time.Now().UTC()
	if now.Before(first.Add(-2*time.Hour)) || !now.Before(last.Add(2*time.Hour)) {
		http.Error(w, "trip is outside its start window", 409)
		return
	}
	until := last.Add(2 * time.Hour)
	if until.Sub(now) > 48*time.Hour {
		http.Error(w, "trip window too long", 409)
		return
	}
	for _, s := range sessions {
		if a.driverSessionCurrentLocked(s, reporter.ID, now) {
			http.Error(w, "end the current trip first", 409)
			return
		}
	}
	if input.Follow != nil {
		a.driverFollowStartLocked(w, r, reporter, input, ref, now, until)
		return
	}
	// A pre-authorized dispatcher assignment may be claimed by this device.
	assignment := Assignment{ID: input.RequestID, VehicleID: input.VehicleID, ReporterID: reporter.ID, Trip: ref, ValidFrom: now, ValidTo: until}
	for _, other := range a.assignments {
		if !now.Before(other.ValidTo) || !other.ValidFrom.Before(until) {
			continue
		}
		if other.ReporterID == reporter.ID && other.VehicleID == input.VehicleID && other.Trip.Key() == ref.Key() && !now.Before(other.ValidFrom) {
			assignment = other
			continue
		}
		if other.ReporterID == reporter.ID || other.VehicleID == input.VehicleID || a.Environment == "production" && other.Trip.Key() == ref.Key() {
			http.Error(w, "bus or departure already assigned", 409)
			return
		}
	}
	session := driverSession{ID: input.RequestID, ReporterID: reporter.ID, DriverID: input.DriverID, DatasetID: d.ID, Assignment: assignment, StartedAt: now}
	state, err := a.Store.State(r.Context())
	if err == nil {
		_, err = a.Store.Mutate(r.Context(), "device:"+reporter.ID, input.RequestID, "driver_start", state.Revision, input, func(tx *sql.Tx, _ int64) (any, error) {
			if err := a.Store.SetValue(r.Context(), tx, "assignment", assignment.ID, assignment); err != nil {
				return nil, err
			}
			return session, a.Store.SetValue(r.Context(), tx, "driver_session", session.ID, session)
		})
	}
	if err != nil {
		driverMutationError(w, err)
		return
	}
	a.assignments[assignment.ID] = assignment
	driverJSON(w, session)
}
func driverMutationError(w http.ResponseWriter, err error) {
	if errors.Is(err, busconfig.ErrConflict) {
		http.Error(w, "configuration changed; retry", 409)
	} else {
		http.Error(w, "session storage unavailable; retry same request", 503)
	}
}
func (a *App) ownedSession(w http.ResponseWriter, r *http.Request, reporter Reporter) (driverSession, bool) {
	sessions, err := decodeValues[driverSession](r.Context(), a.Store, "driver_session")
	if err != nil {
		http.Error(w, "session storage unavailable", 503)
		return driverSession{}, false
	}
	s, ok := sessions[r.PathValue("id")]
	if !ok || s.ReporterID != reporter.ID {
		http.Error(w, "session not found", 404)
		return s, false
	}
	return s, true
}
func (a *App) driverStatus(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reporter, ok := a.driverAuth(w, r)
	if !ok {
		return
	}
	s, ok := a.ownedSession(w, r, reporter)
	if !ok {
		return
	}
	if s.Follow != nil {
		driverJSON(w, a.driverFollowStatusLocked(s, time.Now().UTC()))
		return
	}
	now := time.Now()
	status := "awaiting_position"
	var delay *int
	var observed *time.Time
	confidence := "unavailable"
	assignment, eligible := a.assignments[s.Assignment.ID]
	if s.EndedAt != nil {
		status = "ended"
	} else if a.engine.Dataset == nil || a.engine.Dataset.ID != s.DatasetID || !eligible || assignment.ReporterID != reporter.ID || assignment.VehicleID != s.Assignment.VehicleID || !now.Before(assignment.ValidTo) || assignment.Trip.Key() != s.Assignment.Trip.Key() {
		status = "assignment_ended"
	} else if a.engine.Completed[s.Assignment.Trip.Key()] {
		status = "completed"
	} else if t := a.engine.Tracks[reporter.SourceID+"/"+s.Assignment.VehicleID]; t != nil && t.AssignmentID == s.Assignment.ID {
		status = t.State
		observed = &t.ObservedAt
		if t.Active() && now.Sub(t.ObservedAt) <= a.engine.Age(reporter.SourceID) && now.Sub(t.MatchedAt) <= a.engine.Age(reporter.SourceID) && !t.Deviation && t.Confidence != "unavailable" {
			delay = &t.Delay
			confidence = t.Confidence
		} else if t.Active() && now.Sub(t.ObservedAt) > a.engine.Age(reporter.SourceID) {
			status = "stale"
		} else if t.Deviation {
			status = "off_route"
		}
	}
	driverJSON(w, map[string]any{"session": s, "state": status, "delay_seconds": delay, "confidence": confidence, "observed_at": observed, "server_time": now.UTC()})
}
func (a *App) driverEnd(w http.ResponseWriter, r *http.Request) {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	reporter, ok := a.driverAuth(w, r)
	if !ok {
		return
	}
	s, ok := a.ownedSession(w, r, reporter)
	if !ok {
		return
	}
	if s.EndedAt != nil {
		driverJSON(w, s)
		return
	}
	if s.Follow != nil {
		a.driverFollowEndLocked(w, r, s)
		return
	}
	now := time.Now().UTC()
	s.EndedAt = &now
	assignment, exists := a.assignments[s.Assignment.ID]
	// Never close a dispatcher replacement or mark a different dataset complete.
	same := exists && assignment.ReporterID == reporter.ID && assignment.VehicleID == s.Assignment.VehicleID && assignment.Trip.Key() == s.Assignment.Trip.Key()
	complete := same && now.Before(assignment.ValidTo) && a.engine.Dataset != nil && a.engine.Dataset.ID == s.DatasetID
	if same {
		if now.Before(assignment.ValidTo) {
			assignment.ValidTo = now
		}
		s.Assignment = assignment
	}
	state, err := a.Store.State(r.Context())
	if err == nil {
		_, err = a.Store.Mutate(r.Context(), "device:"+reporter.ID, SecretHash("end/"+s.ID), "driver_end", state.Revision, s.ID, func(tx *sql.Tx, _ int64) (any, error) {
			if same {
				if err := a.Store.SetValue(r.Context(), tx, "assignment", assignment.ID, assignment); err != nil {
					return nil, err
				}
			}
			if complete {
				c := completion{s.DatasetID, s.Assignment.Trip, now}
				if err := a.Store.SetValue(r.Context(), tx, "trip_completion", s.DatasetID+"/"+s.Assignment.Trip.Key(), c); err != nil {
					return nil, err
				}
			}
			return s, a.Store.SetValue(r.Context(), tx, "driver_session", s.ID, s)
		})
	}
	if err != nil {
		driverMutationError(w, err)
		return
	}
	if same {
		a.assignments[assignment.ID] = assignment
	}
	if complete {
		a.engine.Completed[s.Assignment.Trip.Key()] = true
		a.savedCompletions[s.DatasetID+"/"+s.Assignment.Trip.Key()] = true
	}
	key := reporter.SourceID + "/" + s.Assignment.VehicleID
	if t := a.engine.Tracks[key]; t != nil && t.AssignmentID == s.Assignment.ID {
		reason := "assignment_ended"
		if complete {
			reason = "driver_completed"
		}
		a.engine.Retire(key, reason, now)
	}
	select {
	case a.syncNeeded <- struct{}{}:
	default:
	}
	driverJSON(w, s)
}
