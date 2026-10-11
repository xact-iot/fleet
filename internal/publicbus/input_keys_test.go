package publicbus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fleet-tracking/internal/businput"
)

func TestDeploymentKeysAuthorizeDemoInputsAndRevokeOnRemoval(t *testing.T) {
	for _, env := range []string{"demo", "test"} {
		t.Run(env, func(t *testing.T) {
			app := testApp(t, env)
			ctx := context.Background()
			// Registration works after configuration has already been initialized.
			if err := app.Bootstrap(ctx, Bootstrap{Sources: []Source{{ID: "legacy", Purpose: env, Enabled: true, MaxAgeSeconds: 90}}}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PUBLIC_BUS_INPUT_KEYS", `{"feed":"feed-secret","simulation":"simulation-secret"}`)
			if err := app.ConfigureInputKeysFromEnv(ctx); err != nil {
				t.Fatal(err)
			}
			if len(app.sources) != 2 || app.sources["feed"].RequireAssignment {
				t.Fatal("keys did not replace legacy source registration")
			}
			now := time.Now().UTC()
			batch := businput.Batch{Version: 1, ID: "input", Events: []businput.Event{{Version: 1, ID: "position", Source: "feed", Epoch: "run", Type: "vehicle_observation", ObservedAt: now, Position: &businput.Position{VehicleID: "bus", Lat: 15.3, Lon: -61.4}}}}
			raw, _ := json.Marshal(batch)
			for _, key := range []string{"", "wrong", "simulation-secret"} {
				if reply := app.AcceptWithKey(ctx, "feed", raw, now, key); reply.OK || reply.Error != "invalid input key" {
					t.Fatalf("invalid key accepted: %#v", reply)
				}
			}
			if len(app.engine.Tracks) != 0 || len(app.inbox.entries) != 0 {
				t.Fatal("unauthenticated input changed live state")
			}
			if reply := app.AcceptWithKey(ctx, "feed", raw, now, "feed-secret"); !reply.OK {
				t.Fatal(reply.Error)
			}
			if app.engine.Tracks["feed/bus"] == nil {
				t.Fatal("authorized input did not reach common processing")
			}
			if reply := app.Accept(ctx, "feed", raw, now); reply.OK {
				t.Fatal("duplicate retry bypassed key validation")
			}
			if err := app.Reload(ctx); err != nil {
				t.Fatal(err)
			}
			if reply := app.AcceptWithKey(ctx, "feed", raw, now, "feed-secret"); !reply.OK {
				t.Fatal("widget reload lost deployment input keys")
			}
			t.Setenv("PUBLIC_BUS_INPUT_KEYS", `{"feed":"rotated-secret"}`)
			if err := app.ConfigureInputKeysFromEnv(ctx); err != nil {
				t.Fatal(err)
			}
			if reply := app.AcceptWithKey(ctx, "feed", raw, now, "feed-secret"); reply.OK {
				t.Fatal("rotated key remained valid")
			}
			if reply := app.AcceptWithKey(ctx, "feed", raw, now, "rotated-secret"); !reply.OK {
				t.Fatal(reply.Error)
			}
			t.Setenv("PUBLIC_BUS_INPUT_KEYS", "")
			if err := app.ConfigureInputKeysFromEnv(ctx); err != nil {
				t.Fatal(err)
			}
			if reply := app.AcceptWithKey(ctx, "feed", raw, now, "rotated-secret"); reply.OK {
				t.Fatal("removed key/source remained authorized")
			}
			values, err := app.Store.Values(ctx, "source")
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range values {
				if strings.Contains(string(value), "secret") {
					t.Fatal("input secret persisted")
				}
			}
		})
	}
}

func TestInputKeysRejectInvalidConfigurationAndProduction(t *testing.T) {
	ctx := context.Background()
	app := testApp(t, "demo")
	for _, raw := range []string{`not-json`, `[]`, `null`, `{"invalid.id":"key"}`, `{"feed":""}`, `{"feed":"\r\n"}`, `{"feed":12}`} {
		t.Setenv("PUBLIC_BUS_INPUT_KEYS", raw)
		if err := app.ConfigureInputKeysFromEnv(ctx); err == nil {
			t.Fatalf("invalid key configuration accepted: %s", raw)
		}
	}
	t.Setenv("PUBLIC_BUS_INPUT_KEYS", `{"feed":"secret"}`)
	production := testApp(t, "production")
	if err := production.ConfigureInputKeysFromEnv(ctx); err == nil {
		t.Fatal("production accepted demo input keys")
	}
	phone := testApp(t, "demo")
	if err := phone.Bootstrap(ctx, Bootstrap{Sources: []Source{{ID: "feed", Purpose: "demo", Enabled: true, MaxAgeSeconds: 90, RequireAssignment: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := phone.ConfigureInputKeysFromEnv(ctx); err == nil {
		t.Fatal("key overrode enrolled phone assignment policy")
	}
}

func TestWidgetCannotConfigureInputSourcesOrReadKeys(t *testing.T) {
	app := testApp(t, "demo")
	app.Authorizer = enrollmentAuth{manage: true}
	t.Setenv("PUBLIC_BUS_INPUT_KEYS", `{"feed":"private-input-secret"}`)
	if err := app.ConfigureInputKeysFromEnv(context.Background()); err != nil {
		t.Fatal(err)
	}
	req := Request{Version: 1, ID: "request", Session: "operator", Payload: json.RawMessage(`{"id":"feed","enabled":false}`)}
	if reply := app.Handle(context.Background(), "set_source", req, "_INBOX.operator.reply"); reply.OK || reply.Error.Code != "invalid" {
		t.Fatal("widget can configure sources")
	}
	reply := app.Handle(context.Background(), "get_status", req, "_INBOX.operator.reply")
	if !reply.OK {
		t.Fatal(reply.Error)
	}
	raw, _ := json.Marshal(reply)
	if strings.Contains(string(raw), "private-input-secret") || strings.Contains(string(raw), SecretHash("private-input-secret")) {
		t.Fatal("status exposed input credentials")
	}
}
