package publicbus

import (
	"regexp"
	"strings"
	"testing"

	"fleet-tracking/internal/gtfs"
)

func TestFriendlyDeviceNamesRespectIdentityRules(t *testing.T) {
	stop := gtfs.Stop{ID: "1", Code: "50001", Name: "Westbound Davie St @ Bidwell St"}
	if id := stopDeviceID(stop); !strings.HasPrefix(id, "Westbound_Davie_St_Bidwell_St_") {
		t.Fatalf("stop address missing: %s", id)
	}
	other := stop
	other.ID = "2"
	if stopDeviceID(other) == stopDeviceID(stop) {
		t.Fatal("duplicate stop names merged")
	}
	valid := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	for _, name := range []string{"", "...*>/", "街道", strings.Repeat("Very Long Street ", 20), "Main.St / 1st Ave"} {
		id := namedDeviceID("stop", "external", name)
		if len(id) > 64 || !valid.MatchString(id) || id != namedDeviceID("stop", "external", name) {
			t.Fatalf("invalid or unstable name: %s", id)
		}
	}
	if id := stopDeviceID(gtfs.Stop{ID: "1", Code: "50001"}); !strings.HasPrefix(id, "50001_") {
		t.Fatalf("missing stop code fallback: %s", id)
	}
}

func TestRouteDeviceNamesUseDestinationOrTripEndpoints(t *testing.T) {
	route := gtfs.Route{ID: "r", ShortName: "256", LongName: "Whitby Estate/Park Royal/Spuraway"}
	d := &gtfs.Dataset{Stops: map[string]gtfs.Stop{"a": {Name: "Central"}, "b": {Name: "Harbour"}}, Trips: map[string]*gtfs.Trip{
		"t": {RouteID: "r", Stops: []gtfs.StopTime{{StopID: "a"}, {StopID: "b"}}},
	}}
	if id := routeDeviceID(d, route); !strings.HasPrefix(id, "256_Whitby_Estate_Park_Royal_Spuraway_") {
		t.Fatalf("missing route destinations: %s", id)
	}
	route.LongName = ""
	if id := routeDeviceID(d, route); !strings.HasPrefix(id, "256_Central_to_Harbour_") {
		t.Fatalf("missing endpoint fallback: %s", id)
	}
}
