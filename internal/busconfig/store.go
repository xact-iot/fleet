// Package busconfig owns the public bus application's separate SQL database.
package busconfig

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fleet-tracking/internal/gtfs"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

var ErrConflict = errors.New("configuration revision conflict")

type Store struct {
	DB       *sql.DB
	postgres bool
	mu       sync.Mutex
}

func ID() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b[:])
}
func Open(ctx context.Context, dsn string) (*Store, error) {
	driver := "sqlite"
	s := &Store{}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		driver = "pgx"
		s.postgres = true
	} else if strings.HasPrefix(dsn, "sqlite:") {
		dsn = strings.TrimPrefix(dsn, "sqlite:")
		if dsn == "" {
			return nil, errors.New("empty SQLite path")
		}
		if dsn != ":memory:" {
			if e := os.MkdirAll(filepath.Dir(dsn), 0700); e != nil {
				return nil, e
			}
		}
	} else {
		return nil, errors.New("PUBLIC_BUS_DATABASE_URL must begin sqlite: or postgres://")
	}
	db, e := sql.Open(driver, dsn)
	if e != nil {
		return nil, e
	}
	s.DB = db
	db.SetMaxOpenConns(1)
	if e = db.PingContext(ctx); e != nil {
		db.Close()
		return nil, fmt.Errorf("database unavailable: %T", e)
	}
	if !s.postgres {
		for _, q := range []string{"PRAGMA foreign_keys=ON", "PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000"} {
			if _, e = db.ExecContext(ctx, q); e != nil {
				db.Close()
				return nil, e
			}
		}
	}
	if e = s.migrate(ctx); e != nil {
		db.Close()
		return nil, e
	}
	return s, nil
}
func (s *Store) Close() error { return s.DB.Close() }
func (s *Store) q(query string) string {
	if !s.postgres {
		return query
	}
	i := 0
	var out strings.Builder
	for _, r := range query {
		if r == '?' {
			i++
			fmt.Fprintf(&out, "$%d", i)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}
func (s *Store) Exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return s.DB.ExecContext(ctx, s.q(q), args...)
}
func (s *Store) migrate(ctx context.Context) error {
	blob := "BLOB"
	if s.postgres {
		blob = "BYTEA"
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS schema_migration(version INTEGER PRIMARY KEY, applied_at_ms BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS configuration(id INTEGER PRIMARY KEY CHECK(id=1), revision BIGINT NOT NULL, active_dataset TEXT NOT NULL DEFAULT '', previous_dataset TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS dataset(id TEXT PRIMARY KEY, sha256 TEXT NOT NULL, selection_hash TEXT NOT NULL, version TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL, imported_at_ms BIGINT NOT NULL, summary TEXT NOT NULL, content ` + blob + ` NOT NULL, UNIQUE(sha256,selection_hash))`,
		`CREATE TABLE IF NOT EXISTS config_value(kind TEXT NOT NULL,id TEXT NOT NULL,data TEXT NOT NULL,PRIMARY KEY(kind,id))`,
		`CREATE TABLE IF NOT EXISTS import_job(id TEXT PRIMARY KEY,status TEXT NOT NULL,actor TEXT NOT NULL,created_at_ms BIGINT NOT NULL,updated_at_ms BIGINT NOT NULL,dataset_id TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT '',request_json TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS mutation_result(actor TEXT NOT NULL,request_id TEXT NOT NULL,request_hash TEXT NOT NULL,result_json TEXT NOT NULL,PRIMARY KEY(actor,request_id))`,
		`CREATE TABLE IF NOT EXISTS config_audit(id TEXT PRIMARY KEY,revision BIGINT NOT NULL,actor TEXT NOT NULL,operation TEXT NOT NULL,created_at_ms BIGINT NOT NULL,data TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS stop_route_slot(stop_id TEXT NOT NULL,route_id TEXT NOT NULL,slot_no INTEGER NOT NULL CHECK(slot_no>0),active INTEGER NOT NULL,PRIMARY KEY(stop_id,route_id),UNIQUE(stop_id,slot_no))`,
		`CREATE TABLE IF NOT EXISTS telemetry_inbox(source_id TEXT NOT NULL,event_id TEXT NOT NULL,observed_at_ms BIGINT NOT NULL,received_at_ms BIGINT NOT NULL,payload_hash TEXT NOT NULL,payload_json TEXT NOT NULL,PRIMARY KEY(source_id,event_id))`,
		`CREATE INDEX IF NOT EXISTS telemetry_time ON telemetry_inbox(received_at_ms)`,
		`CREATE TABLE IF NOT EXISTS device_sync_state(device_type TEXT NOT NULL,device_id TEXT NOT NULL,desired_json TEXT NOT NULL,desired_hash TEXT NOT NULL,ack_hash TEXT NOT NULL DEFAULT '',last_ack_at_ms BIGINT NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',PRIMARY KEY(device_type,device_id))`,
		`CREATE TABLE IF NOT EXISTS observation(id TEXT PRIMARY KEY,source_id TEXT NOT NULL,purpose TEXT NOT NULL,kind TEXT NOT NULL,observed_at_ms BIGINT NOT NULL,data TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS observation_time ON observation(observed_at_ms)`,
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, q := range statements {
		if _, e = tx.ExecContext(ctx, q); e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO configuration(id,revision) VALUES(1,0) ON CONFLICT(id) DO NOTHING`); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, s.q(`INSERT INTO schema_migration(version,applied_at_ms) VALUES(1,?) ON CONFLICT(version) DO NOTHING`), time.Now().UnixMilli()); e != nil {
		return e
	}
	if e = s.migratePhoneEnrollments(ctx, tx); e != nil {
		return e
	}
	return tx.Commit()
}

// Scope binding prevents accidentally pointing two organisations at one database.
func (s *Store) BindScope(ctx context.Context, scope string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var current string
	if e := s.DB.QueryRowContext(ctx, `SELECT scope FROM configuration WHERE id=1`).Scan(&current); e != nil {
		return e
	}
	if current != "" && current != scope {
		return errors.New("database belongs to another tenant/zone")
	}
	_, e := s.Exec(ctx, `UPDATE configuration SET scope=? WHERE id=1`, scope)
	return e
}

type State struct {
	Revision int64  `json:"revision"`
	Active   string `json:"active_dataset"`
	Previous string `json:"previous_dataset"`
}

func (s *Store) State(ctx context.Context) (v State, e error) {
	e = s.DB.QueryRowContext(ctx, `SELECT revision,active_dataset,previous_dataset FROM configuration WHERE id=1`).Scan(&v.Revision, &v.Active, &v.Previous)
	return
}

type Summary struct {
	ID         string    `json:"id"`
	Version    string    `json:"version"`
	Start      string    `json:"start"`
	End        string    `json:"end"`
	Routes     int       `json:"routes"`
	Stops      int       `json:"stops"`
	Trips      int       `json:"trips"`
	Warnings   []string  `json:"warnings"`
	ImportedAt time.Time `json:"imported_at"`
}

func SummaryOf(d *gtfs.Dataset) Summary {
	return Summary{d.ID, d.Version, d.Start, d.End, len(d.Routes), len(d.Stops), len(d.Trips), d.Warnings, d.ImportedAt}
}

// Immutable snapshots retain the full validated GTFS dependency graph. SQLite and
// PostgreSQL use the same compressed JSON representation; no JSON SQL extension
// or provider-specific storage is required. Runtime indexes are rebuilt on load.
func (s *Store) SaveDataset(ctx context.Context, d *gtfs.Dataset, opt gtfs.ImportOptions) (Summary, error) {
	selection, _ := json.Marshal(opt)
	digest := sha256.Sum256(selection)
	sel := hex.EncodeToString(digest[:])
	var existing string
	e := s.DB.QueryRowContext(ctx, s.q(`SELECT summary FROM dataset WHERE sha256=? AND selection_hash=?`), d.SHA256, sel).Scan(&existing)
	if e == nil {
		var v Summary
		e = json.Unmarshal([]byte(existing), &v)
		return v, e
	}
	if e != sql.ErrNoRows {
		return Summary{}, e
	}
	d.ID = ID()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if e = json.NewEncoder(z).Encode(d); e != nil {
		return Summary{}, e
	}
	if e = z.Close(); e != nil {
		return Summary{}, e
	}
	summary := SummaryOf(d)
	raw, _ := json.Marshal(summary)
	_, e = s.Exec(ctx, `INSERT INTO dataset(id,sha256,selection_hash,version,start_date,end_date,imported_at_ms,summary,content) VALUES(?,?,?,?,?,?,?,?,?)`, d.ID, d.SHA256, sel, d.Version, d.Start, d.End, d.ImportedAt.UnixMilli(), string(raw), buf.Bytes())
	return summary, e
}
func (s *Store) Dataset(ctx context.Context, id string) (*gtfs.Dataset, error) {
	var b []byte
	if e := s.DB.QueryRowContext(ctx, s.q(`SELECT content FROM dataset WHERE id=?`), id).Scan(&b); e != nil {
		return nil, e
	}
	z, e := gzip.NewReader(bytes.NewReader(b))
	if e != nil {
		return nil, e
	}
	defer z.Close()
	var d gtfs.Dataset
	e = json.NewDecoder(io.LimitReader(z, 2<<30)).Decode(&d)
	return &d, e
}
func (s *Store) Datasets(ctx context.Context) ([]Summary, error) {
	rows, e := s.DB.QueryContext(ctx, `SELECT summary FROM dataset ORDER BY imported_at_ms DESC`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Summary{}
	for rows.Next() {
		var raw string
		if e = rows.Scan(&raw); e != nil {
			return nil, e
		}
		var v Summary
		if e = json.Unmarshal([]byte(raw), &v); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type Mutation func(*sql.Tx, int64) (any, error)

func (s *Store) Mutate(ctx context.Context, actor, id, operation string, expected int64, payload any, fn Mutation) (json.RawMessage, error) {
	if id == "" || len(id) > 128 {
		return nil, errors.New("request_id required (max 128 characters)")
	}
	raw, _ := json.Marshal(struct {
		Op      string
		Payload any
	}{operation, payload})
	h := sha256.Sum256(raw)
	hash := hex.EncodeToString(h[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var savedHash, saved string
	e = tx.QueryRowContext(ctx, s.q(`SELECT request_hash,result_json FROM mutation_result WHERE actor=? AND request_id=?`), actor, id).Scan(&savedHash, &saved)
	if e == nil {
		if savedHash != hash {
			return nil, errors.New("request_id reused with different content")
		}
		return json.RawMessage(saved), nil
	}
	if e != sql.ErrNoRows {
		return nil, e
	}
	res, e := tx.ExecContext(ctx, s.q(`UPDATE configuration SET revision=revision+1 WHERE id=1 AND revision=?`), expected)
	if e != nil {
		return nil, e
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return nil, ErrConflict
	}
	rev := expected + 1
	v, e := fn(tx, rev)
	if e != nil {
		return nil, e
	}
	answer, e := json.Marshal(map[string]any{"revision": rev, "data": v})
	if e != nil {
		return nil, e
	}
	if _, e = tx.ExecContext(ctx, s.q(`INSERT INTO mutation_result(actor,request_id,request_hash,result_json) VALUES(?,?,?,?)`), actor, id, hash, string(answer)); e != nil {
		return nil, e
	}
	if _, e = tx.ExecContext(ctx, s.q(`INSERT INTO config_audit(id,revision,actor,operation,created_at_ms,data) VALUES(?,?,?,?,?,?)`), ID(), rev, actor, operation, time.Now().UnixMilli(), string(raw)); e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return answer, nil
}
func (s *Store) TxExec(ctx context.Context, tx *sql.Tx, q string, args ...any) (sql.Result, error) {
	return tx.ExecContext(ctx, s.q(q), args...)
}
func (s *Store) SetValue(ctx context.Context, tx *sql.Tx, kind, id string, v any) error {
	raw, e := json.Marshal(v)
	if e != nil {
		return e
	}
	_, e = s.TxExec(ctx, tx, `INSERT INTO config_value(kind,id,data) VALUES(?,?,?) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data`, kind, id, string(raw))
	return e
}
func (s *Store) Values(ctx context.Context, kind string) (map[string]json.RawMessage, error) {
	rows, e := s.DB.QueryContext(ctx, s.q(`SELECT id,data FROM config_value WHERE kind=?`), kind)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	m := map[string]json.RawMessage{}
	for rows.Next() {
		var k, v string
		if e = rows.Scan(&k, &v); e != nil {
			return nil, e
		}
		m[k] = json.RawMessage(v)
	}
	return m, rows.Err()
}

type Job struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Actor     string `json:"actor"`
	Created   int64  `json:"created_at_ms"`
	Updated   int64  `json:"updated_at_ms"`
	DatasetID string `json:"dataset_id"`
	Error     string `json:"error"`
}

func (s *Store) Jobs(ctx context.Context) ([]Job, error) {
	rows, e := s.DB.QueryContext(ctx, `SELECT id,status,actor,created_at_ms,updated_at_ms,dataset_id,error FROM import_job ORDER BY created_at_ms DESC LIMIT 30`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		var v Job
		if e = rows.Scan(&v.ID, &v.Status, &v.Actor, &v.Created, &v.Updated, &v.DatasetID, &v.Error); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) SetJob(ctx context.Context, id, status, dataset, errText string) error {
	_, e := s.Exec(ctx, `UPDATE import_job SET status=?,dataset_id=?,error=?,updated_at_ms=? WHERE id=?`, status, dataset, errText, time.Now().UnixMilli(), id)
	return e
}
func (s *Store) Journal(ctx context.Context, source, id string, observed time.Time, raw []byte) (bool, error) {
	h := sha256.Sum256(raw)
	hash := hex.EncodeToString(h[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	result, e := s.Exec(ctx, `INSERT INTO telemetry_inbox(source_id,event_id,observed_at_ms,received_at_ms,payload_hash,payload_json) VALUES(?,?,?,?,?,?) ON CONFLICT(source_id,event_id) DO NOTHING`, source, id, observed.UnixMilli(), time.Now().UnixMilli(), hash, string(raw))
	if e != nil {
		return false, e
	}
	n, _ := result.RowsAffected()
	if n == 1 {
		return false, nil
	}
	var old string
	e = s.DB.QueryRowContext(ctx, s.q(`SELECT payload_hash FROM telemetry_inbox WHERE source_id=? AND event_id=?`), source, id).Scan(&old)
	if e != nil {
		return false, e
	}
	if old != hash {
		return false, errors.New("event ID conflicts with previous content")
	}
	return true, nil
}
func (s *Store) Replay(ctx context.Context, since time.Time, fn func(string, []byte) error) error {
	rows, e := s.DB.QueryContext(ctx, s.q(`SELECT source_id,payload_json FROM telemetry_inbox WHERE received_at_ms>=? ORDER BY observed_at_ms,event_id`), since.UnixMilli())
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var source, raw string
		if e = rows.Scan(&source, &raw); e != nil {
			return e
		}
		if e = fn(source, []byte(raw)); e != nil {
			return e
		}
	}
	return rows.Err()
}
func (s *Store) Record(ctx context.Context, id, source, purpose, kind string, at time.Time, data any) error {
	raw, e := json.Marshal(data)
	if e != nil {
		return e
	}
	_, e = s.Exec(ctx, `INSERT INTO observation(id,source_id,purpose,kind,observed_at_ms,data) VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, source, purpose, kind, at.UnixMilli(), string(raw))
	return e
}

// RecordTx journals history in the input transaction, avoiding one commit per vehicle.
func (s *Store) RecordTx(ctx context.Context, tx *sql.Tx, id, source, purpose, kind string, at time.Time, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = s.TxExec(ctx, tx, `INSERT INTO observation(id,source_id,purpose,kind,observed_at_ms,data) VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, source, purpose, kind, at.UnixMilli(), string(raw))
	return err
}

func (s *Store) Cleanup(ctx context.Context, now time.Time) error {
	if _, e := s.Exec(ctx, `DELETE FROM telemetry_inbox WHERE received_at_ms<?`, now.Add(-48*time.Hour).UnixMilli()); e != nil {
		return e
	}
	_, e := s.Exec(ctx, `DELETE FROM observation WHERE observed_at_ms<?`, now.Add(-30*24*time.Hour).UnixMilli())
	return e
}

type Slot struct {
	StopID  string `json:"stop_id"`
	RouteID string `json:"route_id"`
	Number  int    `json:"slot"`
	Active  bool   `json:"active"`
}

func (s *Store) ReconcileSlots(ctx context.Context, d *gtfs.Dataset, enabled func(string, string) bool) ([]Slot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, `SELECT stop_id,route_id,slot_no FROM stop_route_slot`)
	if e != nil {
		return nil, e
	}
	all := map[string]Slot{}
	max := map[string]int{}
	for rows.Next() {
		var v Slot
		if e = rows.Scan(&v.StopID, &v.RouteID, &v.Number); e != nil {
			rows.Close()
			return nil, e
		}
		all[v.StopID+"\x00"+v.RouteID] = v
		if v.Number > max[v.StopID] {
			max[v.StopID] = v.Number
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	for _, id := range gtfs.SortedKeys(d.Trips) {
		t := d.Trips[id]
		for _, st := range t.Stops {
			if !enabled(st.StopID, t.RouteID) {
				continue
			}
			key := st.StopID + "\x00" + t.RouteID
			v, ok := all[key]
			if !ok {
				max[st.StopID]++
				v = Slot{StopID: st.StopID, RouteID: t.RouteID, Number: max[st.StopID]}
			}
			v.Active = true
			all[key] = v
		}
	}
	out := []Slot{}
	for _, k := range gtfs.SortedKeys(all) {
		v := all[k]
		active := 0
		if v.Active {
			active = 1
		}
		if _, e = s.TxExec(ctx, tx, `INSERT INTO stop_route_slot(stop_id,route_id,slot_no,active) VALUES(?,?,?,?) ON CONFLICT(stop_id,route_id) DO UPDATE SET active=excluded.active`, v.StopID, v.RouteID, v.Number, active); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, tx.Commit()
}

// JournalBatch atomically checks event identity and persists the recoverable batch.
// Fresh event IDs prevent re-uploaded batches from reactivating retired buses.
func (s *Store) JournalBatch(ctx context.Context, source, batchID string, observed time.Time, raw []byte, events map[string][]byte, apply ...func(*sql.Tx, map[string]bool) error) (bool, map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return false, nil, e
	}
	defer tx.Rollback()
	duplicate := false
	fresh := map[string]bool{}
	put := func(id string, data []byte) error {
		h := sha256.Sum256(data)
		hash := hex.EncodeToString(h[:])
		res, e := tx.ExecContext(ctx, s.q(`INSERT INTO telemetry_inbox(source_id,event_id,observed_at_ms,received_at_ms,payload_hash,payload_json) VALUES(?,?,?,?,?,?) ON CONFLICT(source_id,event_id) DO NOTHING`), source, id, observed.UnixMilli(), time.Now().UnixMilli(), hash, string(data))
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n > 0 && strings.HasPrefix(id, "event/") {
			fresh[strings.TrimPrefix(id, "event/")] = true
		}
		if n == 0 {
			var old string
			if e = tx.QueryRowContext(ctx, s.q(`SELECT payload_hash FROM telemetry_inbox WHERE source_id=? AND event_id=?`), source, id).Scan(&old); e != nil {
				return e
			}
			if old != hash {
				return errors.New("event or batch ID reused with different content")
			}
			if strings.HasPrefix(id, "batch/") {
				duplicate = true
			}
		}
		return nil
	}
	for id, v := range events {
		if e = put("event/"+id, v); e != nil {
			return false, nil, e
		}
	}
	if e = put("batch/"+batchID, raw); e != nil {
		return false, nil, e
	}
	if !duplicate {
		for _, fn := range apply {
			if err := fn(tx, fresh); err != nil {
				return false, nil, err
			}
		}
	}
	return duplicate, fresh, tx.Commit()
}
func (s *Store) Query(query string) string { return s.q(query) }
