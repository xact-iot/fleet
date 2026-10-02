package publicbus

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

type ManualStop struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Code    string  `json:"code"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	Enabled bool    `json:"enabled"`
	Deleted bool    `json:"deleted,omitempty"`
}
type ManualRoute struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	ShortName string       `json:"short_name"`
	Type      string       `json:"type"`
	Path      [][2]float64 `json:"path"`
	Enabled   bool         `json:"enabled"`
	Deleted   bool         `json:"deleted,omitempty"`
}
type ManualSchedule struct {
	ID          string `json:"id"`
	RouteID     string `json:"route_id"`
	TripID      string `json:"trip_id"`
	Headsign    string `json:"headsign"`
	StopID      string `json:"stop_id"`
	ServiceDate string `json:"service_date"`
	ServiceID   string `json:"service_id"`
	Arrival     string `json:"arrival"`
	Departure   string `json:"departure"`
	Sequence    int    `json:"sequence"`
	Pickup      bool   `json:"pickup"`
	Deleted     bool   `json:"deleted,omitempty"`
}

func validManualStop(v ManualStop) error {
	if !businput.Token.MatchString(v.ID) || strings.TrimSpace(v.Name) == "" || len(v.Name) > 256 || math.IsNaN(v.Lat) || math.IsNaN(v.Lon) || math.IsInf(v.Lat, 0) || math.IsInf(v.Lon, 0) || math.Abs(v.Lat) > 90 || math.Abs(v.Lon) > 180 {
		return errors.New("stop needs a valid ID, name and coordinates")
	}
	return nil
}
func validManualRoute(v ManualRoute) error {
	if !businput.Token.MatchString(v.ID) || strings.TrimSpace(v.Name) == "" || len(v.Name) > 256 || len(v.Path) < 2 || len(v.Path) > 4000 {
		return errors.New("route needs a valid ID, name and at least two path points")
	}
	for _, point := range v.Path {
		if math.IsNaN(point[0]) || math.IsNaN(point[1]) || math.IsInf(point[0], 0) || math.IsInf(point[1], 0) || math.Abs(point[0]) > 90 || math.Abs(point[1]) > 180 {
			return errors.New("invalid route path coordinate")
		}
	}
	return nil
}
func validManualSchedule(v ManualSchedule, d *gtfs.Dataset) error {
	if d == nil || v.TripID == "" || v.ServiceID == "" || v.Sequence < 1 || v.Sequence > 10000 || d.Routes[v.RouteID].ID == "" || d.Stops[v.StopID].ID == "" {
		return errors.New("schedule needs a route, trip, service and stop")
	}
	if _, e := time.Parse("2006-01-02", v.ServiceDate); e != nil {
		return errors.New("invalid service date")
	}
	a, e1 := gtfs.ParseTime(v.Arrival)
	b, e2 := gtfs.ParseTime(v.Departure)
	if e1 != nil || e2 != nil || a == nil || b == nil || *b < *a {
		return errors.New("invalid arrival or departure time")
	}
	return nil
}

func loadManualRecords(ctx context.Context, store *busconfig.Store) (map[string]ManualStop, map[string]ManualRoute, map[string]ManualSchedule, error) {
	stops, e := decodeValues[ManualStop](ctx, store, "manual_stop")
	if e != nil {
		return nil, nil, nil, e
	}
	routes, e := decodeValues[ManualRoute](ctx, store, "manual_route")
	if e != nil {
		return nil, nil, nil, e
	}
	schedule, e := decodeValues[ManualSchedule](ctx, store, "manual_schedule")
	if e != nil {
		return nil, nil, nil, e
	}
	return stops, routes, schedule, nil
}

func applyManualDataset(base *gtfs.Dataset, stops map[string]ManualStop, routes map[string]ManualRoute, schedules map[string]ManualSchedule) *gtfs.Dataset {
	if base == nil && len(stops) == 0 && len(routes) == 0 && len(schedules) == 0 {
		return nil
	}
	var d gtfs.Dataset
	if base != nil {
		d = *base
	} else {
		d.ID = "manual"
	}
	d.Stops = make(map[string]gtfs.Stop, len(d.Stops)+len(stops))
	if base != nil {
		for k, v := range base.Stops {
			d.Stops[k] = v
		}
	}
	d.Routes = make(map[string]gtfs.Route, len(d.Routes)+len(routes))
	if base != nil {
		for k, v := range base.Routes {
			d.Routes[k] = v
		}
	}
	d.Trips = make(map[string]*gtfs.Trip, len(d.Trips)+len(schedules))
	if base != nil {
		for k, v := range base.Trips {
			d.Trips[k] = v
		}
	}
	d.Agencies = make(map[string]gtfs.Agency, len(d.Agencies)+1)
	if base != nil {
		for k, v := range base.Agencies {
			d.Agencies[k] = v
		}
	}
	d.Calendars = make(map[string]gtfs.Calendar, len(d.Calendars)+len(schedules))
	if base != nil {
		for k, v := range base.Calendars {
			d.Calendars[k] = v
		}
	}
	zone := "UTC"
	for _, a := range d.Agencies {
		zone = a.Timezone
		break
	}
	d.Agencies["_manual"] = gtfs.Agency{ID: "_manual", Name: "Manual", Timezone: zone}
	for id, v := range stops {
		if v.Deleted {
			continue
		}
		s := d.Stops[id]
		s.ID = id
		s.Name = v.Name
		s.Code = v.Code
		s.Lat = v.Lat
		s.Lon = v.Lon
		s.LocationType = 0
		d.Stops[id] = s
	}
	for id, v := range routes {
		if v.Deleted {
			continue
		}
		r := d.Routes[id]
		r.ID = id
		r.ShortName = ""
		r.LongName = v.Name
		if r.AgencyID == "" {
			r.AgencyID = "_manual"
		}
		if r.Type == 0 {
			r.Type = 3
		}
		d.Routes[id] = r
	}
	type group struct {
		route, service, date, headsign string
		stops                          []gtfs.StopTime
	}
	groups := map[string]*group{}
	for _, v := range schedules {
		if v.Deleted {
			continue
		}
		if _, ok := d.Routes[v.RouteID]; !ok {
			continue
		}
		if _, ok := d.Stops[v.StopID]; !ok {
			continue
		}
		a, _ := gtfs.ParseTime(v.Arrival)
		b, _ := gtfs.ParseTime(v.Departure)
		if a == nil || b == nil {
			continue
		}
		key := v.TripID + "\x00" + v.ServiceDate
		g := groups[key]
		if g == nil {
			g = &group{route: v.RouteID, service: v.ServiceID, date: v.ServiceDate, headsign: v.Headsign}
			groups[key] = g
		}
		if g.route != v.RouteID {
			continue
		}
		pickup := 0
		if v.Pickup {
			pickup = 1
		}
		g.stops = append(g.stops, gtfs.StopTime{StopID: v.StopID, Sequence: v.Sequence, Arrival: a, Departure: b, Pickup: pickup})
	}
	for key, g := range groups {
		if len(g.stops) < 2 {
			continue
		}
		sort.Slice(g.stops, func(i, j int) bool { return g.stops[i].Sequence < g.stops[j].Sequence })
		valid := true
		for i := 1; i < len(g.stops); i++ {
			if g.stops[i].Sequence == g.stops[i-1].Sequence || *g.stops[i].Arrival < *g.stops[i-1].Departure {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		digest := sha256.Sum256([]byte(key))
		id := fmt.Sprintf("manual:%x", digest)
		service := fmt.Sprintf("manual_service:%x", digest)
		d.Trips[id] = &gtfs.Trip{ID: id, RouteID: g.route, ServiceID: service, Headsign: g.headsign, Stops: g.stops}
		d.Calendars[service] = gtfs.Calendar{ID: service, Start: g.date, End: g.date, Days: [7]bool{true, true, true, true, true, true, true}}
	}
	return &d
}
func manualPath(v ManualRoute) []float64 {
	out := make([]float64, 0, len(v.Path)*2)
	for _, p := range v.Path {
		out = append(out, p[0], p[1])
	}
	return out
}
func pathPairs(flat []float64) [][2]float64 {
	out := make([][2]float64, 0, len(flat)/2)
	for i := 0; i+1 < len(flat); i += 2 {
		out = append(out, [2]float64{flat[i], flat[i+1]})
	}
	return out
}
func manualEnabled(stops map[string]ManualStop, routes map[string]ManualRoute, stop, route string) bool {
	if v, ok := stops[stop]; ok && (v.Deleted || !v.Enabled) {
		return false
	}
	if v, ok := routes[route]; ok && (v.Deleted || !v.Enabled) {
		return false
	}
	return true
}
func manualName(v ManualRoute, r gtfs.Route) string {
	if v.Name != "" {
		return v.Name
	}
	return r.Name()
}
func manualScheduleMap(v ManualSchedule, stop gtfs.Stop) map[string]any {
	return map[string]any{"id": v.ID, "route_id": v.RouteID, "trip_id": v.TripID, "service_id": v.ServiceID, "service_date": v.ServiceDate, "headsign": v.Headsign, "stop_id": v.StopID, "stop_name": stop.Name, "sequence": v.Sequence, "arrival": v.Arrival, "departure": v.Departure, "pickup": v.Pickup, "origin": "manual"}
}
func manualKind(op string) string {
	if strings.HasSuffix(op, "_stop") {
		return "manual_stop"
	}
	if strings.HasSuffix(op, "_route") {
		return "manual_route"
	}
	return "manual_schedule"
}
func manualError(op string, id string) error {
	return fmt.Errorf("%s %s not found", strings.TrimPrefix(op, "update_"), id)
}

type manualWrite struct {
	kind, id string
	value    any
}

func (a *App) prepareManualWrite(op string, raw []byte) (manualWrite, error) {
	var req struct {
		ID     string          `json:"id"`
		Record json.RawMessage `json:"record"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return manualWrite{}, err
	}
	kind := manualKind(op)
	a.mu.Lock()
	d := a.engine.Dataset
	stops, routes, schedules := a.manualStops, a.manualRoutes, a.manualSchedules
	a.mu.Unlock()
	mode := strings.SplitN(op, "_", 2)[0]
	if mode != "create" && mode != "update" && mode != "delete" {
		return manualWrite{}, errors.New("invalid manual operation")
	}
	switch kind {
	case "manual_stop":
		var v ManualStop
		if mode == "delete" {
			v = stops[req.ID]
			v.ID = req.ID
			v.Deleted = true
			v.Enabled = false
		} else if err := json.Unmarshal(req.Record, &v); err != nil {
			return manualWrite{}, err
		}
		if mode != "delete" {
			if err := validManualStop(v); err != nil {
				return manualWrite{}, err
			}
		}
		if mode == "delete" && !businput.Token.MatchString(v.ID) {
			return manualWrite{}, errors.New("invalid stop ID")
		}
		exists := d != nil && d.Stops[v.ID].ID != ""
		if current, ok := stops[v.ID]; ok && current.Deleted {
			exists = false
		}
		if mode == "create" && exists {
			return manualWrite{}, errors.New("stop ID already exists")
		}
		if mode != "create" && !exists {
			return manualWrite{}, manualError(op, v.ID)
		}
		if req.ID != "" && req.ID != v.ID {
			return manualWrite{}, errors.New("stop ID cannot change")
		}
		return manualWrite{kind, v.ID, v}, nil
	case "manual_route":
		var v ManualRoute
		if mode == "delete" {
			v = routes[req.ID]
			v.ID = req.ID
			v.Deleted = true
			v.Enabled = false
		} else if err := json.Unmarshal(req.Record, &v); err != nil {
			return manualWrite{}, err
		}
		if mode != "delete" {
			if err := validManualRoute(v); err != nil {
				return manualWrite{}, err
			}
		}
		if mode == "delete" && !businput.Token.MatchString(v.ID) {
			return manualWrite{}, errors.New("invalid route ID")
		}
		exists := d != nil && d.Routes[v.ID].ID != ""
		if current, ok := routes[v.ID]; ok && current.Deleted {
			exists = false
		}
		if mode == "create" && exists {
			return manualWrite{}, errors.New("route ID already exists")
		}
		if mode != "create" && !exists {
			return manualWrite{}, manualError(op, v.ID)
		}
		if req.ID != "" && req.ID != v.ID {
			return manualWrite{}, errors.New("route ID cannot change")
		}
		return manualWrite{kind, v.ID, v}, nil
	case "manual_schedule":
		var v ManualSchedule
		if mode == "delete" {
			v = schedules[req.ID]
			v.ID = req.ID
			v.Deleted = true
		} else if err := json.Unmarshal(req.Record, &v); err != nil {
			return manualWrite{}, err
		}
		if mode == "create" {
			v.ID = busconfig.ID()
		}
		if mode == "update" && v.ID == "" {
			v.ID = req.ID
		}
		if mode != "delete" {
			if err := validManualSchedule(v, d); err != nil {
				return manualWrite{}, err
			}
		}
		if mode != "create" {
			if current, ok := schedules[v.ID]; !ok || current.Deleted {
				return manualWrite{}, errors.New("imported schedule entries are read-only; add a manual entry")
			}
		}
		if req.ID != "" && mode != "create" && req.ID != v.ID {
			return manualWrite{}, errors.New("schedule ID cannot change")
		}
		return manualWrite{kind, v.ID, v}, nil
	}
	return manualWrite{}, errors.New("invalid manual record")
}
