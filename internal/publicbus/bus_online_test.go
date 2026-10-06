package publicbus

import (
	"context"
	"testing"
	"time"
)

type busHeartbeatPublisher struct {
	groups []map[string]map[string]any
	online bool
}

func (p *busHeartbeatPublisher) PublishDevice(_ context.Context, typ, _ string, groups map[string]map[string]any) error {
	if typ == busDeviceType {
		p.groups = append(p.groups, groups)
		if online, ok := groups["meta"]["online"].(bool); ok {
			p.online = online
		}
	}
	return nil
}
func (p *busHeartbeatPublisher) DeleteDevice(context.Context, string, string) error { return nil }

func TestBusPositionDeltaRepairsRestoredOnlineState(t *testing.T) {
	app, now := lifecycleApp(t)
	ctx := context.Background()
	publisher := &busHeartbeatPublisher{}
	app.Publisher = publisher
	if reply := app.Accept(ctx, "phone", phoneBatch(now, .2, "online-first"), now); !reply.OK {
		t.Fatal(reply.Error)
	}
	if err := app.publishLiveBuses(ctx, now); err != nil {
		t.Fatal(err)
	}
	if !publisher.online {
		t.Fatal("fresh position did not set online")
	}
	// Simulate a server restore to false while the application ACK cache stays true.
	publisher.online = false
	at := now.Add(time.Second)
	if reply := app.Accept(ctx, "phone", phoneBatch(at, .4, "online-next"), at); !reply.OK {
		t.Fatal(reply.Error)
	}
	if err := app.publishLiveBuses(ctx, at); err != nil {
		t.Fatal(err)
	}
	if !publisher.online || publisher.groups[len(publisher.groups)-1]["meta"]["online"] != true {
		t.Fatal("position delta failed to repair online heartbeat")
	}
	// Losing position freshness must still mark the existing bus offline.
	staleAt := at.Add(91 * time.Second)
	if err := app.publishLiveBuses(ctx, staleAt); err != nil {
		t.Fatal(err)
	}
	if publisher.online {
		t.Fatal("stale position stayed online")
	}
	if reply := app.Accept(ctx, "phone", phoneBatch(staleAt, .5, "online-recovered"), staleAt); !reply.OK {
		t.Fatal(reply.Error)
	}
	if err := app.publishLiveBuses(ctx, staleAt); err != nil {
		t.Fatal(err)
	}
	if !publisher.online {
		t.Fatal("new position failed to recover online")
	}
}
