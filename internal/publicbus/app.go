package publicbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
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
	DeleteDevice(context.Context, string, string) error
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
	configMu                              sync.Mutex // Serializes dispatcher and driver assignment mutations.
	engine                                *arrivals.Engine
	driverFollowers                       map[string]*driverFollower
	sources                               map[string]Source
	inputKeyHashes                        map[string]string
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
	busTemplate                           busTemplateState
	syncNeeded                            chan struct{}
	savedCompletions                      map[string]bool
	recordedOutcomes                      map[string]string
	runtime                               *runtimeState
	inbox                                 memoryInbox
	persistenceDone                       chan struct{}
	closeOnce                             sync.Once
	workerMu                              sync.Mutex
	closing                               bool
}
type assembly struct {
	At      time.Time
	Meta    businput.Snapshot
	Parts   map[int]businput.Batch
	Fresh   map[string]bool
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
	a := &App{Store: store, Tenant: tenant, Scope: scope, Environment: env, assemblies: map[string]*assembly{}, streamTimes: map[string]time.Time{}, lastSeen: map[string]time.Time{}, syncNeeded: make(chan struct{}, 1), savedCompletions: map[string]bool{}, recordedOutcomes: map[string]string{}, ctx: c, cancel: cancel}
	if e := a.loadRuntime(ctx); e != nil {
		cancel()
		return nil, e
	}
	if e := a.Reload(ctx); e != nil {
		cancel()
		return nil, e
	}
	_, e := store.Exec(ctx, `UPDATE import_job SET status='interrupted',error='Application restarted; start a new import' WHERE status IN ('queued','running')`)
	if e != nil {
		cancel()
		return nil, e
	}
	a.persistenceDone = make(chan struct{})
	go a.runPersistence()
	return a, nil
}
func (a *App) Close() {
	a.closeOnce.Do(func() {
		a.workerMu.Lock()
		a.closing = true
		a.workerMu.Unlock()
		a.cancel()
		a.worker.Wait()
		<-a.persistenceDone
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := a.flushRuntime(ctx); err != nil {
			log.Printf("shutdown checkpoint: %v", err)
		}
	})
}

// Prevent new callbacks from racing the shutdown wait.
func (a *App) beginWork() bool {
	a.workerMu.Lock()
	defer a.workerMu.Unlock()
	if a.closing {
		return false
	}
	a.worker.Add(1)
	return true
}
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
			if !businput.Token.MatchString(v.ID) || len(v.TokenHash) != 64 {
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
	// Unassigned demo/test producers are authorized by deployment keys. Ignore
	// legacy persisted registrations; removing a key must revoke that source.
	a.mu.Lock()
	for id, src := range sources {
		if !src.RequireAssignment && src.Purpose != "production" {
			delete(sources, id)
		}
	}
	for id := range a.inputKeyHashes {
		if existing, ok := sources[id]; ok && existing.RequireAssignment {
			a.mu.Unlock()
			return errors.New("input key conflicts with an enrolled phone source")
		}
		sources[id] = Source{ID: id, Purpose: a.Environment, Enabled: true, MaxAgeSeconds: 90}
	}
	a.mu.Unlock()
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
	completions, err := decodeValues[completion](ctx, a.Store, "trip_completion")
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	old := a.engine
	if old != nil {
		if err := a.advanceLocked(ctx, time.Now()); err != nil {
			return err
		}
	}
	a.engine = arrivals.New(d)
	a.engine.ProviderPredictions = a.ProviderPredictions
	for _, src := range sources {
		a.engine.SourceMaxAges[src.ID] = time.Duration(src.MaxAgeSeconds) * time.Second
	}
	for id, c := range completions {
		a.savedCompletions[id] = true
		if d != nil && c.Dataset == d.ID {
			a.engine.Completed[c.Trip.Key()] = true
		}
	}
	if old != nil {
		a.engine.Policy = old.Policy
		a.engine.Counts = old.Counts
	}
	if old != nil && old.Dataset != nil && d != nil && old.Dataset.ID == d.ID {
		a.engine.Vehicles = old.Vehicles
		a.engine.Updates = old.Updates
		a.engine.Estimates = old.Estimates
		a.engine.Alerts = old.Alerts
		a.engine.Tracks = old.Tracks
		a.engine.Outcomes = old.Outcomes
		for key, done := range old.Completed {
			if done {
				a.engine.Completed[key] = true
			}
		}
	}
	if old != nil && (old.Dataset == nil || d == nil || old.Dataset.ID != d.ID) {
		for key, t := range old.Tracks {
			if t.Active() {
				old.Retire(key, "dataset_changed", time.Now())
			}
		}
		a.engine.Tracks = old.Tracks
		a.engine.Outcomes = old.Outcomes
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
func (a *App) Connect(nc *nats.Conn) error {
	a.NATS = nc
	prefix := "xact.app.v1." + a.Tenant + ".public_bus." + a.Scope
	if _, e := nc.Subscribe(prefix+".request.*", func(m *nats.Msg) {
		if !a.beginWork() {
			return
		}
		go func() { defer a.worker.Done(); a.configMessage(m) }()
	}); e != nil {
		return e
	}
	if _, e := nc.Subscribe(prefix+".ingest.*", func(m *nats.Msg) {
		if !a.beginWork() {
			return
		}
		defer a.worker.Done()
		started := time.Now()
		deadline, err := inputRequestDeadline(m, started)
		if err != nil {
			log.Printf("input request discarded: %v", err)
			return
		}
		ctx, cancel := context.WithDeadline(a.ctx, deadline)
		defer cancel()
		source := m.Subject[strings.LastIndexByte(m.Subject, '.')+1:]
		reply := a.AcceptWithKey(ctx, source, m.Data, started, m.Header.Get(businput.InputKeyHeader))
		elapsed := time.Since(started)
		if ctx.Err() != nil {
			log.Printf("input %s: processing deadline exceeded after %s; acknowledgment omitted", source, elapsed.Round(time.Millisecond))
			return
		}
		raw, _ := json.Marshal(reply)
		if err := m.Respond(raw); err != nil {
			log.Printf("input %s: acknowledgment failed: %v", source, err)
		}
		if elapsed > 5*time.Second {
			log.Printf("input %s: slow acknowledgment after %s", source, elapsed.Round(time.Millisecond))
		}
	}); e != nil {
		return e
	}
	return nc.Flush()
}
func (a *App) Accept(ctx context.Context, source string, raw []byte, now time.Time) businput.Reply {
	return a.AcceptWithKey(ctx, source, raw, now, "")
}

func (a *App) AcceptWithKey(ctx context.Context, source string, raw []byte, now time.Time, key string) businput.Reply {
	reply := businput.Reply{Results: []businput.Result{}}
	fail := func(e error) businput.Reply {
		a.mu.Lock()
		a.engine.Counts["rejected_batches"]++
		a.mu.Unlock()
		reply.Error = e.Error()
		return reply
	}
	if len(raw) > businput.MaxBatchBytes {
		return fail(errors.New("input too large"))
	}
	var b businput.Batch
	if e := json.Unmarshal(raw, &b); e != nil || b.Version != 1 || b.ID == "" || len(b.ID) > 256 || len(b.Events) > 2000 {
		return fail(errors.New("invalid batch"))
	}
	a.mu.Lock()
	src, ok := a.sources[source]
	keyHash := a.inputKeyHashes[source]
	a.mu.Unlock()
	if !ok || !src.Enabled {
		return fail(errors.New("source disabled or unknown"))
	}
	if e := ValidateSource(src, a.Environment); e != nil {
		return fail(e)
	}
	if !src.RequireAssignment && src.Purpose != "production" && !validInputKey(key, keyHash) {
		return fail(errors.New("invalid input key"))
	}
	if src.RequireAssignment && b.Snapshot != nil {
		return fail(errors.New("assignment-required source does not accept snapshots"))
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
	for _, v := range b.Events {
		if v.Source != source {
			return fail(errors.New("source mismatch"))
		}
		if e := v.Validate(now); e != nil {
			return fail(e)
		}
		if src.RequireAssignment && (v.Type != "vehicle_observation" || v.Deleted) {
			return fail(errors.New("assignment-required source accepts only vehicle observations"))
		}
		if _, ok := events[v.ID]; ok {
			return fail(errors.New("duplicate ID within batch"))
		}
		item, _ := json.Marshal(v)
		events[v.ID] = item
	}
	canonical, _ := json.Marshal(b)
	a.mu.Lock()
	if e := a.validateSnapshotLocked(src, b, now); e != nil {
		a.mu.Unlock()
		return fail(e)
	}
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		return fail(err)
	}
	duplicate, fresh, e := a.inbox.check(source, b.ID, canonical, events, now)
	if e != nil {
		a.mu.Unlock()
		return fail(e)
	}
	if !duplicate {
		rollback := a.engine.CloneState()
		priorStreamTimes := maps.Clone(a.streamTimes)
		priorAssemblies := map[string]*assembly{}
		for key, part := range a.assemblies {
			copy := *part
			copy.Parts = maps.Clone(part.Parts)
			copy.Fresh = maps.Clone(part.Fresh)
			priorAssemblies[key] = &copy
		}
		e = a.applyLocked(src, b, now, fresh)
		if e == nil {
			e = a.advanceLocked(ctx, now)
		}
		if e != nil {
			a.engine = rollback
			a.assemblies = priorAssemblies
			a.streamTimes = priorStreamTimes
			a.mu.Unlock()
			return fail(e)
		}
		a.inbox.remember(source, b.ID, canonical, events, now)
		for _, event := range b.Events {
			if fresh[event.ID] && event.Type == "vehicle_observation" {
				a.queueHistory(source+"/"+event.ID, source, src.Purpose, "position", event.ObservedAt, event)
			}
		}
		a.lastSeen[source] = now
	} else {
		a.engine.Counts["duplicate_batches"]++
		if e = a.advanceLocked(ctx, now); e != nil {
			a.mu.Unlock()
			return fail(e)
		}
	}
	a.mu.Unlock()
	if !duplicate {
		select {
		case a.syncNeeded <- struct{}{}:
		default:
		}
	}
	for _, v := range b.Events {
		status := "accepted"
		if duplicate || !fresh[v.ID] {
			status = "duplicate"
		}
		reply.Results = append(reply.Results, businput.Result{ID: v.ID, Status: status})
	}
	reply.OK = true
	return reply
}

// validateSnapshotLocked makes every fallible assembly check before the batch is
// acknowledged. Accept holds the same mutex through identity checking and apply.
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

func (a *App) applyLocked(src Source, b businput.Batch, now time.Time, fresh map[string]bool) error {
	if b.Snapshot == nil {
		for _, v := range b.Events {
			if fresh[v.ID] {
				a.applyEventLocked(src, v, now)
			}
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
		v = &assembly{At: snap.Timestamp, Meta: *snap, Parts: map[int]businput.Batch{}, Fresh: map[string]bool{}, Created: now}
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
		for id, ok := range fresh {
			if ok {
				v.Fresh[id] = true
			}
		}
	}
	if len(v.Parts) < snap.Chunks {
		return nil
	}
	seen := map[string]bool{}
	for i := 0; i < snap.Chunks; i++ {
		for _, e := range v.Parts[i].Events {
			seen[e.EntityID] = true
			if v.Fresh[e.ID] {
				a.applyEventLocked(src, e, now)
			}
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
	if !a.beginWork() {
		return
	}
	defer a.worker.Done()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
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
		case <-a.ctx.Done():
			return
		case <-a.syncNeeded:
			dirty = true
		case now := <-ticker.C:
			minute := now.Unix() / 60
			if !dirty && minute == lastMinute && !a.lifecycleDue(now) {
				continue
			}
			if err := a.Publish(ctx, now); err != nil {
				log.Printf("XACT synchronization: %v", err)
			}
			lastMinute = minute
			dirty = false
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
