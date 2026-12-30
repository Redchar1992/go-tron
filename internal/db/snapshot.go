package db

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Database layers a stack of in-memory revoking sessions over a base KV, mirroring
// java-tron's SnapshotManager / RevokingDatabase.
//
//   - BuildSession pushes a new overlay onto the stack.
//   - Put/Delete write into the top overlay (or directly to base if no session is open).
//   - Get/Has read top-down through the overlays, then fall through to base.
//   - Commit merges the top overlay into its parent (or flushes to base if it is the
//     only session), then pops it.
//   - Revoke discards the top overlay (rollback), then pops it.
//
// This is the rollback primitive that block/transaction execution and fork switching
// build on: open a session before applying a tx/block, Commit on success, Revoke on
// failure; switchFork pops sessions back to the fork point.
//
// Database is goroutine-safe at the API boundary. Like java-tron's revoking DB it is
// intended to be driven by the single chain-processing goroutine; the mutex guards
// against accidental concurrent access rather than enabling parallel mutation.
type Database struct {
	mu       sync.RWMutex
	base     KV
	sessions []*session
	overlay  map[string]entry
}

type entry struct {
	value   []byte
	deleted bool
}

type session struct {
	writes map[string]entry
}

func newSession() *session { return &session{writes: make(map[string]entry)} }

// NewDatabase wraps a committed base KV with the revoking-session machinery.
func NewDatabase(base KV) *Database {
	return &Database{base: base}
}

// IsCheckpointView identifies a native comparison overlay without probing
// any keys. Even a failed speculative lookup would change its read set.
func (d *Database) IsCheckpointView() bool {
	_, ok := d.base.(interface{ CheckpointView() })
	return ok
}

// BaseMaterialized reports whether a split-store reader incorporated the
// complete external range into a logical read. A local KV containing just
// the primary row cannot attest to an external range, even if its scan is empty.
func (d *Database) BaseMaterialized(prefix []byte) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	source, ok := d.base.(interface{ Materialized([]byte) bool })
	return ok && source.Materialized(prefix)
}

// Depth reports the number of open (uncommitted) sessions.
func (d *Database) Depth() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.sessions)
}

// BuildSession pushes a new revoking session and returns the resulting depth.
func (d *Database) BuildSession() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sessions = append(d.sessions, newSession())
	return len(d.sessions)
}

// ReplaceSessions tries a competing branch above the common prefix. The
// single chain writer must hold its lock and only mutate NEW sessions inside
// apply. Keep the original overlays intact until the entire branch succeeds:
// replaying them after failure could itself fail or deliver receipts twice.
func (d *Database) ReplaceSessions(drop int, apply func() error) error {
	d.mu.Lock()
	old := d.sessions
	if drop < 0 || drop > len(old) {
		d.mu.Unlock()
		return fmt.Errorf("db: cannot replace %d of %d sessions", drop, len(old))
	}
	if drop != 0 {
		base := len(old) - drop
		// Bound capacity so BuildSession cannot overwrite the suspended tail.
		d.sessions = old[:base:base]
		d.rebuildOverlayLocked()
	}
	d.mu.Unlock()
	accepted := false
	defer func() {
		if !accepted {
			d.mu.Lock()
			if drop == 0 {
				clear(d.sessions[len(old):])
			}
			d.sessions = old
			d.rebuildOverlayLocked()
			d.mu.Unlock()
		}
	}()
	err := apply()
	accepted = err == nil
	return err
}

// Get reads top-down through open sessions, then the base store.
func (d *Database) Get(key []byte) ([]byte, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.overlay) > 0 {
		if e, ok := d.overlay[string(key)]; ok {
			if e.deleted {
				return nil, ErrNotFound
			}
			return append([]byte(nil), e.value...), nil
		}
	}
	return d.base.Get(key)
}

// GetAtDepth reads the base plus the oldest depth sessions. The merged
// overlay includes newer writes and must not be used for a solid-state read.
// The caller must pin the session stack while resolving and using depth.
func (d *Database) GetAtDepth(key []byte, depth int) ([]byte, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if depth < 0 || depth > len(d.sessions) {
		return nil, fmt.Errorf("db: session depth %d outside [0,%d]", depth, len(d.sessions))
	}
	for i := depth - 1; i >= 0; i-- {
		if e, ok := d.sessions[i].writes[string(key)]; ok {
			if e.deleted {
				return nil, ErrNotFound
			}
			return bytes.Clone(e.value), nil
		}
	}
	return d.base.Get(key)
}

// Has reports whether key is visible (respecting overlay tombstones).
func (d *Database) Has(key []byte) (bool, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.overlay) > 0 {
		if e, ok := d.overlay[string(key)]; ok {
			return !e.deleted, nil
		}
	}
	return d.base.Has(key)
}

// HasOverlay reports whether key has an uncommitted write or tombstone in any open session.
func (d *Database) HasOverlay(key []byte) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.overlay) == 0 {
		return false
	}
	_, ok := d.overlay[string(key)]
	return ok
}

// Scan returns every visible entry whose key starts with prefix, sorted by key. It merges
// the base store with the open sessions bottom-up (so an inner session's write or tombstone
// overrides the base / an outer session), giving the same top-down visibility as Get.
func (d *Database) Scan(prefix []byte) ([]KVPair, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	merged := map[string][]byte{}
	base, err := d.base.Scan(prefix)
	if err != nil {
		return nil, err
	}
	for _, p := range base {
		merged[string(p.Key)] = p.Value
	}
	p := string(prefix)
	for i := 0; i < len(d.sessions); i++ {
		for k, e := range d.sessions[i].writes {
			if !strings.HasPrefix(k, p) {
				continue
			}
			if e.deleted {
				delete(merged, k)
			} else {
				merged[k] = e.value
			}
		}
	}
	out := make([]KVPair, 0, len(merged))
	for k, v := range merged {
		out = append(out, KVPair{Key: []byte(k), Value: append([]byte(nil), v...)})
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Key, out[j].Key) < 0 })
	return out, nil
}

// Put writes into the top session, or to base if no session is open.
func (d *Database) Put(key, value []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if top := d.top(); top != nil {
		k := string(key)
		e := entry{value: append([]byte(nil), value...)}
		top.writes[k] = e
		if d.overlay == nil {
			d.overlay = make(map[string]entry)
		}
		d.overlay[k] = e
		return nil
	}
	return d.base.Put(key, value)
}

// Delete tombstones the key in the top session, or deletes from base if none is open.
func (d *Database) Delete(key []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if top := d.top(); top != nil {
		k := string(key)
		e := entry{deleted: true}
		top.writes[k] = e
		if d.overlay == nil {
			d.overlay = make(map[string]entry)
		}
		d.overlay[k] = e
		return nil
	}
	return d.base.Delete(key)
}

// Commit merges the top session into its parent, or flushes to base if it is the only
// open session. Returns false if there is no open session.
func (d *Database) Commit() (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := len(d.sessions)
	if n == 0 {
		return false, nil
	}
	top := d.sessions[n-1]
	d.sessions = d.sessions[:n-1]
	if parent := d.top(); parent != nil {
		for k, e := range top.writes {
			parent.writes[k] = e
		}
		return true, nil
	}
	d.overlay = nil
	// flush to base
	for k, e := range top.writes {
		if e.deleted {
			if err := d.base.Delete([]byte(k)); err != nil {
				return true, err
			}
			continue
		}
		if err := d.base.Put([]byte(k), e.value); err != nil {
			return true, err
		}
	}
	return true, nil
}

// CommitAllAtomic collapses every open session into one deterministic mutation list and
// applies it to the committed engine together with optional marker mutations. Engines that
// implement AtomicKV persist the complete group in one durable batch; other KV
// implementations use a best-effort sequential fallback for test-only compatibility.
// Sessions are removed only after the engine reports success.
func (d *Database) CommitAllAtomic(extra []Mutation) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.applySessionsLocked(len(d.sessions), extra); err != nil {
		return err
	}
	d.sessions = nil
	d.overlay = nil
	return nil
}

// CommitBottomAtomic atomically commits the oldest count open sessions together
// with optional marker mutations to the base engine, keeping newer sessions
// revocable above the advanced committed boundary.
func (d *Database) CommitBottomAtomic(count int, extra []Mutation) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if count <= 0 || count > len(d.sessions) {
		return fmt.Errorf("db: invalid bottom commit count %d (depth=%d)", count, len(d.sessions))
	}
	if err := d.applySessionsLocked(count, extra); err != nil {
		return err
	}
	d.sessions = append([]*session(nil), d.sessions[count:]...)
	d.rebuildOverlayLocked()
	return nil
}

func (d *Database) applySessionsLocked(count int, extra []Mutation) error {
	merged := make(map[string]entry)
	for _, session := range d.sessions[:count] {
		for key, value := range session.writes {
			merged[key] = value
		}
	}
	for _, mutation := range extra {
		key := string(mutation.Key)
		if mutation.Delete {
			merged[key] = entry{deleted: true}
		} else {
			merged[key] = entry{value: append([]byte(nil), mutation.Value...)}
		}
	}
	keys := make([]string, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	mutations := make([]Mutation, 0, len(keys))
	for _, key := range keys {
		value := merged[key]
		mutations = append(mutations, Mutation{Key: []byte(key), Value: append([]byte(nil), value.value...), Delete: value.deleted})
	}
	if atomic, ok := d.base.(AtomicKV); ok {
		return atomic.Apply(mutations)
	}
	for _, mutation := range mutations {
		var err error
		if mutation.Delete {
			err = d.base.Delete(mutation.Key)
		} else {
			err = d.base.Put(mutation.Key, mutation.Value)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Revoke discards the top session (rollback). Returns false if none is open.
func (d *Database) Revoke() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := len(d.sessions)
	if n == 0 {
		return false
	}
	top := d.sessions[n-1]
	d.sessions = d.sessions[:n-1]
	if len(d.sessions) == 0 {
		d.overlay = nil
		return true
	}
	if len(top.writes) > 0 && d.overlay != nil {
		for k := range top.writes {
			found := false
			for i := len(d.sessions) - 1; i >= 0; i-- {
				if e, ok := d.sessions[i].writes[k]; ok {
					d.overlay[k] = e
					found = true
					break
				}
			}
			if !found {
				delete(d.overlay, k)
			}
		}
	}
	return true
}

func (d *Database) rebuildOverlayLocked() {
	if len(d.sessions) == 0 {
		d.overlay = nil
		return
	}
	total := 0
	for _, s := range d.sessions {
		total += len(s.writes)
	}
	if total == 0 {
		d.overlay = nil
		return
	}
	ov := make(map[string]entry, total)
	for _, s := range d.sessions {
		for k, e := range s.writes {
			ov[k] = e
		}
	}
	d.overlay = ov
}

// top returns the innermost session, or nil. Caller holds the lock.
func (d *Database) top() *session {
	if n := len(d.sessions); n > 0 {
		return d.sessions[n-1]
	}
	return nil
}
