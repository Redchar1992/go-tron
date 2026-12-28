package db

import (
	"bytes"
	"fmt"
	"sync"

	"github.com/cockroachdb/pebble"
	"github.com/cockroachdb/pebble/bloom"
)

func defaultPebbleLevels() []pebble.LevelOptions {
	levels := make([]pebble.LevelOptions, 7)
	target := int64(2 << 20)
	for i := range levels {
		levels[i].FilterPolicy = bloom.FilterPolicy(10)
		levels[i].TargetFileSize = target
		if target < 64<<20 {
			target *= 2
		}
	}
	return levels
}

// PebbleKV is the durable committed KV engine used by a running node. Pebble owns its
// internal concurrency; the mutex here only serializes Close against operations so callers get
// a deterministic error instead of a use-after-close race during shutdown.
type PebbleKV struct {
	mu                sync.RWMutex
	store             *pebble.DB
	closed            bool
	hasImportManifest bool
}

var _ KV = (*PebbleKV)(nil)

// PebbleOptions configures runtime Pebble resources for production ledgers.
type PebbleOptions struct {
	CacheMB      int
	MaxOpenFiles int
}

// OpenPebble opens (or creates) a Pebble database at dir. Writes use pebble.Sync so a successful
// Put/Delete is durable before the revoking database reports a committed session.
func OpenPebble(dir string) (*PebbleKV, error) {
	return OpenPebbleWithOptions(dir, PebbleOptions{})
}

// OpenPebbleWithOptions opens (or creates) a Pebble database at dir with tuned
// block cache and file descriptor limits.
func OpenPebbleWithOptions(dir string, cfg PebbleOptions) (*PebbleKV, error) {
	if dir == "" {
		return nil, fmt.Errorf("db: pebble directory is empty")
	}
	opts := &pebble.Options{
		Levels: defaultPebbleLevels(),
	}
	if cfg.CacheMB > 0 {
		cache := pebble.NewCache(int64(cfg.CacheMB) << 20)
		opts.Cache = cache
		defer cache.Unref()
	}
	if cfg.CacheMB >= 256 {
		opts.MemTableSize = 64 << 20
		opts.MemTableStopWritesThreshold = 4
		opts.L0CompactionThreshold = 8
		opts.L0StopWritesThreshold = 20
		opts.MaxConcurrentCompactions = func() int { return 2 }
	}
	if cfg.MaxOpenFiles > 0 {
		opts.MaxOpenFiles = cfg.MaxOpenFiles
	}
	store, err := pebble.Open(dir, opts)
	if err != nil {
		return nil, fmt.Errorf("db: open pebble %q: %w", dir, err)
	}
	kv := &PebbleKV{store: store}
	if _, closer, err := store.Get([]byte("meta/chain/import-manifest")); err == nil {
		_ = closer.Close()
		kv.hasImportManifest = true
	}
	return kv, nil
}

// Materialized reports whether this Pebble database was produced by a full
// snapshot import that merged external split tables (such as account-asset)
// into their primary logical records.
func (d *PebbleKV) Materialized(prefix []byte) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || !d.hasImportManifest {
		return false
	}
	return bytes.HasPrefix(prefix, []byte("account-asset/"))
}

// OpenPebbleBulk opens a Pebble database tuned for cold, one-shot staging
// imports (larger memtables, parallel compactions, no per-batch WAL sync).
// Callers MUST call Flush and Close before publishing the staging directory.
func OpenPebbleBulk(dir string) (*PebbleKV, error) {
	if dir == "" {
		return nil, fmt.Errorf("db: pebble directory is empty")
	}
	opts := &pebble.Options{
		DisableWAL:                  true,
		MemTableSize:                64 << 20,
		MemTableStopWritesThreshold: 4,
		L0CompactionThreshold:       12,
		L0StopWritesThreshold:       24,
		MaxConcurrentCompactions:    func() int { return 4 },
		Levels:                      defaultPebbleLevels(),
	}
	store, err := pebble.Open(dir, opts)
	if err != nil {
		return nil, fmt.Errorf("db: open pebble bulk %q: %w", dir, err)
	}
	return &PebbleKV{store: store}, nil
}

// ApplyNoSync commits a mutation batch without fsyncing the WAL. Intended only
// for cold staging imports opened with OpenPebbleBulk that flush before publish.
func (d *PebbleKV) ApplyNoSync(mutations []Mutation) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return ErrClosed
	}
	batch := d.store.NewBatch()
	defer batch.Close()
	for _, mutation := range mutations {
		var err error
		if mutation.Delete {
			err = batch.Delete(mutation.Key, nil)
		} else {
			err = batch.Set(mutation.Key, mutation.Value, nil)
		}
		if err != nil {
			return err
		}
	}
	return batch.Commit(pebble.NoSync)
}

// Flush synchronously flushes all active memtables to durable SST files.
func (d *PebbleKV) Flush() error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return ErrClosed
	}
	return d.store.Flush()
}

// Open selects the configured committed engine. "memory" is useful for diagnostics and tests;
// "pebble" is the production default. Other engine names fail closed until their exact
// java-tron-compatible adapters are implemented.
func Open(dir, engine string) (KV, error) {
	return OpenWithOptions(dir, engine, PebbleOptions{})
}

// OpenWithOptions opens the configured committed engine with optional Pebble tuning.
func OpenWithOptions(dir, engine string, cfg PebbleOptions) (KV, error) {
	switch engine {
	case "", "pebble":
		return OpenPebbleWithOptions(dir, cfg)
	case "memory", "mem":
		return NewMemKV(), nil
	default:
		return nil, fmt.Errorf("db: unsupported storage engine %q", engine)
	}
}

func (d *PebbleKV) Get(key []byte) ([]byte, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return nil, ErrClosed
	}
	value, closer, err := d.store.Get(key)
	if err != nil {
		if err == pebble.ErrNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer closer.Close()
	return append([]byte(nil), value...), nil
}

func (d *PebbleKV) Has(key []byte) (bool, error) {
	_, err := d.Get(key)
	if err == nil {
		return true, nil
	}
	if err == ErrNotFound {
		return false, nil
	}
	return false, err
}

func (d *PebbleKV) Put(key, value []byte) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return ErrClosed
	}
	return d.store.Set(key, value, pebble.Sync)
}

// Apply commits a mutation group with one Pebble sync. State writes and a canonical-head
// marker supplied by the node therefore share the same durable batch boundary.
func (d *PebbleKV) Apply(mutations []Mutation) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return ErrClosed
	}
	batch := d.store.NewBatch()
	defer batch.Close()
	for _, mutation := range mutations {
		var err error
		if mutation.Delete {
			err = batch.Delete(mutation.Key, nil)
		} else {
			err = batch.Set(mutation.Key, mutation.Value, nil)
		}
		if err != nil {
			return err
		}
	}
	return batch.Commit(pebble.Sync)
}

func (d *PebbleKV) Delete(key []byte) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return ErrClosed
	}
	return d.store.Delete(key, pebble.Sync)
}

func (d *PebbleKV) Scan(prefix []byte) ([]KVPair, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return nil, ErrClosed
	}
	iter, err := d.store.NewIter(nil)
	if err != nil {
		return nil, err
	}
	defer iter.Close()

	var output []KVPair
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		if !bytes.HasPrefix(iter.Key(), prefix) {
			break
		}
		output = append(output, KVPair{
			Key:   append([]byte(nil), iter.Key()...),
			Value: append([]byte(nil), iter.Value()...),
		})
	}
	if err := iter.Error(); err != nil {
		return nil, err
	}
	return output, nil
}

func (d *PebbleKV) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	return d.store.Close()
}
