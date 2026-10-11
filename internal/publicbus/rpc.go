package publicbus

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
	nats "github.com/nats-io/nats.go"
)

type Request struct {
	Version  int             `json:"version"`
	ID       string          `json:"request_id"`
	Session  string          `json:"session"`
	Revision *int64          `json:"revision"`
	Payload  json.RawMessage `json:"payload"`
}
type Response struct {
	OK       bool      `json:"ok"`
	ID       string    `json:"request_id"`
	Revision int64     `json:"revision"`
	Data     any       `json:"data,omitempty"`
	Error    *RPCError `json:"error,omitempty"`
}
type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (a *App) configMessage(m *nats.Msg) {
	var req Request
	if len(m.Data) > 64<<10 || json.Unmarshal(m.Data, &req) != nil {
		return
	}
	op := m.Subject[strings.LastIndexByte(m.Subject, '.')+1:]
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	defer cancel()
	res := a.Handle(ctx, op, req, m.Reply)
	raw, _ := json.Marshal(res)
	m.Respond(raw)
}
func (a *App) Handle(ctx context.Context, op string, req Request, replySubject string) Response {
	res := Response{ID: req.ID}
	fail := func(code string, e error) Response { res.Error = &RPCError{code, e.Error()}; return res }
	if req.Version != 1 || req.ID == "" || len(req.ID) > 128 {
		return fail("invalid", errors.New("invalid request envelope"))
	}
	if a.Authorizer == nil {
		return fail("unavailable", errors.New("authorization unavailable"))
	}
	session, e := a.Authorizer.Session(ctx, req.Session)
	if e != nil {
		return fail("unauthorized", e)
	}
	if session.ApplicationID != "public_bus" || session.Resource != "public-bus-config" || session.Tenant != a.Tenant || session.UserID == "" || !session.ExpiresAt.After(time.Now()) || session.InboxPrefix == "" || !strings.HasPrefix(replySubject, session.InboxPrefix+".") {
		return fail("forbidden", errors.New("session, scope or reply inbox mismatch"))
	}
	write := false
	switch op {
	case "get_status", "list_stops", "list_routes", "list_schedule", "list_archives", "list_trip_instances":
	case "import_start", "activate", "rollback", "set_override", "enroll_reporter", "set_assignment", "end_assignment", "create_stop", "update_stop", "delete_stop", "create_route", "update_route", "delete_route", "create_schedule", "update_schedule", "delete_schedule":
		write = true
	default:
		return fail("invalid", errors.New("unknown operation"))
	}
	action := "read"
	if write {
		action = "manage"
	}
	if !session.Permissions[action] {
		return fail("forbidden", errors.New("permission required: "+action))
	}
	a.configMu.Lock()
	defer a.configMu.Unlock()
	state, e := a.Store.State(ctx)
	if e != nil {
		return fail("unavailable", e)
	}
	res.Revision = state.Revision
	if !write {
		data, e := a.read(ctx, op, req.Payload, state)
		if e != nil {
			return fail(configError(e), e)
		}
		res.OK = true
		res.Data = data
		return res
	}
	if req.Revision == nil {
		return fail("invalid", errors.New("expected revision required"))
	}
	data, e := a.mutate(ctx, op, req, session.UserID, state)
	if e != nil {
		return fail(configError(e), e)
	}
	var stored struct {
		Revision int64 `json:"revision"`
		Data     any   `json:"data"`
	}
	if e = json.Unmarshal(data, &stored); e != nil {
		return fail("unavailable", e)
	}
	res.OK = true
	res.Revision = stored.Revision
	res.Data = stored.Data
	return res
}

type Filter struct {
	DatasetID string `json:"dataset_id"`
	Query     string `json:"query"`
	RouteID   string `json:"route_id"`
	StopID    string `json:"stop_id"`
	Date      string `json:"date"`
	Offset    int    `json:"offset"`
	Limit     int    `json:"limit"`
}

func (a *App) read(ctx context.Context, op string, raw json.RawMessage, state busconfig.State) (any, error) {
	if op == "list_trip_instances" {
		return a.tripChoices(ctx, raw)
	}
	if op == "get_status" {
		datasets, e := a.Store.Datasets(ctx)
		if e != nil {
			return nil, e
		}
		jobs, e := a.Store.Jobs(ctx)
		if e != nil {
			return nil, e
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		reporters := sortedValues(a.reporters)
		for i := range reporters {
			reporters[i].TokenHash = ""
		}
		now := time.Now()
		if err := a.advanceLocked(ctx, now); err != nil {
			return nil, err
		}
		serviceDate := now.UTC().Format("2006-01-02")
		if a.engine.Dataset != nil {
			if zone, err := a.engine.Dataset.Timezone(); err == nil {
				serviceDate = now.In(zone).Format("2006-01-02")
			}
		}
		tracks := []arrivals.Track{}
		for _, track := range sortedValues(a.engine.Tracks) {
			tracks = append(tracks, *track)
		}
		runtime := a.runtime.stats()
		runtime["input_identities"] = len(a.inbox.entries)
		return map[string]any{"runtime": runtime, "lifecycle": tracks, "lifecycle_counts": maps.Clone(a.engine.Counts), "lifecycle_policy": a.engine.Policy, "service_date": serviceDate, "state": state, "datasets": datasets, "jobs": jobs, "sources": sortedValues(a.sources), "reporters": reporters, "assignments": sortedValues(a.assignments), "feeds": a.Feeds, "environment": a.Environment, "last_seen": maps.Clone(a.lastSeen), "active": a.engine.Dataset != nil}, nil
	}
	if op == "list_archives" {
		files, e := os.ReadDir(a.ImportDir)
		if e != nil && os.IsNotExist(e) {
			return []string{}, nil
		}
		if e != nil {
			return nil, e
		}
		out := []string{}
		for _, v := range files {
			if !v.IsDir() && strings.HasSuffix(strings.ToLower(v.Name()), ".zip") && v.Type()&os.ModeSymlink == 0 {
				out = append(out, v.Name())
			}
		}
		return out, nil
	}
	var f Filter
	if len(raw) > 0 {
		if e := json.Unmarshal(raw, &f); e != nil {
			return nil, e
		}
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	a.mu.Lock()
	d := a.engine.Dataset
	routeOverrides := a.routeOverrides
	stopOverrides := a.stopOverrides
	manualStops := a.manualStops
	manualRoutes := a.manualRoutes
	manualSchedules := a.manualSchedules
	a.mu.Unlock()
	if f.DatasetID != "" && (d == nil || d.ID != f.DatasetID) {
		var e error
		d, e = a.Store.Dataset(ctx, f.DatasetID)
		if e != nil {
			return nil, e
		}
		manualStops, manualRoutes, manualSchedules = nil, nil, nil
	}
	if d == nil {
		return map[string]any{"rows": []any{}, "total": 0}, nil
	}
	query := strings.ToLower(f.Query)
	matches := func(v string) bool { return strings.Contains(strings.ToLower(v), query) }
	rows := []any{}
	total := 0
	add := func(build func() any) {
		if total >= f.Offset && total < f.Offset+f.Limit {
			rows = append(rows, build())
		}
		total++
	}
	switch op {
	case "list_routes":
		for _, id := range gtfs.SortedKeys(d.Routes) {
			r := d.Routes[id]
			if manual, ok := manualRoutes[id]; ok && manual.Deleted {
				continue
			}
			if !matches(r.ID + " " + r.Name()) {
				continue
			}
			override, exists := routeOverrides[id]
			on := (!exists || override.Enabled) && manualEnabled(nil, manualRoutes, "", id)
			add(func() any {
				path := pathPairs(routeGeometry(d, id))
				origin := "gtfs"
				short := r.ShortName
				if manual, ok := manualRoutes[id]; ok {
					path = manual.Path
					origin = "manual"
					short = manual.ShortName
				}
				return map[string]any{"id": r.ID, "name": r.Name(), "agency_name": d.Agencies[r.AgencyID].Name, "short_name": short, "long_name": r.LongName, "device_id": routeDeviceID(d, r), "type": r.Type, "path": path, "origin": origin, "enabled": on, "display_name": override.Name}
			})
		}
	case "list_stops":
		agencies := stopAgencyNames(d)
		membership := map[string]map[string]bool{}
		for _, t := range d.Trips {
			for _, st := range t.Stops {
				if membership[st.StopID] == nil {
					membership[st.StopID] = map[string]bool{}
				}
				membership[st.StopID][t.RouteID] = true
			}
		}
		for _, id := range gtfs.SortedKeys(d.Stops) {
			s := d.Stops[id]
			if manual, ok := manualStops[id]; ok && manual.Deleted {
				continue
			}
			if !matches(s.ID+" "+s.Code+" "+s.Name) || s.LocationType != 0 {
				continue
			}
			if f.RouteID != "" && !membership[id][f.RouteID] {
				continue
			}
			o, exists := stopOverrides[id]
			add(func() any {
				origin := "gtfs"
				if _, ok := manualStops[id]; ok {
					origin = "manual"
				}
				return map[string]any{"id": s.ID, "code": s.Code, "name": s.Name, "agency_name": agencies[id], "lat": s.Lat, "lon": s.Lon, "routes": gtfs.SortedKeys(membership[id]), "enabled": (!exists || o.Enabled) && manualEnabled(manualStops, nil, id, ""), "display_name": o.Name, "device_id": stopDeviceID(s), "origin": origin}
			})
		}
	case "list_schedule":
		if f.Date != "" {
			if _, e := time.Parse("2006-01-02", f.Date); e != nil {
				return nil, errors.New("invalid service date")
			}
		}
		for _, id := range gtfs.SortedKeys(manualSchedules) {
			v := manualSchedules[id]
			if v.Deleted || f.RouteID != "" && v.RouteID != f.RouteID || f.StopID != "" && v.StopID != f.StopID || f.Date != "" && v.ServiceDate != f.Date || !matches(v.TripID+" "+v.Headsign+" "+v.StopID) {
				continue
			}
			add(func() any { return manualScheduleMap(v, d.Stops[v.StopID]) })
		}
		for _, id := range gtfs.SortedKeys(d.Trips) {
			if strings.HasPrefix(id, "manual:") {
				continue
			}
			t := d.Trips[id]
			if f.RouteID != "" && t.RouteID != f.RouteID {
				continue
			}
			if f.Date != "" && !d.ServiceActive(t.ServiceID, f.Date) {
				continue
			}
			if !matches(id + " " + t.Headsign) {
				continue
			}
			for _, st := range t.Stops {
				if f.StopID != "" && st.StopID != f.StopID {
					continue
				}
				add(func() any {
					return map[string]any{"id": fmt.Sprintf("gtfs:%s:%d:%s", id, st.Sequence, st.StopID), "origin": "gtfs", "trip_id": id, "route_id": t.RouteID, "service_id": t.ServiceID, "headsign": t.Headsign, "stop_id": st.StopID, "stop_name": d.Stops[st.StopID].Name, "sequence": st.Sequence, "arrival": gtfs.FormatTime(st.Arrival), "departure": gtfs.FormatTime(st.Departure), "pickup": st.Pickup}
				})
			}
		}
	}
	return map[string]any{"rows": rows, "total": total, "offset": f.Offset, "limit": f.Limit, "dataset_id": d.ID}, nil
}

type ImportRequest struct {
	SourceID string   `json:"source_id"`
	Archive  string   `json:"archive"`
	RouteIDs []string `json:"route_ids"`
	BusTypes []int    `json:"bus_types"`
}

func (a *App) mutate(ctx context.Context, op string, req Request, actor string, state busconfig.State) (json.RawMessage, error) {
	var v map[string]json.RawMessage
	if e := json.Unmarshal(req.Payload, &v); e != nil {
		return nil, e
	}
	var target string
	var jobID string
	var importReq ImportRequest
	var override struct {
		Kind    string `json:"kind"`
		ID      string `json:"id"`
		Enabled bool   `json:"enabled"`
		Name    string `json:"name"`
	}
	var reporter Reporter
	var enrollmentSource *Source
	var assignment Assignment
	var manual manualWrite
	if strings.HasPrefix(op, "create_") || strings.HasPrefix(op, "update_") || strings.HasPrefix(op, "delete_") {
		var e error
		manual, e = a.prepareManualWrite(op, req.Payload)
		if e != nil {
			return nil, e
		}
	}
	switch op {
	case "enroll_reporter":
		// The authenticated operator generates a random token and sends only its
		// SHA-256 digest. Raw credentials never enter RPC, audit or retry storage.
		if e := json.Unmarshal(req.Payload, &reporter); e != nil {
			return nil, e
		}
		digest, err := hex.DecodeString(reporter.TokenHash)
		if !businput.Token.MatchString(reporter.ID) || err != nil || len(digest) != 32 {
			return nil, errors.New("enrollment needs a device ID and SHA-256 token digest")
		}
		reporter.TokenHash = strings.ToLower(reporter.TokenHash)
		reporter.Enabled = true
		if reporter.SourceID == "" {
			reporter.SourceID = "mobile_" + a.Environment
		}
		a.mu.Lock()
		source, exists := a.sources[reporter.SourceID]
		a.mu.Unlock()
		if !exists && reporter.SourceID == "mobile_"+a.Environment {
			source = Source{ID: reporter.SourceID, Name: "Driver phones", RequireAssignment: true, Purpose: a.Environment, Enabled: true, MaxAgeSeconds: 90}
			enrollmentSource = &source
		} else if !exists || !source.RequireAssignment || !source.Enabled {
			return nil, errors.New("enrollment requires an enabled assignment-required source")
		}
		if err := ValidateSource(source, a.Environment); err != nil {
			return nil, err
		}
	case "import_start":
		if e := json.Unmarshal(req.Payload, &importReq); e != nil {
			return nil, e
		}
		if _, e := a.importLocation(importReq); e != nil {
			return nil, e
		}
		jobID = busconfig.ID()
	case "activate", "rollback":
		if op == "rollback" {
			target = state.Previous
		} else {
			json.Unmarshal(v["dataset_id"], &target)
		}
		if target == "" {
			return nil, errors.New("dataset required")
		}
		d, e := a.Store.Dataset(ctx, target)
		if e != nil {
			return nil, e
		}
		loc, e := d.Timezone()
		if e != nil {
			return nil, e
		}
		today := time.Now().In(loc).Format("2006-01-02")
		if today < d.Start || today > d.End {
			return nil, errors.New("dataset does not cover the current service date; keep it staged")
		}
	case "set_override":
		if e := json.Unmarshal(req.Payload, &override); e != nil {
			return nil, e
		}
		if override.Kind != "route" && override.Kind != "stop" {
			return nil, errors.New("override kind must be route or stop")
		}
		if len(override.Name) > 256 {
			return nil, errors.New("display name too long")
		}
		a.mu.Lock()
		d := a.engine.Dataset
		ok := false
		if d != nil {
			if override.Kind == "route" {
				_, ok = d.Routes[override.ID]
			} else {
				_, ok = d.Stops[override.ID]
			}
		}
		a.mu.Unlock()
		if !ok {
			return nil, errors.New("unknown configured item; import it first")
		}
	case "end_assignment":
		var input struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(req.Payload, &input); err != nil {
			return nil, err
		}
		a.mu.Lock()
		var ok bool
		assignment, ok = a.assignments[input.ID]
		a.mu.Unlock()
		if !ok {
			return nil, errors.New("assignment not found")
		}
		assignment.ValidTo = time.Now()
		if !assignment.ValidTo.After(assignment.ValidFrom) {
			assignment.ValidTo = assignment.ValidFrom
		}
	case "set_assignment":
		if e := json.Unmarshal(req.Payload, &assignment); e != nil {
			return nil, e
		}
		if !businput.Token.MatchString(assignment.ID) || !businput.Token.MatchString(assignment.VehicleID) || len(assignment.VehicleID) > 64 || !assignment.ValidTo.After(assignment.ValidFrom) || assignment.ValidTo.Sub(assignment.ValidFrom) > 48*time.Hour {
			return nil, errors.New("assignment needs a valid ID and a time window up to 48 hours")
		}
		a.mu.Lock()
		d := a.engine.Dataset
		reporter, ok := a.reporters[assignment.ReporterID]
		normalized, _, validTrip := arrivals.NormalizeTrip(d, assignment.Trip)
		if validTrip {
			assignment.Trip = normalized
		}
		if a.engine.Completed[assignment.Trip.Key()] {
			validTrip = false
		}
		for _, other := range a.assignments {
			overlap := assignment.ValidFrom.Before(other.ValidTo) && other.ValidFrom.Before(assignment.ValidTo)
			if other.ID != assignment.ID && overlap && (other.ReporterID == assignment.ReporterID || other.VehicleID == assignment.VehicleID || a.Environment == "production" && func() bool {
				ref, _, valid := arrivals.NormalizeTrip(d, other.Trip)
				return valid && ref.Key() == assignment.Trip.Key()
			}()) {
				validTrip = false
			}
		}
		a.mu.Unlock()
		if !ok || !reporter.Enabled || !validTrip {
			return nil, errors.New("reporter/vehicle/trip mismatch or overlapping assignment")
		}
	}
	answer, e := a.Store.Mutate(ctx, actor, req.ID, op, *req.Revision, json.RawMessage(req.Payload), func(tx *sql.Tx, revision int64) (any, error) {
		switch op {
		case "enroll_reporter":
			// Check inside the callback so committed request retries still return
			// their original result, without silently replacing existing credentials.
			var existing string
			err := tx.QueryRowContext(ctx, a.Store.Query(`SELECT data FROM config_value WHERE kind='reporter' AND id=?`), reporter.ID).Scan(&existing)
			if err == nil {
				var saved Reporter
				if err := json.Unmarshal([]byte(existing), &saved); err != nil {
					return nil, err
				}
				if saved != reporter {
					return nil, errors.New("device already enrolled; use its existing credentials")
				}
			} else if err != sql.ErrNoRows {
				return nil, err
			}
			if enrollmentSource != nil {
				if err := a.Store.SetValue(ctx, tx, "source", enrollmentSource.ID, *enrollmentSource); err != nil {
					return nil, err
				}
			}
			if err := a.Store.SetValue(ctx, tx, "reporter", reporter.ID, reporter); err != nil {
				return nil, err
			}
			public := reporter
			public.TokenHash = ""
			return public, nil
		case "import_start":
			now := time.Now().UnixMilli()
			raw, _ := json.Marshal(importReq)
			_, e := a.Store.TxExec(ctx, tx, `INSERT INTO import_job(id,status,actor,created_at_ms,updated_at_ms,request_json) VALUES(?,'queued',?,?,?,?)`, jobID, actor, now, now, string(raw))
			return map[string]any{"job_id": jobID}, e
		case "activate", "rollback":
			_, e := a.Store.TxExec(ctx, tx, `UPDATE configuration SET previous_dataset=active_dataset,active_dataset=? WHERE id=1`, target)
			return map[string]any{"dataset_id": target, "synchronization": "pending"}, e
		case "set_override":
			return override, a.Store.SetValue(ctx, tx, override.Kind, override.ID, Override{override.Enabled, override.Name})
		case "set_assignment", "end_assignment":
			return assignment, a.Store.SetValue(ctx, tx, "assignment", assignment.ID, assignment)
		case "create_stop", "update_stop", "delete_stop", "create_route", "update_route", "delete_route", "create_schedule", "update_schedule", "delete_schedule":
			return manual.value, a.Store.SetValue(ctx, tx, manual.kind, manual.id, manual.value)
		}
		return nil, errors.New("unsupported mutation")
	})
	if e != nil {
		return nil, e
	}
	if op == "import_start" {
		var saved struct {
			Data struct {
				JobID string `json:"job_id"`
			} `json:"data"`
		}
		json.Unmarshal(answer, &saved)
		if saved.Data.JobID == jobID {
			a.worker.Add(1)
			go func() { defer a.worker.Done(); a.runImport(jobID, importReq) }()
		}
	} else {
		if e = a.Reload(ctx); e != nil {
			return nil, fmt.Errorf("configuration committed; reload failed: %w", e)
		}
	}
	return answer, nil
}
func (a *App) importLocation(req ImportRequest) (string, error) {
	if req.SourceID != "" && req.Archive != "" {
		return "", errors.New("choose a configured source or local archive")
	}
	if req.SourceID != "" {
		for _, v := range a.Feeds {
			if v.ID == req.SourceID {
				return v.URL, nil
			}
		}
		return "", errors.New("unknown configured feed")
	}
	if req.Archive == "" || filepath.Base(req.Archive) != req.Archive || strings.ContainsAny(req.Archive, "\\\x00") {
		return "", errors.New("invalid staged archive ID")
	}
	root, e := filepath.Abs(a.ImportDir)
	if e != nil {
		return "", e
	}
	p, e := filepath.EvalSymlinks(filepath.Join(root, req.Archive))
	if e != nil {
		return "", e
	}
	if filepath.Dir(p) != root {
		return "", errors.New("archive escapes import directory")
	}
	return p, nil
}
func (a *App) runImport(id string, req ImportRequest) {
	a.importMu.Lock()
	defer a.importMu.Unlock()
	ctx := a.ctx
	a.Store.SetJob(ctx, id, "running", "", "")
	location, e := a.importLocation(req)
	if e != nil {
		a.Store.SetJob(ctx, id, "failed", "", e.Error())
		return
	}
	filename := location
	if strings.HasPrefix(location, "https://") {
		filename, e = a.download(ctx, location)
		if e == nil {
			defer os.Remove(filename)
		}
	}
	var summary busconfig.Summary
	if e == nil {
		var d *gtfs.Dataset
		opt := gtfs.ImportOptions{RouteIDs: req.RouteIDs, BusTypes: req.BusTypes}
		sort.Strings(opt.RouteIDs)
		sort.Ints(opt.BusTypes)
		d, e = gtfs.Import(ctx, filename, opt)
		if e == nil {
			summary, e = a.Store.SaveDataset(ctx, d, opt)
		}
	}
	if e != nil {
		a.Store.SetJob(ctx, id, "failed", "", e.Error())
		return
	}
	a.Store.SetJob(ctx, id, "succeeded", summary.ID, "")
}
func (a *App) download(ctx context.Context, source string) (string, error) {
	origin, e := url.Parse(source)
	if e != nil {
		return "", e
	}
	client := &http.Client{Timeout: 3 * time.Minute, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.Host != origin.Host {
			return errors.New("feed redirect outside configured origin")
		}
		return nil
	}}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if e != nil {
		return "", e
	}
	res, e := client.Do(req)
	if e != nil {
		return "", errors.New("feed download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("feed download HTTP %d", res.StatusCode)
	}
	file, e := os.CreateTemp("", "public-bus-*.zip")
	if e != nil {
		return "", e
	}
	name := file.Name()
	n, e := io.Copy(file, io.LimitReader(res.Body, (100<<20)+1))
	closeErr := file.Close()
	if e != nil || closeErr != nil || n > 100<<20 {
		os.Remove(name)
		return "", errors.New("feed download failed or exceeds 100 MiB")
	}
	return name, nil
}
