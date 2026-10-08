package publicbus

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"
)

const (
	runtimeFlushInterval = 30 * time.Second
	inboxCapacity        = 200000
	historyCapacity      = 10000
	historyByteCapacity  = 8 << 20
	persistenceBatchSize = 256
)

type inputKey struct{ source, id string }
type inputReceipt struct {
	key  inputKey
	hash [32]byte
	at   time.Time
}

// Only identities and hashes are retained, never full feed payloads. Call under App.mu.
type memoryInbox struct {
	entries map[inputKey]*list.Element
	order   list.List
}

func (m *memoryInbox) prune(now time.Time) {
	for front := m.order.Front(); front != nil; front = m.order.Front() {
		v := front.Value.(inputReceipt)
		if now.Sub(v.at) < 48*time.Hour {
			break
		}
		delete(m.entries, v.key)
		m.order.Remove(front)
	}
}
func (m *memoryInbox) check(source, batchID string, raw []byte, events map[string][]byte, now time.Time) (bool, map[string]bool, error) {
	m.prune(now)
	fresh := map[string]bool{}
	check := func(id string, data []byte) (bool, error) {
		v := m.entries[inputKey{source, id}]
		if v == nil {
			return false, nil
		}
		if v.Value.(inputReceipt).hash != sha256.Sum256(data) {
			return false, errors.New("event or batch ID reused with different content")
		}
		return true, nil
	}
	duplicate, err := check("batch/"+batchID, raw)
	if err != nil {
		return false, nil, err
	}
	for id, data := range events {
		seen, err := check("event/"+id, data)
		if err != nil {
			return false, nil, err
		}
		fresh[id] = !seen
	}
	return duplicate, fresh, nil
}
func (m *memoryInbox) remember(source, batchID string, raw []byte, events map[string][]byte, now time.Time) {
	if m.entries == nil {
		m.entries = map[inputKey]*list.Element{}
	}
	put := func(id string, data []byte) {
		key := inputKey{source, id}
		if m.entries[key] != nil {
			return
		}
		m.prune(now)
		if len(m.entries) >= inboxCapacity {
			front := m.order.Front()
			delete(m.entries, front.Value.(inputReceipt).key)
			m.order.Remove(front)
		}
		m.entries[key] = m.order.PushBack(inputReceipt{key, sha256.Sum256(data), now})
	}
	for id, data := range events {
		put("event/"+id, data)
	}
	put("batch/"+batchID, raw)
}

type syncKey struct{ typ, id string }
type syncRecord struct {
	desired, hash, ack string
	at                 int64
	lastError          string
}
type historyRecord struct {
	id, source, purpose, kind string
	at                        time.Time
	raw                       []byte
}
type runtimeState struct {
	mu             sync.Mutex
	persistMu      sync.Mutex // Serializes checkpoints with durable bus-session registration.
	devices        map[syncKey]syncRecord
	dirty          map[syncKey]*syncRecord // nil is a pending deletion; records are immutable copies.
	history        []historyRecord
	historyBytes   int
	droppedHistory uint64
}

func (a *App) loadRuntime(ctx context.Context) error {
	r := &runtimeState{devices: map[syncKey]syncRecord{}, dirty: map[syncKey]*syncRecord{}}
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT device_type,device_id,desired_json,desired_hash FROM device_sync_state`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key syncKey
		var v syncRecord
		if err := rows.Scan(&key.typ, &key.id, &v.desired, &v.hash); err != nil {
			return err
		}
		// A restarted RTDB may have lost values, so begin without cached ACKs.
		r.devices[key] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	a.runtime = r
	return nil
}
func (r *runtimeState) records() map[syncKey]syncRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[syncKey]syncRecord, len(r.devices))
	for key, v := range r.devices {
		out[key] = v
	}
	return out
}
func (r *runtimeState) get(key syncKey) (syncRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.devices[key]
	return v, ok
}
func (r *runtimeState) set(key syncKey, v syncRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.devices[key] = v
	r.dirty[key] = &v
}
func (r *runtimeState) remove(key syncKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.devices, key)
	r.dirty[key] = nil
}
func (a *App) saveSync(ctx context.Context, key syncKey, v syncRecord) error {
	_, err := a.Store.Exec(ctx, `INSERT INTO device_sync_state(device_type,device_id,desired_json,desired_hash,ack_hash,last_ack_at_ms,last_error) VALUES(?,?,?,?,?,?,?) ON CONFLICT(device_type,device_id) DO UPDATE SET desired_json=excluded.desired_json,desired_hash=excluded.desired_hash,ack_hash=excluded.ack_hash,last_ack_at_ms=excluded.last_ack_at_ms,last_error=excluded.last_error`, key.typ, key.id, v.desired, v.hash, v.ack, v.at, v.lastError)
	return err
}

// Register a new bus/session before publishing it so a crash cannot leave an
// untracked bus in XACT. Subsequent positions and ACKs stay in memory.
func (a *App) registerBus(ctx context.Context, key syncKey, v syncRecord) error {
	r := a.runtime
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	if err := a.saveSync(ctx, key, v); err != nil {
		return err
	}
	r.set(key, v)
	return nil
}
func (a *App) queueHistory(id, source, purpose, kind string, at time.Time, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		log.Printf("history encoding: %v", err)
		return
	}
	r := a.runtime
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.history) >= historyCapacity || r.historyBytes+len(raw) > historyByteCapacity {
		r.droppedHistory++
		if r.droppedHistory == 1 || r.droppedHistory%1000 == 0 {
			log.Printf("history queue full: dropped %d observations", r.droppedHistory)
		}
		return
	}
	r.history = append(r.history, historyRecord{id, source, purpose, kind, at, raw})
	r.historyBytes += len(raw)
}

// Checkpoint only changed sync records, with one transaction per bounded batch.
// Failed checkpoints remain dirty; history is best effort and dropped on failure.
func (a *App) flushRuntime(ctx context.Context) error {
	r := a.runtime
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	r.mu.Lock()
	pending := make(map[syncKey]*syncRecord, len(r.dirty))
	for key, v := range r.dirty {
		pending[key] = v
	}
	history := r.history
	r.history = nil
	r.historyBytes = 0
	r.mu.Unlock()
	// History must not hold up recoverable sync state when its table fails.
	var syncErr error
	for len(pending) > 0 && syncErr == nil {
		batch := map[syncKey]*syncRecord{}
		for key, v := range pending {
			batch[key] = v
			delete(pending, key)
			if len(batch) >= persistenceBatchSize {
				break
			}
		}
		tx, err := a.Store.DB.BeginTx(ctx, nil)
		if err != nil {
			syncErr = err
			break
		}
		for key, v := range batch {
			if v == nil {
				_, err = a.Store.TxExec(ctx, tx, `DELETE FROM device_sync_state WHERE device_type=? AND device_id=?`, key.typ, key.id)
			} else {
				_, err = a.Store.TxExec(ctx, tx, `INSERT INTO device_sync_state(device_type,device_id,desired_json,desired_hash,ack_hash,last_ack_at_ms,last_error) VALUES(?,?,?,?,?,?,?) ON CONFLICT(device_type,device_id) DO UPDATE SET desired_json=excluded.desired_json,desired_hash=excluded.desired_hash,ack_hash=excluded.ack_hash,last_ack_at_ms=excluded.last_ack_at_ms,last_error=excluded.last_error`, key.typ, key.id, v.desired, v.hash, v.ack, v.at, v.lastError)
			}
			if err != nil {
				break
			}
		}
		if err == nil {
			err = tx.Commit()
		} else {
			tx.Rollback()
		}
		if err != nil {
			syncErr = err
			break
		}
		r.mu.Lock()
		for key, v := range batch {
			if current, ok := r.dirty[key]; ok && current == v {
				delete(r.dirty, key)
			}
		}
		r.mu.Unlock()
	}
	var historyErr error
	for start := 0; start < len(history); start += persistenceBatchSize {
		end := min(start+persistenceBatchSize, len(history))
		tx, err := a.Store.DB.BeginTx(ctx, nil)
		if err == nil {
			for _, v := range history[start:end] {
				_, err = a.Store.TxExec(ctx, tx, `INSERT INTO observation(id,source_id,purpose,kind,observed_at_ms,data) VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, v.id, v.source, v.purpose, v.kind, v.at.UnixMilli(), string(v.raw))
				if err != nil {
					break
				}
			}
			if err == nil {
				err = tx.Commit()
			} else {
				tx.Rollback()
			}
		}
		if err != nil {
			historyErr = err
			r.mu.Lock()
			r.droppedHistory += uint64(len(history) - start)
			r.mu.Unlock()
			log.Printf("history write failed: dropped %d observations: %v", len(history)-start, err)
			break
		}
	}
	return errors.Join(syncErr, historyErr)
}
func (r *runtimeState) stats() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return map[string]any{"sync_devices": len(r.devices), "sync_pending": len(r.dirty), "history_pending": len(r.history), "history_pending_bytes": r.historyBytes, "history_dropped": r.droppedHistory}
}
func (a *App) runPersistence() {
	defer close(a.persistenceDone)
	tick := time.NewTicker(runtimeFlushInterval)
	defer tick.Stop()
	cleanup := time.NewTicker(time.Hour)
	defer cleanup.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-tick.C:
			ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
			if err := a.flushRuntime(ctx); err != nil {
				log.Printf("runtime checkpoint: %v", err)
			}
			cancel()
		case now := <-cleanup.C:
			ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
			if err := a.Store.Cleanup(ctx, now); err != nil {
				log.Printf("retention cleanup: %v", err)
			}
			cancel()
		}
	}
}
