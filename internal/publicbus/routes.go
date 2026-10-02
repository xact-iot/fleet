package publicbus

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"fleet-tracking/internal/gtfs"
)

const (
	routeAppearanceZoom = 10
	routeBaseWidth      = 4
)

var gtfsRouteColor = regexp.MustCompile(`^[0-9A-Fa-f]{6}$`)

// routeGeometry selects the shape used by the most trips on a route. When a
// feed has no shapes, the most common stop sequence supplies the map path.
func routeGeometry(d *gtfs.Dataset, routeID string) []float64 {
	counts := map[string]int{}
	fallback := map[string]*gtfs.Trip{}
	for _, trip := range d.Trips {
		if trip.RouteID != routeID {
			continue
		}
		if len(d.Shapes[trip.ShapeID]) >= 2 {
			counts["shape:"+trip.ShapeID]++
		} else {
			var key strings.Builder
			for _, stop := range trip.Stops {
				key.WriteString(stop.StopID)
				key.WriteByte(0)
			}
			k := key.String()
			counts["stop:"+k]++
			fallback[k] = trip
		}
	}
	best := ""
	for key, count := range counts {
		if count > counts[best] || count == counts[best] && (best == "" || key < best) {
			best = key
		}
	}
	points := []float64{}
	if strings.HasPrefix(best, "stop:") {
		for _, stop := range fallback[strings.TrimPrefix(best, "stop:")].Stops {
			s, ok := d.Stops[stop.StopID]
			if ok {
				points = append(points, s.Lat, s.Lon)
			}
		}
	} else {
		for _, p := range d.Shapes[strings.TrimPrefix(best, "shape:")] {
			points = append(points, p.Lat, p.Lon)
		}
	}
	return points
}

func routeSnapshots(d *gtfs.Dataset, overrides map[string]Override, manual map[string]ManualRoute) []snapshot {
	out := make([]snapshot, 0, len(d.Routes))
	for _, id := range gtfs.SortedKeys(d.Routes) {
		route := d.Routes[id]
		if record, ok := manual[id]; ok && (record.Deleted || !record.Enabled) {
			continue
		}
		if override, ok := overrides[id]; ok && !override.Enabled {
			continue
		}
		coordinates := routeGeometry(d, id)
		if record, ok := manual[id]; ok && len(record.Path) >= 2 {
			coordinates = manualPath(record)
		}
		if len(coordinates) < 4 {
			continue
		}
		agency := d.Agencies[route.AgencyID].Name
		name := route.Name()
		if override := overrides[id]; override.Name != "" {
			name = override.Name
		}
		if agency != "" {
			name = agency + " · " + name
		}
		color := "#2563eb"
		if gtfsRouteColor.MatchString(route.Color) {
			color = "#" + route.Color
		}
		out = append(out, snapshot{Type: routeDeviceType, ID: routeDeviceID(d, route), Groups: map[string]map[string]any{
			"route": {"coordinates": coordinates, "name": name, "color": color, "width": routeBaseWidth, "zoom": routeAppearanceZoom,
				"route_id": id, "agency_id": route.AgencyID, "agency_name": agency},
			"meta": {"name": name, "agency_name": agency, "online": true},
		}})
	}
	return out
}

func stopAgencyNames(d *gtfs.Dataset) map[string]string {
	membership := map[string]map[string]bool{}
	for _, trip := range d.Trips {
		agency := d.Agencies[d.Routes[trip.RouteID].AgencyID].Name
		if agency == "" {
			continue
		}
		for _, stop := range trip.Stops {
			if membership[stop.StopID] == nil {
				membership[stop.StopID] = map[string]bool{}
			}
			membership[stop.StopID][agency] = true
		}
	}
	out := make(map[string]string, len(membership))
	for id, names := range membership {
		list := make([]string, 0, len(names))
		for name := range names {
			list = append(list, name)
		}
		sort.Strings(list)
		out[id] = strings.Join(list, ", ")
	}
	return out
}

// XACT ingest keeps old numbered array children when a shorter array arrives.
// Repeating the final coordinate preserves the new line while overwriting every
// previously published child tag. Retired routes keep their geometry and use
// width zero, so a later activation can still determine that previous length.
func (a *App) padRouteCoordinates(ctx context.Context, routes []snapshot) error {
	lengths := map[string]int{}
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT device_id,desired_json FROM device_sync_state WHERE device_type='PUBLIC_BUS.PUBLIC_BUS_ROUTE'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var previous snapshot
		if json.Unmarshal([]byte(raw), &previous) == nil {
			if coordinates, ok := previous.Groups["route"]["coordinates"].([]any); ok {
				lengths[id] = len(coordinates)
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, route := range routes {
		coordinates := route.Groups["route"]["coordinates"].([]float64)
		for len(coordinates) < lengths[route.ID] {
			coordinates = append(coordinates, coordinates[len(coordinates)-2], coordinates[len(coordinates)-1])
		}
		route.Groups["route"]["coordinates"] = coordinates
	}
	return nil
}
