package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"fleet-tracking/internal/fleet"
)

type recordingPublisher struct {
	reports []fleet.Vehicle
	fail    bool
}

func (p *recordingPublisher) Publish(_ context.Context, v fleet.Vehicle) error {
	p.reports = append(p.reports, v)
	if p.fail {
		return errors.New("NATS unavailable")
	}
	return nil
}

func TestTelemetryOnlyRESTAndRetry(t *testing.T) {
	publisher := &recordingPublisher{}
	s := New(fleet.Bus, publisher)
	s.IngestToken = "driver-key"
	api := httptest.NewServer(s.Handler())
	defer api.Close()

	for _, path := range []string{"/", "/api/vehicles"} {
		response, err := http.Get(api.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s should not be served: %d", path, response.StatusCode)
		}
	}
	telemetry := fleet.Telemetry{ID: "BUS-01", Kind: fleet.Bus, Lat: 15.3, Lon: -61.39, SpeedKPH: 10, Status: "in_service", ObservedAt: time.Now().UTC()}
	data, _ := json.Marshal(telemetry)
	send := func(auth string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, api.URL+"/api/telemetry", bytes.NewReader(data))
		req.Header.Set("Authorization", auth)
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	if got := send(""); got != http.StatusUnauthorized {
		t.Fatalf("unauthorized report: %d", got)
	}
	publisher.fail = true
	if got := send("Bearer driver-key"); got != http.StatusServiceUnavailable {
		t.Fatalf("NATS failure: %d", got)
	}
	publisher.fail = false
	if got := send("Bearer driver-key"); got != http.StatusNoContent {
		t.Fatalf("retry: %d", got)
	}
	if len(publisher.reports) != 2 || publisher.reports[1].ID != "BUS-01" {
		t.Fatalf("published reports: %+v", publisher.reports)
	}
}

func TestPublishesProjectionAndStaleTransition(t *testing.T) {
	publisher := &recordingPublisher{}
	s := New(fleet.Bus, publisher)
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	heading := 90.0
	report := fleet.Telemetry{ID: "BUS-02", Kind: fleet.Bus, Lat: 15.3, Lon: -61.39, SpeedKPH: 36, Heading: &heading, ObservedAt: now}
	if _, err := s.Store.Put(report, now); err != nil {
		t.Fatal(err)
	}
	stale := map[string]bool{}
	s.publishAt(context.Background(), now.Add(5*time.Second), stale)
	if len(publisher.reports) != 1 || !publisher.reports[0].Estimated || publisher.reports[0].Lon <= report.Lon || publisher.reports[0].HeadingDeg != 90 {
		t.Fatalf("projected report = %+v", publisher.reports)
	}
	s.publishAt(context.Background(), now.Add(20*time.Second), stale)
	if len(publisher.reports) != 1 {
		t.Fatal("published beyond projection horizon")
	}
	s.publishAt(context.Background(), now.Add(31*time.Second), stale)
	s.publishAt(context.Background(), now.Add(32*time.Second), stale)
	if len(publisher.reports) != 2 || !publisher.reports[1].Stale || publisher.reports[1].Estimated {
		t.Fatalf("stale transition = %+v", publisher.reports)
	}
}
