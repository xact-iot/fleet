package publicbus

import (
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
)

type driverSuggestionInput struct {
	VehicleID, RouteID, Date string
	Lat, Lon, Accuracy       float64
	ObservedAt               time.Time
}

type driverSuggestionResult struct {
	DatasetID   string      `json:"dataset_id"`
	ServiceDate string      `json:"service_date"`
	RouteID     string      `json:"route_id,omitempty"`
	Choice      *tripChoice `json:"choice"`
	Reason      string      `json:"reason"`
}

// Suggestions are read-only. The normal start endpoint remains the authority
// for assignments, conflicts, and the driver's explicitly confirmed trip.
func (a *App) driverSuggestion(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reporter, ok := a.driverAuth(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	in := driverSuggestionInput{VehicleID: strings.TrimSpace(q.Get("vehicle_id")), RouteID: q.Get("route_id"), Date: q.Get("date")}
	if !businput.Token.MatchString(in.VehicleID) || len(in.VehicleID) > 64 {
		http.Error(w, "valid bus ID required", 400)
		return
	}
	if in.Date != "" {
		if _, err := time.Parse("2006-01-02", in.Date); err != nil {
			http.Error(w, "invalid service date", 400)
			return
		}
	}
	in.Lat, _ = strconv.ParseFloat(q.Get("lat"), 64)
	in.Lon, _ = strconv.ParseFloat(q.Get("lon"), 64)
	in.Accuracy, _ = strconv.ParseFloat(q.Get("accuracy"), 64)
	in.ObservedAt, _ = time.Parse(time.RFC3339Nano, q.Get("observed_at"))
	// Missing or malformed GPS cannot provide a location preference.
	for _, key := range []string{"lat", "lon", "accuracy"} {
		v, err := strconv.ParseFloat(q.Get(key), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			in.ObservedAt = time.Time{}
		}
	}
	now := time.Now().UTC()
	sessions, err := decodeValues[driverSession](r.Context(), a.Store, "driver_session")
	if err != nil {
		http.Error(w, "session storage unavailable", 503)
		return
	}
	result, err := a.suggestDriverTripLocked(reporter, in, now, sessions)
	if err != nil {
		http.Error(w, "schedule unavailable", 503)
		return
	}
	driverJSON(w, result)
}

func (a *App) suggestDriverTripLocked(reporter Reporter, in driverSuggestionInput, now time.Time, sessions map[string]driverSession) (driverSuggestionResult, error) {
	d := a.engine.Dataset
	if d == nil {
		return driverSuggestionResult{}, errors.New("schedule not active")
	}
	zone, err := d.Timezone()
	if err != nil {
		return driverSuggestionResult{}, err
	}
	local := now.In(zone)
	result := driverSuggestionResult{DatasetID: d.ID, ServiceDate: local.Format("2006-01-02"), Reason: "No available departure near the current time. Choose a route and service date."}
	dates := []string{in.Date}
	if in.Date != "" {
		result.ServiceDate = in.Date
	} else {
		// GTFS times can extend through 167:59:59. Include older service days
		// and tomorrow for departures whose two-hour start window is open.
		dates = nil
		for day := -7; day <= 1; day++ {
			dates = append(dates, local.AddDate(0, 0, day).Format("2006-01-02"))
		}
	}
	var previous *driverSession
	for _, session := range sessions {
		if session.Follow != nil {
			continue
		}
		owner, exists := a.reporters[session.ReporterID]
		if exists && owner.SourceID == reporter.SourceID && session.Assignment.VehicleID == in.VehicleID && session.EndedAt != nil && !session.EndedAt.After(now) && now.Sub(*session.EndedAt) <= 24*time.Hour && (previous == nil || session.EndedAt.After(*previous.EndedAt)) {
			copy := session
			previous = &copy
		}
	}
	freshGPS := !in.ObservedAt.IsZero() && now.Sub(in.ObservedAt) >= -30*time.Second && now.Sub(in.ObservedAt) <= time.Minute && in.Accuracy >= 0 && in.Accuracy <= 100 && math.Abs(in.Lat) <= 90 && math.Abs(in.Lon) <= 180
	type rankedChoice struct {
		choice tripChoice
		rank   int
		delta  int64
		reason string
	}
	var candidates []rankedChoice
	for _, date := range dates {
		choices, err := a.tripChoicesLocked(d, date, in.RouteID)
		if err != nil {
			return result, err
		}
		for _, choice := range choices {
			first, last := time.UnixMilli(choice.DepartureAt), time.UnixMilli(choice.EndAt)
			until := last.Add(2 * time.Hour)
			if now.Before(first.Add(-2*time.Hour)) || !now.Before(until) || until.Sub(now) > 48*time.Hour {
				continue
			}
			rank, reason := 3, "Suggested from the scheduled departure nearest the current time."
			if previous != nil && previous.Assignment.Trip.RouteID == choice.Trip.RouteID {
				rank, reason = 2, "Suggested from this bus's most recent route and the current timetable."
			}
			trip := d.Trips[choice.Trip.TripID]
			if freshGPS && len(trip.Stops) > 0 {
				if stop, exists := d.Stops[trip.Stops[0].StopID]; exists && arrivals.Distance(in.Lat, in.Lon, stop.Lat, stop.Lon) <= 1000 {
					rank, reason = 1, "Suggested from a nearby departure stop and the current timetable."
				}
			}
			conflict := false
			for _, other := range a.assignments {
				if !now.Before(other.ValidTo) || !other.ValidFrom.Before(until) {
					continue
				}
				if other.ReporterID == reporter.ID && other.VehicleID == in.VehicleID && other.Trip.Key() == choice.Trip.Key() && !now.Before(other.ValidFrom) {
					rank, reason = 0, "Filled from this bus's current assignment."
					continue
				}
				if other.ReporterID == reporter.ID || other.VehicleID == in.VehicleID || a.Environment == "production" && other.Trip.Key() == choice.Trip.Key() {
					conflict = true
					break
				}
			}
			if conflict {
				continue
			}
			delta := choice.DepartureAt - now.UnixMilli()
			if delta < 0 {
				delta = -delta
			}
			candidates = append(candidates, rankedChoice{choice, rank, delta, reason})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		if left.rank != right.rank {
			return left.rank < right.rank
		}
		if left.delta != right.delta {
			return left.delta < right.delta
		}
		// Prefer the upcoming departure when equally close, then use a stable key.
		if left.choice.DepartureAt != right.choice.DepartureAt {
			return left.choice.DepartureAt > right.choice.DepartureAt
		}
		return left.choice.Trip.Key() < right.choice.Trip.Key()
	})
	if len(candidates) > 0 {
		result.Choice = &candidates[0].choice
		result.ServiceDate = result.Choice.Trip.ServiceDate
		result.RouteID = result.Choice.Trip.RouteID
		result.Reason = candidates[0].reason
	} else if in.RouteID != "" {
		result.RouteID = in.RouteID
	} else {
		var routes []string
		for id := range d.Routes {
			if enabled(a.routeOverrides, a.stopOverrides, "", id) && manualEnabled(a.manualStops, a.manualRoutes, "", id) {
				routes = append(routes, id)
				if previous != nil && previous.Assignment.Trip.RouteID == id {
					result.RouteID = id
				}
			}
		}
		if result.RouteID == "" && len(routes) == 1 {
			result.RouteID = routes[0]
		}
	}
	return result, nil
}
