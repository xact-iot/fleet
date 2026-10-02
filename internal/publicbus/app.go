package publicbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
	nats "github.com/nats-io/nats.go"
)

type Publisher interface {
	PublishDevice(context.Context, string, string, map[string]map[string]any) error
}
type App struct {
	Store                                 *busconfig.Store
	Tenant, Scope, Environment, ImportDir string
	Authorizer                            Authorizer
	Publisher                             Publisher
	NATS                                  *nats.Conn
	ProviderPredictions                   bool
	Feeds                                 []Feed
	mu                                    sync.Mutex
	engine                                *arrivals.Engine
	sources                               map[string]Source
	reporters                             map[string]Reporter
	assignments                           map[string]Assignment
	routeOverrides, stopOverrides         map[string]Override
	manualStops                           map[string]ManualStop
	manualRoutes                          map[string]ManualRoute
	manualSchedules                       map[string]ManualSchedule
	slots                                 []busconfig.Slot
	routesForMap                          []snapshot
	stopAgencies                          map[string]string
	assemblies                            map[string]*assembly
	streamTimes                           map[string]time.Time
	lastSeen                              map[string]time.Time
	ctx                                   context.Context
	cancel                                context.CancelFunc
	worker                                sync.WaitGroup
	importMu                              sync.Mutex
	publishMu                             sync.Mutex
	syncNeeded                            chan struct{}
}
type assembly struct {
	At      time.Time
	Meta    businput.Snapshot
	Parts   map[int]businput.Batch
	Bytes   int
	Created time.Time
}

func New(ctx context.Context, store *busconfig.Store, tenant, scope, env string) (*App, error) {
	if !businput.Token.MatchString(tenant) || !businput.Token.MatchString(scope) || (env != "production" && env != "demo" && env != "test") {
		return nil, errors.New("invalid application scope/environment")
	}
	if e := store.BindScope(ctx, tenant+"/"+scope); e != nil {
		return nil, e
	}
	c, cancel := context.WithCancel(ctx)
	a := &App{Store: store, Tenant: tenant, Scope: scope, Environment: env, assemblies: map[string]*assembly{}, streamTimes: map[string]time.Time{}, lastSeen: map[string]time.Time{}, syncNeeded: make(chan struct{}, 1), ctx: c, cancel: cancel}
	if e := a.Reload(ctx); e != nil {
		cancel()
		return nil, e
	}
	_, e := store.Exec(ctx, `UPDATE import_job SET status='interrupted',error='Application restarted; start a new import' WHERE status IN ('queued','running')`)
	if e != nil {
		return nil, e
	}
	return a, nil
}
func (a *App) Close() { a.cancel(); a.worker.Wait() }
func (a *App) Bootstrap(ctx context.Context, b Bootstrap) error {
	for _, f := range b.Feeds {
		if e := validateFeed(f); e != nil {
			return e
		}
	}
	a.Feeds = b.Feeds
	state, e := a.Store.State(ctx)
	if e != nil {
		return e
	}
	if state.Revision > 0 {
		return nil
	}
	for _, v := range b.Sources {
		if e = ValidateSource(v, a.Environment); e != nil {
			return e
		}
	}
	_, e = a.Store.Mutate(ctx, "system", "bootstrap", "bootstrap", 0, "initial configuration", func(tx *sql.Tx, _ int64) (any, error) {
		for _, v := range b.Sources {
			if e := a.Store.SetValue(ctx, tx, "source", v.ID, v); e != nil {
				return nil, e
			}
		}
		for _, v := range b.Reporters {
			if !businput.Token.MatchString(v.ID) || len(v.TokenHash) != 64 || v.VehicleID == "" {
				return nil, errors.New("invalid reporter enrollment")
			}
			if e := a.Store.SetValue(ctx, tx, "reporter", v.ID, v); e != nil {
				return nil, e
			}
		}
		for _, v := range b.Assignments {
			if e := a.Store.SetValue(ctx, tx, "assignment", v.ID, v); e != nil {
				return nil, e
			}
		}
		return "initialized", nil
	})
	if e != nil {
		return e
	}
	return a.Reload(ctx)
}
func decodeValues[T any](ctx context.Context, s *busconfig.Store, kind string) (map[string]T, error) {
	raw, e := s.Values(ctx, kind)
	if e != nil {
		return nil, e
	}
	out := map[string]T{}
	for k, v := range raw {
		var t T
		if e = json.Unmarshal(v, &t); e != nil {
			return nil, e
		}
		out[k] = t
	}
	return out, nil
}
func (a *App) Reload(ctx context.Context) error {
	state, e := a.Store.State(ctx)
	if e != nil {
		return e
	}
	var d *gtfs.Dataset
	if state.Active != "" {
		d, e = a.Store.Dataset(ctx, state.Active)
		if e != nil {
			return e
		}
	}
	sources, e := decodeValues[Source](ctx, a.Store, "source")
	if e != nil {
		return e
	}
	reporters, e := decodeValues[Reporter](ctx, a.Store, "reporter")
	if e != nil {
		return e
	}
	assignments, e := decodeValues[Assignment](ctx, a.Store, "assignment")
	if e != nil {
		return e
	}
	routes, e := decodeValues[Override](ctx, a.Store, "route")
	if e != nil {
		return e
	}
	stops, e := decodeValues[Override](ctx, a.Store, "stop")
	if e != nil {
		return e
	}
	manualStops, manualRoutes, manualSchedules, e := loadManualRecords(ctx, a.Store)
	if e != nil {
		return e
	}
	d = applyManualDataset(d, manualStops, manualRoutes, manualSchedules)
	var slots []busconfig.Slot
	var mapRoutes []snapshot
	var agencies map[string]string
	if d != nil {
		slots, e = a.Store.ReconcileSlots(ctx, d, func(stop, route string) bool {
			return enabled(routes, stops, stop, route) && manualEnabled(manualStops, manualRoutes, stop, route)
		})
		if e != nil {
			return e
		}
		mapRoutes = routeSnapshots(d, routes, manualRoutes)
		if e = a.padRouteCoordinates(ctx, mapRoutes); e != nil {
			return e
		}
		agencies = stopAgencyNames(d)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	old := a.engine
	a.engine = arrivals.New(d)
	a.engine.ProviderPredictions = a.ProviderPredictions
	if old != nil && old.Dataset != nil && d != nil && old.Dataset.ID == d.ID {
		a.engine.Vehicles = old.Vehicles
		a.engine.Updates = old.Updates
		a.engine.Estimates = old.Estimates
		a.engine.Alerts = old.Alerts
	}
	a.sources = sources
	a.reporters = reporters
	a.assignments = assignments
	a.routeOverrides = routes
	a.stopOverrides = stops
	a.manualStops = manualStops
	a.manualRoutes = manualRoutes
	a.manualSchedules = manualSchedules
	a.slots = slots
	a.routesForMap = mapRoutes
	a.stopAgencies = agencies
	select {
	case a.syncNeeded <- struct{}{}:
	default:
	}
	return nil
}
func enabled(routes, stops map[string]Override, stop, route string) bool {
	if v, ok := routes[route]; ok && !v.Enabled {
		return false
	}
	if v, ok := stops[stop]; ok && !v.Enabled {
		return false
	}
	return true
}
func (a *App) Recover(ctx context.Context) error {
	type entry struct {
		s string
		b businput.Batch
	}
	var entries []entry
	e := a.Store.Replay(ctx, time.Now().Add(-24*time.Hour), func(source string, raw []byte) error {
		var b businput.Batch
		if json.Unmarshal(raw, &b) == nil && b.Version == 1 && b.ID != "" {
			entries = append(entries, entry{source, b})
		}
		return nil
	})
	if e != nil {
		return e
	}
	for _, v := range entries {
		a.mu.Lock()
		src, ok := a.sources[v.s]
		if ok && src.Enabled {
			a.applyLocked(src, v.b, time.Now())
		}
		a.mu.Unlock()
	}
	return nil
}
func (a *App) Connect(nc *nats.Conn) error {
	a.NATS = nc
	prefix := "xact.app.v1." + a.Tenant + ".public_bus." + a.Scope
	if _, e := nc.Subscribe(prefix+".request.*", func(m *nats.Msg) { a.worker.Add(1); go func() { defer a.worker.Done(); a.configMessage(m) }() }); e != nil {
		return e
	}
	if _, e := nc.Subscribe(prefix+".ingest.*", func(m *nats.Msg) {
		source := m.Subject[strings.LastIndexByte(m.Subject, '.')+1:]
		reply := a.Accept(a.ctx, source, m.Data, time.Now())
		raw, _ := json.Marshal(reply)
		m.Respond(raw)
	}); e != nil {
		return e
	}
	return nc.Flush()
}
func (a *App) Accept(ctx context.Context, source string, raw []byte, now time.Time) businput.Reply {
	reply := businput.Reply{Results: []businput.Result{}}
	fail := func(e error) businput.Reply { reply.Error = e.Error(); return reply }
	if len(raw) > businput.MaxBatchBytes {
		return fail(errors.New("input too large"))
	}
	var b businput.Batch
	if e := json.Unmarshal(raw, &b); e != nil || b.Version != 1 || b.ID == "" || len(b.ID) > 256 || len(b.Events) > 2000 {
		return fail(errors.New("invalid batch"))
	}
	a.mu.Lock()
	src, ok := a.sources[source]
	a.mu.Unlock()
	if !ok || !src.Enabled {
		return fail(errors.New("source disabled or unknown"))
	}
	if e := ValidateSource(src, a.Environment); e != nil {
		return fail(e)
	}
	if b.Snapshot != nil {
		v := b.Snapshot
		if v.ID == "" || v.Chunk < 0 || v.Chunks < 1 || v.Chunks > 256 || v.Chunk >= v.Chunks || v.Timestamp.After(now.Add(30*time.Second)) || v.Timestamp.Before(now.Add(-24*time.Hour)) {
			return fail(errors.New("invalid snapshot"))
		}
		if v.Stream != "positions" && v.Stream != "trips" && v.Stream != "alerts" {
			return fail(errors.New("invalid snapshot stream"))
		}
	}
	events := map[string][]byte{}
	observed := now
	for _, v := range b.Events {
		if v.Source != source {
			return fail(errors.New("source mismatch"))
		}
		if e := v.Validate(now); e != nil {
			return fail(e)
		}
		if src.Kind == "mobile" && v.Type != "vehicle_observation" {
			return fail(errors.New("mobile source accepts only observations"))
		}
		if _, ok := events[v.ID]; ok {
			return fail(errors.New("duplicate ID within batch"))
		}
		item, _ := json.Marshal(v)
		events[v.ID] = item
		if v.ObservedAt.Before(observed) {
			observed = v.ObservedAt
		}
	}
	canonical, _ := json.Marshal(b)
	a.mu.Lock()
	if e := a.validateSnapshotLocked(src, b, now); e != nil {
		a.mu.Unlock()
		return fail(e)
	}
	duplicate, e := a.Store.JournalBatch(ctx, source, b.ID, observed, canonical, events)
	if e != nil {
		a.mu.Unlock()
		return fail(e)
	}
	a.lastSeen[source] = now
	e = a.applyLocked(src, b, now)
	a.mu.Unlock()
	if e != nil {
		return fail(e)
	}
	if !duplicate {
		select {
		case a.syncNeeded <- struct{}{}:
		default:
		}
	}
	for _, v := range b.Events {
		status := "accepted"
		if duplicate {
			status = "duplicate"
		}
		reply.Results = append(reply.Results, businput.Result{ID: v.ID, Status: status})
		if !duplicate && v.Type == "vehicle_observation" {
			if err := a.Store.Record(ctx, source+"/"+v.ID, source, src.Purpose, "position", v.ObservedAt, v); err != nil {
				log.Printf("observation history write failed: %v", err)
			}
		}
	}
	reply.OK = true
	return reply
}

// validateSnapshotLocked makes every fallible assembly check before the batch is
// durably acknowledged. Accept holds the same mutex through journal and apply.
func (a *App) validateSnapshotLocked(src Source, b businput.Batch, now time.Time) error {
	snap := b.Snapshot
	if snap == nil || snap.Timestamp.Before(a.streamTimes[src.ID+"/"+snap.Stream]) {
		return nil
	}
	id := src.ID + "/" + snap.Stream + "/" + snap.ID
	v := a.assemblies[id]
	if v == nil {
		live := 0
		for _, item := range a.assemblies {
			if now.Sub(item.Created) <= 5*time.Minute {
				live++
			}
		}
		if live > 32 {
			return errors.New("snapshot assembly capacity reached")
		}
		if lenMustJSON(b) > 32<<20 {
			return errors.New("snapshot exceeds assembly size limit")
		}
		return nil
	}
	if v.Meta.Chunks != snap.Chunks || v.Meta.Full != snap.Full || !v.At.Equal(snap.Timestamp) {
		return errors.New("snapshot metadata conflict")
	}
	if prior, ok := v.Parts[snap.Chunk]; ok {
		if businput.Hash(prior) != businput.Hash(b) {
			return errors.New("snapshot chunk conflict")
		}
	} else if v.Bytes+lenMustJSON(b) > 32<<20 {
		return errors.New("snapshot exceeds assembly size limit")
	}
	return nil
}
func lenMustJSON(v any) int { b, _ := json.Marshal(v); return len(b) }

func (a *App) applyLocked(src Source, b businput.Batch, now time.Time) error {
	if b.Snapshot == nil {
		for _, v := range b.Events {
			a.engine.Apply(v)
		}
		return nil
	}
	snap := b.Snapshot
	key := src.ID + "/" + snap.Stream
	if at := a.streamTimes[key]; snap.Timestamp.Before(at) {
		return nil
	}
	for id, v := range a.assemblies {
		if now.Sub(v.Created) > 5*time.Minute {
			delete(a.assemblies, id)
		}
	}
	id := key + "/" + snap.ID
	v := a.assemblies[id]
	if v == nil {
		if len(a.assemblies) > 32 {
			return errors.New("snapshot assembly capacity reached")
		}
		v = &assembly{At: snap.Timestamp, Meta: *snap, Parts: map[int]businput.Batch{}, Created: now}
		a.assemblies[id] = v
	}
	if v.Meta.Chunks != snap.Chunks || v.Meta.Full != snap.Full || !v.At.Equal(snap.Timestamp) {
		return errors.New("snapshot metadata conflict")
	}
	if prior, ok := v.Parts[snap.Chunk]; ok {
		if businput.Hash(prior) != businput.Hash(b) {
			return errors.New("snapshot chunk conflict")
		}
	} else {
		data, _ := json.Marshal(b)
		v.Bytes += len(data)
		if v.Bytes > 32<<20 {
			delete(a.assemblies, id)
			return errors.New("snapshot exceeds assembly size limit")
		}
		v.Parts[snap.Chunk] = b
	}
	if len(v.Parts) < snap.Chunks {
		return nil
	}
	seen := map[string]bool{}
	for i := 0; i < snap.Chunks; i++ {
		for _, e := range v.Parts[i].Events {
			seen[e.EntityID] = true
			a.engine.Apply(e)
		}
	}
	if snap.Full {
		a.engine.CompleteSnapshot(src.ID, snap.Stream, seen, snap.Timestamp)
	}
	a.streamTimes[key] = snap.Timestamp
	delete(a.assemblies, id)
	return nil
}
func (a *App) Run(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	clean := time.NewTicker(time.Hour)
	defer clean.Stop()
	lastPublish := time.Now()
	if err := a.publish(ctx, lastPublish, true); err != nil {
		log.Printf("XACT synchronization: %v", err)
	}
	lastMinute := lastPublish.Unix() / 60
	dirty := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.syncNeeded:
			dirty = true
		case now := <-ticker.C:
			minute := now.Unix() / 60
			if !dirty && minute == lastMinute {
				continue
			}
			if err := a.Publish(ctx, now); err != nil {
				log.Printf("XACT synchronization: %v", err)
			}
			lastMinute = minute
			dirty = false
		case now := <-clean.C:
			if err := a.Store.Cleanup(ctx, now); err != nil {
				log.Printf("retention cleanup: %v", err)
			}
		}
	}
}
func sortedValues[T any](m map[string]T) []T {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	v := make([]T, 0, len(keys))
	for _, k := range keys {
		v = append(v, m[k])
	}
	return v
}
func sourceVehicle(source, vehicle string) string { return source + "/" + vehicle }
func configError(err error) string {
	if errors.Is(err, busconfig.ErrConflict) {
		return "conflict"
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "not_found"
	}
	return "invalid"
}

var _ = fmt.Sprint
