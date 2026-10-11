package publicbus

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"fleet-tracking/internal/businput"
)

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		a.mu.Lock()
		ready := a.engine.Dataset != nil
		a.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "schedule_ready": ready})
	})
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		ready := a.engine.Dataset != nil
		a.mu.Unlock()
		if !ready {
			http.Error(w, "schedule not active", 503)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /api/telemetry", a.mobile)
	mux.HandleFunc("GET /api/driver/bootstrap", a.driverBootstrap)
	mux.HandleFunc("GET /api/driver/departures", a.driverDepartures)
	mux.HandleFunc("GET /api/driver/suggestion", a.driverSuggestion)
	mux.HandleFunc("GET /api/driver/live-bus", a.driverLiveBus)
	mux.HandleFunc("GET /api/driver/trip", a.driverTrip)
	mux.HandleFunc("POST /api/driver/start", a.driverStart)
	mux.HandleFunc("GET /api/driver/session/{id}", a.driverStatus)
	mux.HandleFunc("POST /api/driver/session/{id}/end", a.driverEnd)
	return mux
}

// Caller holds a.mu. The same enrollment authorizes telemetry and driver APIs.
func (a *App) mobileReporter(r *http.Request) (Reporter, bool) {
	id := r.Header.Get("X-Device-ID")
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	reporter, ok := a.reporters[id]
	src, sourceOK := a.sources[reporter.SourceID]
	hash := SecretHash(bearer)
	return reporter, ok && reporter.Enabled && bearer != "" && subtle.ConstantTimeCompare([]byte(hash), []byte(reporter.TokenHash)) == 1 && sourceOK && src.Enabled && src.RequireAssignment && ValidateSource(src, a.Environment) == nil
}
func (a *App) mobile(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("X-Device-ID")
	a.mu.Lock()
	reporter, ok := a.mobileReporter(r)
	assignments := sortedValues(a.assignments)
	a.mu.Unlock()
	if !ok {
		http.Error(w, "unauthorized", 401)
		return
	}
	defer r.Body.Close()
	var b businput.Batch
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, businput.MaxBatchBytes))
	dec.DisallowUnknownFields()
	if e := dec.Decode(&b); e != nil || b.Version != 1 || b.Snapshot != nil || len(b.Events) == 0 || len(b.Events) > 200 {
		http.Error(w, "invalid observation batch", 400)
		return
	}
	var trailing any
	if dec.Decode(&trailing) != io.EOF {
		http.Error(w, "invalid observation batch", 400)
		return
	}
	for i := range b.Events {
		v := &b.Events[i]
		if v.Type != "vehicle_observation" || v.Position == nil {
			http.Error(w, "vehicle not assigned to this device", 403)
			return
		}
		var selected *Assignment
		for j := range assignments {
			x := &assignments[j]
			if x.ReporterID == id && x.VehicleID == v.Position.VehicleID && !v.ObservedAt.Before(x.ValidFrom) && v.ObservedAt.Before(x.ValidTo) {
				if selected != nil {
					http.Error(w, "ambiguous vehicle assignment", 409)
					return
				}
				selected = x
			}
		}
		if selected == nil || v.Position.AssignmentID != selected.ID {
			http.Error(w, "valid assignment required", 403)
			return
		}
		v.Source = reporter.SourceID
		v.ID = id + "/" + v.ID
		v.Epoch = id + "/" + v.Epoch
		v.Position.Trip = selected.Trip
	}
	raw, e := json.Marshal(b)
	if e != nil || len(raw) > businput.MaxBatchBytes {
		http.Error(w, "batch too large", 413)
		return
	}
	b.ID = id + "/" + b.ID
	raw, _ = json.Marshal(b)
	var reply businput.Reply
	// Both hosted and independently deployed ingress use the same NATS consumer.
	if a.NATS == nil {
		http.Error(w, "input transport unavailable", 503)
		return
	}
	subject, _ := businput.Subject(a.Tenant, a.Scope, reporter.SourceID)
	ctx := r.Context()
	msg, e := a.NATS.RequestWithContext(ctx, subject, raw)
	if e != nil {
		http.Error(w, "input unavailable; retry same batch", 503)
		return
	}
	if json.Unmarshal(msg.Data, &reply) != nil {
		http.Error(w, "invalid input acknowledgement", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if !reply.OK {
		w.WriteHeader(400)
	}
	json.NewEncoder(w).Encode(reply)
}

var _ = time.Second
