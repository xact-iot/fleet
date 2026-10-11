package publicbus

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
)

type completion struct {
	Dataset string           `json:"dataset"`
	Trip    businput.TripRef `json:"trip"`
	At      time.Time        `json:"at"`
}

// advanceLocked persists new trip completions before acknowledgment or RTDB deletion.
// Other lifecycle history is queued for best-effort background writes.
func (a *App) advanceLocked(ctx context.Context, now time.Time) error {
	e := a.engine
	e.Advance(now)
	for key, t := range e.Tracks {
		if t.Active() {
			src := a.sources[t.Source]
			if !src.Enabled || ValidateSource(src, a.Environment) != nil {
				e.Retire(key, "source_disabled", now)
			} else if src.RequireAssignment {
				assignment, ok := a.assignments[t.AssignmentID]
				reporter, reporterOK := a.reporters[assignment.ReporterID]
				ref, _, valid := arrivals.NormalizeTrip(e.Dataset, assignment.Trip)
				if !valid || !ok || !reporterOK || !reporter.Enabled || reporter.SourceID != t.Source || assignment.VehicleID != t.VehicleID || ref.Key() != t.Trip.Key() || now.Before(assignment.ValidFrom) || !now.Before(assignment.ValidTo) {
					e.Retire(key, "assignment_ended", now)
				}
			}
		}
	}
	outcomes := append([]*arrivals.Track{}, e.Outcomes...)
	for _, t := range e.Tracks {
		outcomes = append(outcomes, t)
	}
	pending := map[string]completion{}
	for _, t := range outcomes {
		if t.State == "completed" && e.Dataset != nil {
			id := t.DatasetID + "/" + t.Trip.Key()
			if !a.savedCompletions[id] {
				pending[id] = completion{t.DatasetID, t.Trip, t.ChangedAt}
			}
		}
	}
	if len(pending) > 0 {
		tx, err := a.Store.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for id, v := range pending {
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if _, err = a.Store.TxExec(ctx, tx, `INSERT INTO config_value(kind,id,data) VALUES('trip_completion',?,?) ON CONFLICT(kind,id) DO NOTHING`, id, string(raw)); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		for id := range pending {
			a.savedCompletions[id] = true
		}
	}
	for _, t := range outcomes {
		outcome := fmt.Sprintf("%s/%s/%s/%d", t.Session, t.State, t.Reason, t.ChangedAt.UnixNano())
		if a.recordedOutcomes[t.Session] != outcome {
			a.queueHistory("lifecycle/"+outcome, t.Source, a.sources[t.Source].Purpose, "lifecycle", t.ChangedAt, t)
			a.recordedOutcomes[t.Session] = outcome
			select {
			case a.syncNeeded <- struct{}{}:
			default:
			}
		}
	}
	e.Outcomes = nil
	return nil
}
func (a *App) applyEventLocked(src Source, v businput.Event, now time.Time) {
	if v.Position != nil && v.Type == "vehicle_observation" && src.RequireAssignment {
		p := v.Position
		assignment, ok := a.assignments[p.AssignmentID]
		reporter, reporterOK := a.reporters[assignment.ReporterID]
		if !ok || !reporterOK || !reporter.Enabled || reporter.SourceID != src.ID || assignment.VehicleID != p.VehicleID || v.ObservedAt.Before(assignment.ValidFrom) || !v.ObservedAt.Before(assignment.ValidTo) || !now.Before(assignment.ValidTo) {
			a.engine.Counts["unassigned"]++
			return
		}
		ref, _, valid := arrivals.NormalizeTrip(a.engine.Dataset, assignment.Trip)
		if !valid {
			a.engine.Counts["unmatched_trip"]++
			return
		}
		pos := *p
		pos.Trip = ref
		v.Position = &pos
	}
	a.engine.ApplyAt(v, now)
}

// ConfigureLifecycleFromEnv accepts explicit operational tuning without changing source freshness.
func (a *App) ConfigureLifecycleFromEnv() error {
	p := arrivals.DefaultPolicy()
	for name, target := range map[string]*time.Duration{"PUBLIC_BUS_INACTIVITY_TIMEOUT": &p.Inactivity, "PUBLIC_BUS_TERMINAL_DWELL": &p.TerminalDwell, "PUBLIC_BUS_DEVIATION_DURATION": &p.DeviationDuration, "PUBLIC_BUS_RECOVERY_DURATION": &p.RecoveryDuration} {
		if raw := os.Getenv(name); raw != "" {
			v, err := time.ParseDuration(raw)
			if err != nil || v <= 0 {
				return fmt.Errorf("invalid %s", name)
			}
			*target = v
		}
	}
	for name, target := range map[string]*float64{"PUBLIC_BUS_TERMINAL_RADIUS_M": &p.TerminalRadius, "PUBLIC_BUS_DEVIATION_DISTANCE_M": &p.DeviationDistance, "PUBLIC_BUS_RECOVERY_DISTANCE_M": &p.RecoveryDistance} {
		if raw := os.Getenv(name); raw != "" {
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v <= 0 || math.IsInf(v, 0) || math.IsNaN(v) {
				return fmt.Errorf("invalid %s", name)
			}
			*target = v
		}
	}
	for name, target := range map[string]*bool{"PUBLIC_BUS_TERMINAL_COMPLETION": &p.TerminalEnabled, "PUBLIC_BUS_DEVIATION_DETECTION": &p.DeviationEnabled} {
		if raw := os.Getenv(name); raw != "" {
			v, err := strconv.ParseBool(raw)
			if err != nil {
				return fmt.Errorf("invalid %s", name)
			}
			*target = v
		}
	}
	if p.RecoveryDistance >= p.DeviationDistance {
		return fmt.Errorf("recovery corridor must be narrower than deviation corridor")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.engine.Policy = p
	return nil
}

// Wake synchronization at lifecycle deadlines even between minute board updates.
func (a *App) lifecycleDue(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range a.engine.Tracks {
		if !t.Active() {
			continue
		}
		age := now.Sub(t.ObservedAt)
		if age >= a.engine.Policy.Inactivity || t.State == "active" && age > a.engine.Age(t.Source) || a.engine.TerminalCompletionDue(t, now) {
			return true
		}
		if src := a.sources[t.Source]; !src.Enabled || ValidateSource(src, a.Environment) != nil {
			return true
		} else if src.RequireAssignment {
			assignment, ok := a.assignments[t.AssignmentID]
			if !ok || !now.Before(assignment.ValidTo) {
				return true
			}
		}
	}
	return false
}
