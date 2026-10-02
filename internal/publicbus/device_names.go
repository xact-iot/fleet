package publicbus

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"fleet-tracking/internal/gtfs"
)

// Keep a readable prefix and a stable identity suffix so shared names and
// names that sanitize or truncate identically remain separate devices.
func namedDeviceID(kind, external, name string) string {
	var slug strings.Builder
	for _, r := range name {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			slug.WriteRune(r)
		} else if slug.Len() > 0 && !strings.HasSuffix(slug.String(), "_") {
			slug.WriteByte('_')
		}
		if slug.Len() >= 51 {
			break
		}
	}
	prefix := strings.Trim(slug.String(), "_")
	if prefix == "" {
		prefix = kind
	}
	digest := sha256.Sum256([]byte(kind + "/" + external))
	return prefix + "_" + hex.EncodeToString(digest[:6])
}

func stopDeviceID(stop gtfs.Stop) string {
	name := strings.TrimSpace(stop.Name)
	if name == "" {
		name = stop.Code
	}
	return namedDeviceID("stop", stop.ID, name)
}

func routeDeviceID(d *gtfs.Dataset, route gtfs.Route) string {
	name := route.Name()
	if strings.TrimSpace(route.LongName) == "" {
		// Feeds with only a route number can supply a source and destination
		// from their most common trip endpoints. Break ties deterministically.
		counts := map[string]int{}
		for _, trip := range d.Trips {
			if trip.RouteID != route.ID || len(trip.Stops) < 2 {
				continue
			}
			from := d.Stops[trip.Stops[0].StopID].Name
			to := d.Stops[trip.Stops[len(trip.Stops)-1].StopID].Name
			if strings.TrimSpace(from) != "" && strings.TrimSpace(to) != "" {
				counts[from+" to "+to]++
			}
		}
		best := ""
		for _, candidate := range gtfs.SortedKeys(counts) {
			if counts[candidate] > counts[best] {
				best = candidate
			}
		}
		name = strings.TrimSpace(name + " " + best)
	}
	return namedDeviceID("route", route.ID, name)
}
