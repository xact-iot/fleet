package publicbus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
)

const (
	busDeviceType   = "PUBLIC_BUS.BUSES"
	stopDeviceType  = "PUBLIC_BUS.PUBLIC_BUS_STOP"
	routeDeviceType = "PUBLIC_BUS.PUBLIC_BUS_ROUTE"
)

func DeviceID(kind, external string) string {
	h := sha256.Sum256([]byte(kind + "/" + external))
	return kind + "_" + hex.EncodeToString(h[:20])
}

type snapshot struct {
	Type   string                    `json:"type"`
	ID     string                    `json:"id"`
	Groups map[string]map[string]any `json:"groups"`
}

func (a *App) Snapshots(now time.Time) []snapshot {
	a.mu.Lock()
	a.engine.Advance(now)
	input := &App{
		engine: a.engine.CloneState(), slots: slices.Clone(a.slots),
		routesForMap: slices.Clone(a.routesForMap), Feeds: slices.Clone(a.Feeds),
		routeOverrides: maps.Clone(a.routeOverrides), stopOverrides: maps.Clone(a.stopOverrides),
		manualStops: maps.Clone(a.manualStops), manualRoutes: maps.Clone(a.manualRoutes),
		stopAgencies: maps.Clone(a.stopAgencies), sources: maps.Clone(a.sources),
		assignments: maps.Clone(a.assignments), reporters: maps.Clone(a.reporters),
	}
	a.mu.Unlock()
	return input.buildSnapshots(now)
}

// Boards and HTML can be expensive for a full GTFS feed. Build from a stable
// state copy so NATS input can acquire the application lock while maps refresh.
func (a *App) buildSnapshots(now time.Time) []snapshot {
	e := a.engine
	if e.Dataset == nil {
		return nil
	}
	d := e.Dataset
	zone, zoneError := d.Timezone()
	if zoneError != nil {
		zone = time.UTC
	}
	boards := e.Boards(now, func(s, r string) bool {
		return enabled(a.routeOverrides, a.stopOverrides, s, r) && manualEnabled(a.manualStops, a.manualRoutes, s, r)
	})
	assignedBuses := map[string]string{}
	for _, assignment := range a.assignments {
		reporter, ok := a.reporters[assignment.ReporterID]
		if !ok || !reporter.Enabled || !a.sources[reporter.SourceID].Enabled || reporter.VehicleID != assignment.VehicleID || now.Before(assignment.ValidFrom) || !now.Before(assignment.ValidTo) {
			continue
		}
		ref, _, valid := arrivals.NormalizeTrip(d, assignment.Trip)
		if valid {
			// Omit ambiguous assignments rather than name the wrong bus.
			if prior, exists := assignedBuses[ref.Key()]; exists && prior != assignment.VehicleID {
				assignedBuses[ref.Key()] = ""
			} else if !exists {
				assignedBuses[ref.Key()] = assignment.VehicleID
			}
		}
	}
	byStop := map[string][]int{}
	for i, v := range a.slots {
		byStop[v.StopID] = append(byStop[v.StopID], i)
	}
	for id, record := range a.manualStops {
		if !record.Deleted && record.Enabled && byStop[id] == nil {
			byStop[id] = []int{}
		}
	}
	out := append([]snapshot{}, a.routesForMap...)
	for stop, indices := range byStop {
		if record, ok := a.manualStops[stop]; ok && record.Deleted {
			continue
		}
		st, exists := d.Stops[stop]
		if !exists {
			// Retire the old device below using its last known coordinates.
			continue
		}
		name := st.Name
		if o := a.stopOverrides[stop]; o.Name != "" {
			name = o.Name
		}
		agency := a.stopAgencies[stop]
		label := name
		if agency != "" {
			label = agency + " · " + name
		}
		groups := map[string]map[string]any{"meta": {"lat": st.Lat, "lon": st.Lon, "name": label, "agency_name": agency, "stop_id": stop, "stop_code": st.Code, "online": true}, "status": {"active": false, "message": "No arrivals in the next 2 hours"}}
		var fragment strings.Builder
		active := []int{}
		real := false
		sort.Slice(indices, func(i, j int) bool { return a.slots[indices[i]].Number < a.slots[indices[j]].Number })
		for _, i := range indices {
			slot := a.slots[i]
			route := d.Routes[slot.RouteID]
			routeName := route.Name()
			if o := a.routeOverrides[slot.RouteID]; o.Name != "" {
				routeName = o.Name
			}
			if agency := d.Agencies[route.AgencyID].Name; agency != "" {
				routeName = agency + " · " + routeName
			}
			g := map[string]any{"route_id": slot.RouteID, "name": routeName, "active": slot.Active}
			arr := boards[stop][slot.RouteID]
			if slot.Active {
				active = append(active, slot.Number)
			}
			for n := 1; n <= 3; n++ {
				prefix := fmt.Sprintf("arrival%d_", n)
				g[prefix+"minutes"] = -1
				g[prefix+"valid"] = false
				g[prefix+"at"] = int64(0)
				g[prefix+"source"] = ""
				g[prefix+"destination"] = ""
				g[prefix+"delay_seconds"] = 0
				g[prefix+"confidence"] = "scheduled"
				g[prefix+"observed_at"] = int64(0)
				if slot.Active && len(arr) >= n {
					v := arr[n-1]
					// The timestamp remains exact. The published countdown is a
					// five-minute approximation to avoid rewriting thousands of
					// stops every minute while maps are open.
					g[prefix+"minutes"] = v.Minutes
					g[prefix+"valid"] = true
					g[prefix+"at"] = v.At.UnixMilli()
					g[prefix+"source"] = v.Source
					g[prefix+"destination"] = v.Destination
					g[prefix+"delay_seconds"] = v.Delay
					g[prefix+"confidence"] = v.Confidence
					if !v.ObservedAt.IsZero() {
						g[prefix+"observed_at"] = v.ObservedAt.UnixMilli()
					}
					real = real || v.Source != "scheduled"
					when := v.At.In(zone).Format("15:04")
					busName := strings.TrimSpace(v.VehicleLabel)
					if busName == "" {
						busName = v.VehicleID
					}
					if busName == "" && v.Source == "scheduled" {
						busName = assignedBuses[v.TripID]
					}
					busText := ""
					if busName != "" {
						busText = " · " + html.EscapeString(busName)
					}
					fmt.Fprintf(&fragment, `<div>%s <small>%s · %s%s</small></div>`, when, html.EscapeString(v.Destination), html.EscapeString(v.Source), busText)
				}
			}
			groups[fmt.Sprintf("route%d", slot.Number)] = g
		}
		arrivalsHTML := ""
		if fragment.Len() > 0 {
			arrivalsHTML = `<section style="font:inherit;color:inherit;padding:8px">` + fragment.String() + "</section>"
		}
		groups["status"]["active"] = len(active) > 0
		groups["status"]["eta_precision_minutes"] = 5
		groups["status"]["active_route_slots"] = joinInts(active)
		groups["status"]["realtime_available"] = real
		groups["status"]["stale"] = !real
		groups["display"] = map[string]any{"arrivals_html": arrivalsHTML}
		out = append(out, snapshot{stopDeviceType, stopDeviceID(st), groups})
	}
	return append(out, a.busSnapshots(now)...)
}

func (a *App) busSnapshots(now time.Time) []snapshot {
	e := a.engine
	d := e.Dataset
	out := []snapshot{}
	if d == nil {
		return out
	}
	for key, v := range e.Vehicles {
		p := v.Position
		if p == nil {
			continue
		}
		src := a.sources[v.Source]
		stale := !src.Enabled || now.Sub(v.ObservedAt) > time.Duration(src.MaxAgeSeconds)*time.Second
		groups := map[string]map[string]any{"meta": {"lat": p.Lat, "lon": p.Lon, "online": !stale, "ts": v.ObservedAt.UnixMilli(), "estimated": false}, "status": {"stale": stale, "kind": "public_bus", "state": p.Status, "source": v.Source, "trip_id": p.Trip.TripID, "route_id": p.Trip.RouteID}}
		groups["meta"]["orientation"] = float64(0)
		if p.Bearing != nil {
			groups["meta"]["orientation"] = *p.Bearing
		}
		groups["meta"]["orientation_known"] = p.Bearing != nil
		if p.Speed != nil {
			groups["status"]["speed_kph"] = *p.Speed * 3.6
		}
		track := e.Tracks[key]
		if track == nil || !track.Active() {
			continue
		}
		groups["meta"]["vehicle_id"] = p.VehicleID
		groups["meta"]["vehicle_label"] = p.VehicleLabel
		groups["meta"]["session"] = track.Session
		status := groups["status"]
		status["active"] = true
		status["lifecycle"] = track.State
		status["reason"] = track.Reason
		status["service_date"] = p.Trip.ServiceDate
		status["start_time"] = p.Trip.StartTime
		status["next_stop_id"] = track.NextStop
		status["next_stop_sequence"] = track.NextSequence
		status["progress_m"] = track.Progress
		status["remaining_m"] = track.Remaining
		status["delay_seconds"] = track.Delay
		status["delay_valid"] = !stale && track.Confidence != "unavailable"
		status["confidence"] = track.Confidence
		status["observation_age_seconds"] = int(now.Sub(v.ObservedAt).Seconds())
		status["deviation"] = track.Deviation
		status["distance_from_route_m"] = track.Distance
		status["deviation_since"] = track.DeviationSince.UnixMilli()
		if trip := d.Trips[p.Trip.TripID]; trip != nil {
			status["destination"] = trip.Headsign
			if trip.Direction != nil {
				status["direction"] = *trip.Direction
			}
		}
		out = append(out, snapshot{busDeviceType, track.DeviceName, groups})
	}
	return out
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = fmt.Sprint(n)
	}
	return strings.Join(s, ",")
}

// changedSnapshotGroups sends only changed tags after a previously acknowledged
// snapshot. XACT ingest accepts partial groups and preserves the other tags.
func changedSnapshotGroups(previous snapshot, next snapshot) map[string]map[string]any {
	changed := map[string]map[string]any{}
	for group, tags := range next.Groups {
		for name, value := range tags {
			old, exists := previous.Groups[group][name]
			oldJSON, _ := json.Marshal(old)
			nextJSON, _ := json.Marshal(value)
			if exists && bytes.Equal(oldJSON, nextJSON) {
				continue
			}
			if changed[group] == nil {
				changed[group] = map[string]any{}
			}
			changed[group][name] = value
		}
	}
	return changed
}

// Stagger full reconciliation so a large GTFS feed cannot republish every
// device in the same cycle. Ordinary ETA changes use changed tags only.
func snapshotRefreshAfter(v snapshot) int64 {
	digest := sha256.Sum256([]byte(v.Type + "/" + v.ID))
	jitter := int64(binary.BigEndian.Uint16(digest[:2])) * int64(6*time.Hour/time.Millisecond) / 65536
	return int64((6*time.Hour)/time.Millisecond) + jitter
}

// Keep countdown values until this stop's five-minute refresh slot. Exact
// arrival timestamps, validity and realtime changes still publish immediately.
func holdStopCountdowns(previous snapshot, next *snapshot, now time.Time) {
	if next.Type != stopDeviceType || next.Groups["meta"]["online"] == false {
		return
	}
	digest := sha256.Sum256([]byte(next.ID))
	if now.Unix()/60%5 == int64(digest[0]%5) {
		return
	}
	for group, tags := range next.Groups {
		if !strings.HasPrefix(group, "route") {
			continue
		}
		old := previous.Groups[group]
		for n := 1; n <= 3; n++ {
			prefix := fmt.Sprintf("arrival%d_", n)
			minutes := prefix + "minutes"
			priorMinutes, exists := old[minutes]
			if !exists {
				continue
			}
			priorAt, _ := json.Marshal(old[prefix+"at"])
			nextAt, _ := json.Marshal(tags[prefix+"at"])
			if bytes.Equal(priorAt, nextAt) && old[prefix+"valid"] == tags[prefix+"valid"] {
				tags[minutes] = priorMinutes
			}
		}
	}
}

func (a *App) Publish(ctx context.Context, now time.Time) error {
	return a.publish(ctx, now, false)
}

func (a *App) publish(ctx context.Context, now time.Time, startup bool) (result error) {
	if a.Publisher == nil {
		return nil
	}
	a.publishMu.Lock()
	defer a.publishMu.Unlock()
	var progress *startupSyncLog
	if startup {
		progress = newStartupSyncLog()
	}
	defer func() { progress.finish(result) }()
	a.mu.Lock()
	err := a.advanceLocked(ctx, now)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	snapshots := a.Snapshots(now)
	present := map[string]bool{}
	for _, v := range snapshots {
		present[v.Type+"/"+v.ID] = true
	}
	var deletions []string
	// Cached absent bus records remain a deletion queue until XACT acknowledges.
	for key, record := range a.runtime.records() {
		typ, id, raw := key.typ, key.id, record.desired
		if typ == "PUBLIC_BUS" || typ == "PUBLIC_BUS_ROUTE" || typ == "PUBLIC_BUS_STOP" {
			continue
		}
		if !present[typ+"/"+id] {
			if typ == busDeviceType {
				deletions = append(deletions, id)
				continue
			}
			var v snapshot
			if json.Unmarshal([]byte(raw), &v) == nil {
				if v.Type == routeDeviceType {
					v.Groups["route"]["width"] = 0
					v.Groups["meta"]["online"] = false
					snapshots = append(snapshots, v)
					continue
				}
				v.Groups["meta"]["online"] = v.Type == stopDeviceType
				v.Groups["status"]["active"] = false
				v.Groups["status"]["stale"] = true
				v.Groups["display"] = map[string]any{"arrivals_html": ""}
				for name, g := range v.Groups {
					if strings.HasPrefix(name, "route") {
						g["active"] = false
						for n := 1; n <= 3; n++ {
							g[fmt.Sprintf("arrival%d_valid", n)] = false
							g[fmt.Sprintf("arrival%d_minutes", n)] = -1
						}
					}
				}
				snapshots = append(snapshots, v)
			}
		}
	}
	progress.count(snapshots)
	var first error
	for _, id := range deletions {
		if err := a.deleteBusDevice(ctx, id); err != nil {
			a.mu.Lock()
			a.engine.Counts["publish_failures"]++
			a.mu.Unlock()
			key := syncKey{busDeviceType, id}
			record, _ := a.runtime.get(key)
			record.lastError = err.Error()
			a.runtime.set(key, record)
			if first == nil {
				first = err
			}
			continue
		}
		a.runtime.remove(syncKey{busDeviceType, id})
	}
	// Bus positions are latency-sensitive; static map devices can take minutes.
	sort.SliceStable(snapshots, func(i, j int) bool { return snapshots[i].Type == busDeviceType && snapshots[j].Type != busDeviceType })
	lastBusSync := time.Now()
	for _, v := range snapshots {
		if v.Type != busDeviceType && time.Since(lastBusSync) >= 10*time.Second {
			if err := a.publishLiveBuses(ctx, time.Now()); err != nil && first == nil {
				first = err
			}
			lastBusSync = time.Now()
		}
		progress.begin(v.Type)
		unchanged, err := a.publishSnapshot(ctx, v, now, startup)
		if err != nil && first == nil {
			first = err
		}
		progress.record(v.Type, unchanged, err != nil)
	}

	return first
}

func (a *App) publishSnapshot(ctx context.Context, v snapshot, now time.Time, startup bool) (bool, error) {

	key := syncKey{v.Type, v.ID}
	record, exists := a.runtime.get(key)
	ack, previousHash, previousJSON, last := record.ack, record.hash, record.desired, record.at
	var previous snapshot
	previousOK := exists && json.Unmarshal([]byte(previousJSON), &previous) == nil
	if previousOK && ack == previousHash {
		holdStopCountdowns(previous, &v, now)
	}
	raw, _ := json.Marshal(v)
	hash := businput.Hash(v)
	refresh := !exists || now.UnixMilli()-last >= snapshotRefreshAfter(v)
	if exists && ack == hash && !refresh && !(startup && v.Type == stopDeviceType) {
		return true, nil
	}
	groups := v.Groups
	newSession := v.Type == busDeviceType && previousOK && previous.Groups["meta"]["session"] != v.Groups["meta"]["session"]
	if !refresh && ack == previousHash && previousOK && !newSession {
		groups = changedSnapshotGroups(previous, v)
	}
	if v.Type == busDeviceType {
		if groups["meta"] == nil {
			groups["meta"] = map[string]any{}
		}
		groups["meta"]["session"] = v.Groups["meta"]["session"]
		// Restore this heartbeat even when a restarted RTDB lost the value
		// but the application ACK cache still considers it unchanged.
		groups["meta"]["online"] = v.Groups["meta"]["online"]
	}
	if v.Type == stopDeviceType {
		// Online means the app has updated the stop, regardless of arrivals.
		// Include the heartbeat even when other unchanged metadata is omitted.
		if groups["meta"] == nil {
			groups["meta"] = map[string]any{}
		}
		groups["meta"]["online"] = true
	}
	record.desired, record.hash = string(raw), hash
	if v.Type == busDeviceType && (!previousOK || newSession) {
		if err := a.registerBus(ctx, key, record); err != nil {
			return false, err
		}
	} else {
		a.runtime.set(key, record)
	}
	err := a.Publisher.PublishDevice(ctx, v.Type, v.ID, groups)
	if err != nil {
		a.mu.Lock()
		a.engine.Counts["publish_failures"]++
		a.mu.Unlock()
		record.lastError = err.Error()
	} else {
		record.ack = hash
		record.at = now.UnixMilli()
		record.lastError = ""
	}
	a.runtime.set(key, record)
	return false, err
}

// Called by the same serialized publisher between static submissions. It uses
// current input state, not the older board snapshot, and persists lifecycle
// decisions before removing bus devices.
func (a *App) publishLiveBuses(ctx context.Context, now time.Time) error {
	a.mu.Lock()
	if err := a.advanceLocked(ctx, now); err != nil {
		a.mu.Unlock()
		return err
	}
	input := &App{engine: a.engine.CloneState(), sources: maps.Clone(a.sources)}
	a.mu.Unlock()
	snapshots := input.busSnapshots(now)
	present := make(map[string]bool, len(snapshots))
	for _, v := range snapshots {
		present[v.ID] = true
	}
	var retired []string
	for key := range a.runtime.records() {
		if key.typ == busDeviceType && !present[key.id] {
			retired = append(retired, key.id)
		}
	}
	for _, id := range retired {
		if err := a.deleteBusDevice(ctx, id); err != nil {
			return err
		}
		a.runtime.remove(syncKey{busDeviceType, id})
	}
	for _, v := range snapshots {
		if _, err := a.publishSnapshot(ctx, v, now, false); err != nil {
			return err
		}
	}
	return nil
}

// Read the session from the cached sync record, not the current engine track:
// a retry may concern an older session or a pre-migration device name.
func (a *App) deleteBusDevice(ctx context.Context, id string) error {
	if publisher, ok := a.Publisher.(interface {
		DeleteDeviceSession(context.Context, string, string, string) error
	}); ok {
		record, ok := a.runtime.get(syncKey{busDeviceType, id})
		if !ok {
			return fmt.Errorf("missing bus synchronization state: %s", id)
		}
		raw := record.desired
		var previous snapshot
		if err := json.Unmarshal([]byte(raw), &previous); err != nil {
			return err
		}
		session, _ := previous.Groups["meta"]["session"].(string)
		return publisher.DeleteDeviceSession(ctx, busDeviceType, id, session)
	}
	return a.Publisher.DeleteDevice(ctx, busDeviceType, id)
}
