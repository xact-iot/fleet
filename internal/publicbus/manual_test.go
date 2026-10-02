package publicbus

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"fleet-tracking/internal/busconfig"
)

func TestManualRecordsPersistAcrossReload(t *testing.T) {
	app := testApp(t, "demo")
	ctx := context.Background()
	requestNumber := 0
	save := func(op, payload string) {
		requestNumber++
		t.Helper()
		state, err := app.Store.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = app.mutate(ctx, op, Request{ID: op + strconv.Itoa(requestNumber), Revision: &state.Revision, Payload: json.RawMessage(payload)}, "tester", state)
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
	save("create_stop", `{"record":{"id":"s1","name":"First","lat":49.2,"lon":-123.1,"enabled":true}}`)
	save("create_stop", `{"record":{"id":"s2","name":"Second","lat":49.3,"lon":-123.2,"enabled":true}}`)
	save("create_route", `{"record":{"id":"r1","name":"Line One","short_name":"1","type":"bus","path":[[49.2,-123.1],[49.3,-123.2]],"enabled":true}}`)
	if err := app.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	routes, err := app.read(ctx, "list_routes", json.RawMessage(`{"limit":10}`), busconfig.State{})
	if err != nil {
		t.Fatal(err)
	}
	rows := routes.(map[string]any)["rows"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["name"] != "Line One" {
		t.Fatalf("manual route missing: %#v", rows)
	}
	if len(app.routesForMap) != 1 {
		t.Fatalf("route not published: %#v", app.routesForMap)
	}
	save("delete_route", `{"id":"r1"}`)
	routes, err = app.read(ctx, "list_routes", json.RawMessage(`{"limit":10}`), busconfig.State{})
	if err != nil {
		t.Fatal(err)
	}
	if len(routes.(map[string]any)["rows"].([]any)) != 0 {
		t.Fatal("deleted route still listed")
	}
}
