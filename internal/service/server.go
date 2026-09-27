package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"fleet-tracking/internal/fleet"
)

type Publisher interface {
	Publish(context.Context, fleet.Vehicle) error
}

type Server struct {
	Kind        fleet.Kind
	Store       *fleet.Store
	IngestToken string
	Publisher   Publisher
}

func New(kind fleet.Kind, publisher Publisher) *Server {
	return &Server{Kind: kind, Store: fleet.NewStore(), IngestToken: os.Getenv("FLEET_INGEST_TOKEN"), Publisher: publisher}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("POST /api/telemetry", s.ingest)
	return mux
}

func (s *Server) ingest(w http.ResponseWriter, r *http.Request) {
	if s.IngestToken == "" || r.Header.Get("Authorization") != "Bearer "+s.IngestToken {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	defer r.Body.Close()
	var t fleet.Telemetry
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		http.Error(w, "one telemetry object required", http.StatusBadRequest)
		return
	}
	if t.Kind != s.Kind {
		http.Error(w, "wrong driver kind", http.StatusBadRequest)
		return
	}
	v, err := s.Store.Put(t, time.Now().UTC())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if s.Publisher == nil {
		http.Error(w, "XACT NATS publisher unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := s.Publisher.Publish(r.Context(), v); err != nil {
		log.Printf("XACT NATS ingest failed for %s: %v", v.ID, err)
		http.Error(w, "XACT ingest unavailable; retry report", http.StatusServiceUnavailable)
		return
	}
	log.Printf("%s %s position %.5f,%.5f speed %.1f orientation %.1f status %q problem %t", v.Kind, v.ID, v.Lat, v.Lon, v.SpeedKPH, v.HeadingDeg, v.Status, v.Problem)
	w.WriteHeader(http.StatusNoContent)
}

// PublishUpdates keeps XACT's standard map moving between phone reports and
// announces a stale location once. Failed stale reports are retried.
func (s *Server) PublishUpdates(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	reportedStale := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.publishAt(ctx, now, reportedStale)
		}
	}
}

func (s *Server) publishAt(ctx context.Context, now time.Time, reportedStale map[string]bool) {
	if s.Publisher == nil {
		return
	}
	for _, v := range s.Store.Visible(s.Kind, fleet.Bounds{South: -90, West: -180, North: 90, East: 180}, now) {
		if v.Stale {
			if reportedStale[v.ID] {
				continue
			}
			if err := s.Publisher.Publish(ctx, v); err != nil {
				log.Printf("XACT stale update failed for %s: %v", v.ID, err)
			} else {
				reportedStale[v.ID] = true
				log.Printf("%s %s location stale since %s", v.Kind, v.ID, v.ObservedAt.Format(time.RFC3339))
			}
			continue
		}
		reportedStale[v.ID] = false
		if !v.Estimated || now.Sub(v.ObservedAt) > s.Store.Horizon {
			continue
		}
		if err := s.Publisher.Publish(ctx, v); err != nil {
			log.Printf("XACT projected update failed for %s: %v", v.ID, err)
		}
	}
}
