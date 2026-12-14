package publicbus

import (
	"context"
	"errors"
	"testing"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

type templateCall struct {
	typ, id, template string
	groups            map[string]map[string]any
}

type templateRecorder struct {
	templateErr error
	templates   []map[string]map[string]any
	devices     []templateCall
}

func (p *templateRecorder) PublishDevice(ctx context.Context, typ, id string, groups map[string]map[string]any) error {
	return p.PublishDeviceWithTemplate(ctx, typ, id, "", groups)
}
func (p *templateRecorder) PublishDeviceWithTemplate(_ context.Context, typ, id, template string, groups map[string]map[string]any) error {
	p.devices = append(p.devices, templateCall{typ, id, template, groups})
	return nil
}
func (p *templateRecorder) PublishTemplate(_ context.Context, name string, groups map[string]map[string]any) error {
	if p.templateErr != nil {
		return p.templateErr
	}
	if name != busTemplateDevice {
		return errors.New("unexpected template " + name)
	}
	p.templates = append(p.templates, groups)
	return nil
}
func (p *templateRecorder) DeleteDevice(context.Context, string, string) error { return nil }

func (p *templateRecorder) lastBus(t *testing.T) templateCall {
	t.Helper()
	for i := len(p.devices) - 1; i >= 0; i-- {
		if p.devices[i].typ == busDeviceType {
			return p.devices[i]
		}
	}
	t.Fatal("no bus published")
	return templateCall{}
}

func templateTestApp(t *testing.T, publisher Publisher) (*App, time.Time) {
	app := testApp(t, "demo")
	now := time.Now().UTC()
	app.engine = arrivals.New(&gtfs.Dataset{})
	app.sources["feed"] = Source{ID: "feed", Kind: "feed", Purpose: "demo", Enabled: true, MaxAgeSeconds: 90}
	app.engine.Apply(businput.Event{Source: "feed", Type: "vehicle_observation", ObservedAt: now, Position: &businput.Position{VehicleID: "bus1", Lat: 49.28, Lon: -123.12}})
	app.Publisher = publisher
	return app, now
}

func TestBusTemplateCoversEveryBusTag(t *testing.T) {
	app, now := templateTestApp(t, nil)
	template := busTemplateGroups(false)
	buses := app.Snapshots(now)
	if len(buses) != 1 {
		t.Fatalf("buses: %#v", buses)
	}
	for _, bus := range buses {
		for group, tags := range bus.Groups {
			for name := range tags {
				if _, ok := template[group][name]; !ok {
					t.Errorf("template is missing %s.%s; the bus tag would not share template actions", group, name)
				}
			}
		}
	}
}

func TestBusesLinkToTemplateAfterProvisioning(t *testing.T) {
	publisher := &templateRecorder{}
	app, now := templateTestApp(t, publisher)
	ctx := context.Background()
	if err := app.Publish(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(publisher.templates) != 1 || publisher.templates[0]["status"]["deviation"].(map[string]any)["limits"] == nil {
		t.Fatalf("first provisioning must include default actions: %#v", publisher.templates)
	}
	// Buses stay standalone until the queued template ingest has settled.
	if bus := publisher.lastBus(t); bus.template != "" {
		t.Fatalf("bus linked before template settled: %#v", bus)
	}

	app.busTemplate.readyAt = time.Now().Add(-time.Second)
	if err := app.Publish(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	bus := publisher.lastBus(t)
	if bus.template != busTemplateName || bus.groups["status"]["delay_seconds"] == nil || bus.groups["meta"]["lat"] == nil {
		t.Fatalf("relinked bus must carry the template and every tag: %#v", bus)
	}
	if len(publisher.templates) != 1 {
		t.Fatal("template provisioned more than once per process")
	}

	// A restart must not reset limits or notifications an operator edited.
	restarted := &App{Store: app.Store, Publisher: publisher}
	restarted.ensureBusTemplate(ctx, time.Now())
	if len(publisher.templates) != 2 {
		t.Fatal("restart did not resend template tags")
	}
	for group, tags := range publisher.templates[1] {
		for name, tag := range tags {
			if _, ok := tag.(map[string]any)["limits"]; ok {
				t.Fatalf("restart overwrote operator actions on %s.%s", group, name)
			}
		}
	}
}

func TestBusesStayStandaloneWhenTemplateIsRejected(t *testing.T) {
	publisher := &templateRecorder{templateErr: errors.New("permissions violation")}
	app, now := templateTestApp(t, publisher)
	if err := app.Publish(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if bus := publisher.lastBus(t); bus.template != "" {
		t.Fatalf("bus linked to an unprovisioned template: %#v", bus)
	}
	if app.busTemplate.nextAttempt.Before(time.Now().Add(busTemplateRetry - time.Minute)) {
		t.Fatal("rejected template provisioning must back off")
	}
}
