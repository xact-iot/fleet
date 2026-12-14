package xact

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fleet-tracking/internal/fleet"
	nats "github.com/nats-io/nats.go"
)

type fakeRequester struct {
	subject string
	data    []byte
	reply   string
}

func (f *fakeRequester) RequestWithContext(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
	f.subject, f.data = subject, data
	return &nats.Msg{Data: []byte(f.reply)}, nil
}

func TestPublishesNormalizedEventToXACT(t *testing.T) {
	conn := &fakeRequester{reply: `{"status":"accepted"}`}
	p, err := NewPublisher(conn, "default", "roseau")
	if err != nil {
		t.Fatal(err)
	}
	observed := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	v := fleet.Vehicle{Telemetry: fleet.Telemetry{ID: "BUS-01", Kind: fleet.Bus, Lat: 15.3, Lon: -61.39, SpeedKPH: 25, Status: "in_service", ObservedAt: observed}, HeadingDeg: 360, Estimated: true}
	if err := p.Publish(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if conn.subject != "xact.internal.ingest_request.default.zone.roseau.PUBLIC_BUS.BUS-01" {
		t.Fatalf("subject = %q", conn.subject)
	}
	var event ingestEvent
	if err := json.Unmarshal(conn.data, &event); err != nil {
		t.Fatal(err)
	}
	if event.Tenant != "default" || event.Zone != "roseau" || event.DeviceType != "PUBLIC_BUS" || event.DeviceName != "BUS-01" {
		t.Fatalf("routing = %+v", event)
	}
	meta := event.TagData.Groups["meta"]
	if meta["lat"] != 15.3 || meta["lon"] != -61.39 || meta["orientation"] != float64(360) || meta["online"] != true || meta["estimated"] != true || meta["ts"] != float64(observed.UnixMilli()) {
		t.Fatalf("meta = %+v", meta)
	}
	if event.TagData.Groups["status"]["speed_kph"] != float64(25) || event.TagData.TSUnixMilli == 0 {
		t.Fatalf("tag data = %+v", event.TagData)
	}
}

func TestRejectsNATSReplyAndUnsafeSubject(t *testing.T) {
	conn := &fakeRequester{reply: `{"status":"busy","error":"queue full"}`}
	p, err := NewPublisher(conn, "default", "")
	if err != nil {
		t.Fatal(err)
	}
	v := fleet.Vehicle{Telemetry: fleet.Telemetry{ID: "BUS-01", Kind: fleet.Bus, ObservedAt: time.Now()}}
	if err := p.Publish(context.Background(), v); err == nil {
		t.Fatal("busy reply accepted")
	}
	v.ID = "BUS.01"
	if err := p.Publish(context.Background(), v); err == nil {
		t.Fatal("unsafe subject accepted")
	}
	if _, err := NewPublisher(conn, "bad.tenant", ""); err == nil {
		t.Fatal("unsafe tenant accepted")
	}
}

func TestPublishNestedDeviceContainers(t *testing.T) {
	for _, zone := range []string{"", "roseau"} {
		conn := &fakeRequester{reply: `{"status":"accepted"}`}
		p, err := NewPublisher(conn, "default", zone)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.PublishDevice(context.Background(), "PUBLIC_BUS.PUBLIC_BUS_STOP", "Davie_St_50001", nil); err != nil {
			t.Fatal(err)
		}
		prefix := "xact.internal.ingest_request.default."
		if zone != "" {
			prefix += "zone." + zone + "."
		}
		if conn.subject != prefix+"PUBLIC_BUS.PUBLIC_BUS_STOP.Davie_St_50001" {
			t.Fatalf("wrong nested subject: %s", conn.subject)
		}
		var event ingestEvent
		if err := json.Unmarshal(conn.data, &event); err != nil || event.DeviceType != "PUBLIC_BUS.PUBLIC_BUS_STOP" {
			t.Fatalf("wrong nested event: %+v, %v", event, err)
		}
		if err := p.PublishDevice(context.Background(), "PUBLIC_BUS.BUSES", "vehicle_one", nil); err != nil {
			t.Fatal(err)
		}
		if conn.subject != prefix+"PUBLIC_BUS.BUSES.vehicle_one" {
			t.Fatalf("wrong bus subject: %s", conn.subject)
		}

		for _, path := range []string{"PUBLIC_BUS.*", "PUBLIC_BUS.>", "PUBLIC_BUS..STOP", ".STOP", "STOP."} {
			if err := p.PublishDevice(context.Background(), path, "stop", nil); err == nil {
				t.Fatalf("unsafe path accepted: %s", path)
			}
		}
	}
}

func TestDeleteUsesSeparateAuthorizedSubject(t *testing.T) {
	conn := &fakeRequester{reply: `{"status":"accepted"}`}
	p, err := NewPublisher(conn, "default", "north")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.DeleteDevice(context.Background(), "PUBLIC_BUS.BUSES", "bus_session"); err != nil {
		t.Fatal(err)
	}
	if conn.subject != "xact.internal.delete_request.default.zone.north.PUBLIC_BUS.BUSES.bus_session" {
		t.Fatal(conn.subject)
	}
	var evt ingestEvent
	json.Unmarshal(conn.data, &evt)
	if evt.Operation != "delete" {
		t.Fatal("missing delete operation")
	}
	conn.reply = `{"status":"error","error":"failed"}`
	if err = p.DeleteDevice(context.Background(), "PUBLIC_BUS.BUSES", "bus_session"); err == nil {
		t.Fatal("delete failure ignored")
	}
	if err = p.DeleteDevice(context.Background(), "PUBLIC_BUS.BUSES", "*"); err == nil {
		t.Fatal("unsafe identity accepted")
	}
}

func TestDeleteDeviceSessionUsesVehicleIDAndCarriesSession(t *testing.T) {
	conn := &fakeRequester{reply: `{"status":"accepted"}`}
	p, err := NewPublisher(conn, "default", "north")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.DeleteDeviceSession(context.Background(), "PUBLIC_BUS.BUSES", "81207", "trip-one"); err != nil {
		t.Fatal(err)
	}
	if conn.subject != "xact.internal.delete_request.default.zone.north.PUBLIC_BUS.BUSES.81207" {
		t.Fatal(conn.subject)
	}
	var event ingestEvent
	if err = json.Unmarshal(conn.data, &event); err != nil {
		t.Fatal(err)
	}
	if event.Session != "trip-one" || event.DeviceName != "81207" || event.Operation != "delete" {
		t.Fatalf("session delete payload: %#v", event)
	}
}

func TestTemplatesPublishZonelessAndInstancesCarryTemplateName(t *testing.T) {
	conn := &fakeRequester{reply: `{"status":"accepted"}`}
	p, err := NewPublisher(conn, "default", "roseau")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.PublishTemplate(ctx, "PublicBus", map[string]map[string]any{"status": {"deviation": false}}); err != nil {
		t.Fatal(err)
	}
	var event ingestEvent
	if err := json.Unmarshal(conn.data, &event); err != nil {
		t.Fatal(err)
	}
	if conn.subject != "xact.internal.ingest_request.default.Templates.PublicBus" || event.Zone != "" || event.DeviceType != TemplatesDeviceType || event.TagData.TemplateName != "" {
		t.Fatalf("template routing: %s %+v", conn.subject, event)
	}
	if err := p.PublishDeviceWithTemplate(ctx, "PUBLIC_BUS.BUSES", "bus1", "Templates.PublicBus", map[string]map[string]any{"meta": {"online": true}}); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		TagData map[string]any `json:"tag_data"`
	}
	if err := json.Unmarshal(conn.data, &raw); err != nil {
		t.Fatal(err)
	}
	if conn.subject != "xact.internal.ingest_request.default.zone.roseau.PUBLIC_BUS.BUSES.bus1" || raw.TagData["TemplateName"] != "Templates.PublicBus" {
		t.Fatalf("instance routing: %s %s", conn.subject, conn.data)
	}
	if err := p.PublishDeviceWithTemplate(ctx, "PUBLIC_BUS.BUSES", "bus1", "Templates.*", nil); err == nil {
		t.Fatal("accepted wildcard template name")
	}
	if err := p.PublishDevice(ctx, "PUBLIC_BUS.BUSES", "bus1", nil); err != nil || strings.Contains(string(conn.data), "TemplateName") {
		t.Fatalf("plain device carried a template: %v %s", err, conn.data)
	}
}
