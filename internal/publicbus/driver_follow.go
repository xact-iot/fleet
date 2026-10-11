package publicbus

import (
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

type driverFollowRef struct {
	SourceID  string           `json:"source_id"`
	VehicleID string           `json:"vehicle_id"`
	Trip      businput.TripRef `json:"trip"`
}

type driverFollower struct {
	Engine *arrivals.Engine
	Until  time.Time
}

func validFollowVehicle(id string) bool {
	return strings.TrimSpace(id) != "" && len(id) <= 256 && !strings.ContainsFunc(id, unicode.IsControl)
}

func sameDriverFollow(left, right *driverFollowRef) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.SourceID == right.SourceID && left.VehicleID == right.VehicleID && left.Trip.Key() == right.Trip.Key() && left.Trip.RouteID == right.Trip.RouteID
}

func (a *App) driverFollowEnabled() bool { return a.Environment == "demo" || a.Environment == "test" }

func (a *App) driverFollowSourceLocked(id string) bool {
	src, exists := a.sources[id]
	return a.driverFollowEnabled() && exists && src.Enabled && !src.RequireAssignment && (src.Purpose == "demo" || src.Purpose == "test") && ValidateSource(src, a.Environment) == nil
}

func (a *App) driverFollowSourcesLocked() []map[string]string {
	sources := []map[string]string{}
	for id, src := range a.sources {
		if a.driverFollowSourceLocked(id) {
			name := src.Name
			if name == "" {
				name = id
			}
			sources = append(sources, map[string]string{"id": id, "name": name})
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i]["id"] < sources[j]["id"] })
	return sources
}

func (a *App) driverSessionCurrentLocked(s driverSession, reporter string, now time.Time) bool {
	if s.ReporterID != reporter || s.EndedAt != nil {
		return false
	}
	if s.Follow != nil {
		return a.engine.Dataset != nil && s.DatasetID == a.engine.Dataset.ID && now.Before(s.Assignment.ValidTo)
	}
	assignment, exists := a.assignments[s.Assignment.ID]
	return exists && assignment.ReporterID == reporter && assignment.VehicleID == s.Assignment.VehicleID && assignment.Trip.Key() == s.Assignment.Trip.Key() && now.Before(assignment.ValidTo)
}

// Provider IDs and display labels are different. Prefer an exact provider ID;
// accept a label only when it identifies one bus in the selected source(s).
func (a *App) driverLiveBusLocked(vehicle, source string) (businput.Event, int, error) {
	if !a.driverFollowEnabled() {
		return businput.Event{}, 403, errors.New("live follow requires a demo or test backend")
	}
	if !validFollowVehicle(vehicle) {
		return businput.Event{}, 400, errors.New("enter a bus ID or label")
	}
	if source != "" && !a.driverFollowSourceLocked(source) {
		return businput.Event{}, 403, errors.New("choose an enabled demo feed source")
	}
	var ids, labels []businput.Event
	for _, event := range a.engine.Vehicles {
		if event.Position == nil || !a.driverFollowSourceLocked(event.Source) || source != "" && event.Source != source {
			continue
		}
		if event.Position.VehicleID == vehicle {
			ids = append(ids, event)
		} else if event.Position.VehicleLabel == vehicle {
			labels = append(labels, event)
		}
	}
	matches := ids
	if len(matches) == 0 {
		matches = labels
	}
	if len(matches) == 0 {
		return businput.Event{}, 404, errors.New("bus not found in the live demo feed")
	}
	if len(matches) > 1 {
		return businput.Event{}, 409, errors.New("bus ID or label is ambiguous; choose a feed source or use its exact bus ID")
	}
	event := matches[0]
	ref, _, valid := arrivals.NormalizeTrip(a.engine.Dataset, event.Position.Trip)
	if !valid || !enabled(a.routeOverrides, a.stopOverrides, "", ref.RouteID) || !manualEnabled(a.manualStops, a.manualRoutes, "", ref.RouteID) {
		return event, 409, errors.New("bus trip cannot be resolved against the active timetable")
	}
	position := *event.Position
	position.Trip = ref
	event.Position = &position
	return event, 200, nil
}

func (a *App) driverLiveBus(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.driverAuth(w, r); !ok {
		return
	}
	event, code, err := a.driverLiveBusLocked(strings.TrimSpace(r.URL.Query().Get("vehicle_id")), r.URL.Query().Get("source_id"))
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	now := time.Now().UTC()
	ref := event.Position.Trip
	_, offset, _ := arrivals.NormalizeTrip(a.engine.Dataset, ref)
	t := a.engine.Dataset.Trips[ref.TripID]
	times := gtfs.EffectiveTimes(t)
	zone, err := a.engine.Dataset.Timezone()
	if err != nil {
		http.Error(w, "invalid service timezone", 503)
		return
	}
	first, _ := gtfs.ServiceTime(ref.ServiceDate, times[0]+offset, zone)
	last, _ := gtfs.ServiceTime(ref.ServiceDate, times[len(times)-1]+offset, zone)
	departure := times[0] + offset
	choice := tripChoice{Trip: ref, RouteName: a.engine.Dataset.Routes[ref.RouteID].Name(), Destination: t.Headsign, Direction: t.Direction, Departure: gtfs.FormatTime(&departure), DepartureAt: first.UnixMilli(), EndAt: last.UnixMilli()}
	follow := driverFollowRef{SourceID: event.Source, VehicleID: event.Position.VehicleID, Trip: ref}
	age := a.engine.Age(event.Source)
	fresh := now.Sub(event.ObservedAt) <= age && !event.ObservedAt.After(now.Add(30*time.Second))
	driverJSON(w, map[string]any{"dataset_id": a.engine.Dataset.ID, "service_date": ref.ServiceDate, "route_id": ref.RouteID, "choice": choice, "follow": follow, "position": event.Position, "observed_at": event.ObservedAt, "fresh": fresh, "max_age_seconds": int(age.Seconds()), "server_time": now, "reason": "Filled from this bus's live adapter trip."})
}

// A follow session has no global assignment. Its private calculator receives
// copies of feed observations with the selected timetable and original clock.
func (a *App) driverFollowStartLocked(w http.ResponseWriter, r *http.Request, reporter Reporter, input driverStartInput, ref businput.TripRef, now, until time.Time) {
	event, code, err := a.driverLiveBusLocked(input.Follow.VehicleID, input.Follow.SourceID)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	expected := &driverFollowRef{SourceID: event.Source, VehicleID: event.Position.VehicleID, Trip: event.Position.Trip}
	if !sameDriverFollow(expected, input.Follow) || input.VehicleID != expected.VehicleID {
		http.Error(w, "bus trip changed; refresh the live bus before starting", 409)
		return
	}
	if now.Sub(event.ObservedAt) > a.engine.Age(event.Source) || event.ObservedAt.After(now.Add(30*time.Second)) {
		http.Error(w, "bus feed is stale; wait for a fresh position", 409)
		return
	}
	for _, assignment := range a.assignments {
		if assignment.ReporterID == reporter.ID && now.Before(assignment.ValidTo) && assignment.ValidFrom.Before(until) {
			http.Error(w, "end the current phone assignment first", 409)
			return
		}
	}
	s := driverSession{ID: input.RequestID, ReporterID: reporter.ID, DriverID: input.DriverID, DatasetID: a.engine.Dataset.ID, Follow: expected, StartedAt: now, Assignment: Assignment{ID: input.RequestID, ReporterID: reporter.ID, VehicleID: input.VehicleID, Trip: ref, ValidFrom: now, ValidTo: until}}
	state, err := a.Store.State(r.Context())
	if err == nil {
		_, err = a.Store.Mutate(r.Context(), "device:"+reporter.ID, input.RequestID, "driver_follow_start", state.Revision, input, func(tx *sql.Tx, _ int64) (any, error) {
			return s, a.Store.SetValue(r.Context(), tx, "driver_session", s.ID, s)
		})
	}
	if err != nil {
		driverMutationError(w, err)
		return
	}
	driverJSON(w, s)
}

func (a *App) driverFollowStatusLocked(s driverSession, now time.Time) map[string]any {
	result := map[string]any{"session": s, "state": "feed_unavailable", "delay_seconds": nil, "confidence": "unavailable", "observed_at": nil, "server_time": now, "max_age_seconds": int(a.engine.Age(s.Follow.SourceID).Seconds())}
	for id, follower := range a.driverFollowers {
		if !now.Before(follower.Until) {
			delete(a.driverFollowers, id)
		}
	}
	if s.EndedAt != nil {
		result["state"] = "ended"
		return result
	}
	if !a.driverFollowEnabled() {
		result["state"] = "follow_disabled"
		return result
	}
	if a.engine.Dataset == nil || a.engine.Dataset.ID != s.DatasetID || !now.Before(s.Assignment.ValidTo) {
		result["state"] = "assignment_ended"
		return result
	}
	if !a.driverFollowSourceLocked(s.Follow.SourceID) {
		return result
	}
	event, exists := a.engine.Vehicles[s.Follow.SourceID+"/"+s.Follow.VehicleID]
	if !exists || event.Position == nil {
		return result
	}
	ref, _, valid := arrivals.NormalizeTrip(a.engine.Dataset, event.Position.Trip)
	if !valid || ref.Key() != s.Follow.Trip.Key() {
		result["state"] = "trip_changed"
		return result
	}
	if !enabled(a.routeOverrides, a.stopOverrides, "", s.Assignment.Trip.RouteID) || !manualEnabled(a.manualStops, a.manualRoutes, "", s.Assignment.Trip.RouteID) {
		result["state"] = "assignment_ended"
		return result
	}
	follower := a.driverFollowers[s.ID]
	if follower == nil || follower.Engine.Dataset != a.engine.Dataset {
		e := arrivals.New(a.engine.Dataset)
		e.Policy = a.engine.Policy
		e.Policy.TerminalEnabled = false // Ending this isolated demo never completes the provider trip.
		follower = &driverFollower{Engine: e, Until: s.Assignment.ValidTo}
		if a.driverFollowers == nil {
			a.driverFollowers = map[string]*driverFollower{}
		}
		a.driverFollowers[s.ID] = follower
	}
	e := follower.Engine
	e.SourceMaxAges[event.Source] = a.engine.Age(event.Source)
	position := *event.Position
	position.Trip, position.AssignmentID = s.Assignment.Trip, s.ID
	sample := event
	sample.Position = &position
	key := sample.Source + "/" + position.VehicleID
	if previous := e.Vehicles[key]; previous.Position == nil || event.ObservedAt.After(previous.ObservedAt) {
		e.ApplyAt(sample, now)
	}
	e.Advance(now)
	result["position"], result["observed_at"] = event.Position, event.ObservedAt
	if now.Sub(event.ObservedAt) > e.Age(event.Source) {
		result["state"] = "stale"
		return result
	}
	if track := e.Tracks[key]; track != nil {
		result["state"] = track.State
		if track.Deviation {
			result["state"] = "off_route"
		} else if track.Active() && now.Sub(track.MatchedAt) <= e.Age(event.Source) && track.Confidence != "unavailable" {
			result["delay_seconds"], result["confidence"] = track.Delay, track.Confidence
		}
	}
	return result
}

func (a *App) driverFollowEndLocked(w http.ResponseWriter, r *http.Request, s driverSession) {
	now := time.Now().UTC()
	s.EndedAt = &now
	state, err := a.Store.State(r.Context())
	if err == nil {
		_, err = a.Store.Mutate(r.Context(), "device:"+s.ReporterID, SecretHash("follow-end/"+s.ID), "driver_follow_end", state.Revision, s.ID, func(tx *sql.Tx, _ int64) (any, error) {
			return s, a.Store.SetValue(r.Context(), tx, "driver_session", s.ID, s)
		})
	}
	if err != nil {
		driverMutationError(w, err)
		return
	}
	delete(a.driverFollowers, s.ID)
	driverJSON(w, s)
}
