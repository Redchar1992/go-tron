// Package checkpoint reads a trusted, offline java-tron parent state. The
// source is never used as a writable Go database and is not a history API.
package checkpoint

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
)

// goleveldb.OpenFile can create LOCK even in ReadOnly mode. Use a genuinely
// read-only file surface: no file creation, recovery, compaction or log writes.
// Source must be an immutable copy, not the database of a running java-tron.
var readOnly = errors.New("checkpoint is read-only")

type files struct {
	root     *os.Root
	mu       sync.Mutex
	locked   bool
	observed map[string]os.FileInfo
}
type unlock func()

func (u unlock) Unlock() { u() }
func (f *files) Lock() (storage.Locker, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locked {
		return nil, storage.ErrLocked
	}
	f.locked = true
	return unlock(func() { f.mu.Lock(); defer f.mu.Unlock(); f.locked = false }), nil
}
func (*files) Log(string)                                      {}
func (*files) SetMeta(storage.FileDesc) error                  { return readOnly }
func (*files) Create(storage.FileDesc) (storage.Writer, error) { return nil, readOnly }
func (*files) Remove(storage.FileDesc) error                   { return readOnly }
func (*files) Rename(storage.FileDesc, storage.FileDesc) error { return readOnly }
func (f *files) Close() error                                  { return f.root.Close() }

var levelFile = regexp.MustCompile(`^(?:MANIFEST-([0-9]+)|([0-9]+)\.(ldb|sst|log|tmp))$`)

func parseFile(name string) (storage.FileDesc, bool) {
	m := levelFile.FindStringSubmatch(name)
	if m == nil {
		return storage.FileDesc{}, false
	}
	num, typ := m[1], storage.TypeManifest
	if num == "" {
		num = m[2]
		switch m[3] {
		case "ldb", "sst":
			typ = storage.TypeTable
		case "log":
			typ = storage.TypeJournal
		case "tmp":
			typ = storage.TypeTemp
		}
	}
	n, e := strconv.ParseInt(num, 10, 64)
	return storage.FileDesc{Type: typ, Num: n}, e == nil
}
func (f *files) GetMeta() (storage.FileDesc, error) {
	h, e := f.readFile("CURRENT")
	if e != nil {
		return storage.FileDesc{}, e
	}
	defer h.Close()
	b, e := io.ReadAll(io.LimitReader(h, 129))
	if e != nil {
		return storage.FileDesc{}, e
	}
	fd, ok := parseFile(strings.TrimSuffix(string(b), "\n"))
	if len(b) > 128 || !ok || fd.Type != storage.TypeManifest || string(b) != fd.String()+"\n" {
		return storage.FileDesc{}, fmt.Errorf("invalid LevelDB CURRENT")
	}
	return fd, nil
}
func (f *files) List(typ storage.FileType) ([]storage.FileDesc, error) {
	entries, e := fs.ReadDir(f.root.FS(), ".")
	if e != nil {
		return nil, e
	}
	var list []storage.FileDesc
	for _, row := range entries {
		if fd, ok := parseFile(row.Name()); ok && !row.IsDir() && fd.Type&typ != 0 {
			list = append(list, fd)
		}
	}
	return list, nil
}
func (f *files) Open(fd storage.FileDesc) (storage.Reader, error) {
	if !storage.FileDescOk(fd) {
		return nil, storage.ErrInvalidFile
	}
	h, e := f.readFile(fd.String())
	if errors.Is(e, fs.ErrNotExist) && fd.Type == storage.TypeTable {
		return f.readFile(strings.TrimSuffix(fd.String(), ".ldb") + ".sst")
	}
	return h, e
}

// Record the identity and generation of the files actually opened, not every
// SST in a multi-terabyte backup. This catches ordinary replacement/append;
// it is not a cryptographic state proof for an untrusted backup operator.
func (f *files) readFile(name string) (*os.File, error) {
	h, e := f.root.Open(name)
	if e != nil {
		return nil, e
	}
	st, e := h.Stat()
	if e != nil {
		_ = h.Close()
		return nil, e
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.observed == nil {
		f.observed = map[string]os.FileInfo{}
	}
	if prior := f.observed[name]; prior != nil && !sameGeneration(prior, st) {
		_ = h.Close()
		return nil, fmt.Errorf("checkpoint file changed: %s", name)
	}
	f.observed[name] = st
	return h, nil
}
func sameGeneration(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
func (f *files) unchanged(root *os.Root) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, old := range f.observed {
		now, e := root.Stat(name)
		if e != nil || !sameGeneration(old, now) {
			return fmt.Errorf("checkpoint file changed: %s", name)
		}
	}
	return nil
}

type table struct {
	h  *leveldb.DB
	fs *files
}
type tables struct {
	root *os.Root
	db   map[string]table
}

func (s *tables) open(name string) (*leveldb.DB, error) {
	if t, ok := s.db[name]; ok {
		return t.h, nil
	}
	dir, e := s.root.OpenRoot(name)
	if e != nil {
		return nil, fmt.Errorf("required java-tron store %q: %w", name, e)
	}
	f := &files{root: dir}
	ready := false
	defer func() {
		if !ready {
			_ = f.Close()
		}
	}()
	// java-tron treats an existing CURRENT without engine.properties as LevelDB.
	marker, e := dir.ReadFile("engine.properties")
	if e != nil && !errors.Is(e, fs.ErrNotExist) {
		return nil, e
	}
	if e == nil {
		found := false
		for _, line := range strings.Split(string(marker), "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && strings.TrimSpace(k) == "ENGINE" {
				if found || strings.TrimSpace(v) != "LEVELDB" {
					return nil, fmt.Errorf("%s: expected LEVELDB, got %q", name, v)
				}
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("%s: missing ENGINE declaration", name)
		}
	}
	h, e := leveldb.Open(f, &opt.Options{ReadOnly: true, ErrorIfMissing: true, Strict: opt.StrictAll, BlockCacheCapacity: 1 << 20, OpenFilesCacheCapacity: 16})
	if e != nil {
		return nil, fmt.Errorf("open LevelDB %s read-only: %w", name, e)
	}
	s.db[name] = table{h, f}
	ready = true
	return h, nil
}
func (s *tables) close() error {
	var e error
	for _, v := range s.db {
		e = errors.Join(e, v.h.Close(), v.fs.Close())
	}
	return errors.Join(e, s.root.Close())
}

func (s *tables) closeTable(name string) {
	if v, ok := s.db[name]; ok {
		_ = v.h.Close()
		_ = v.fs.Close()
		delete(s.db, name)
	}
}
func (s *tables) rejectV2() error {
	entries, e := fs.ReadDir(s.root.FS(), "checkpoint")
	if e != nil && !errors.Is(e, fs.ErrNotExist) {
		return e
	}
	if len(entries) != 0 {
		return fmt.Errorf("unmerged java-tron v2 checkpoint: use a consolidated offline snapshot")
	}
	return nil
}

func (s *tables) consolidated() error {
	if e := s.rejectV2(); e != nil {
		return e
	}
	_, e := s.root.Stat("tmp")
	if errors.Is(e, fs.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	t, e := s.open("tmp")
	if e != nil {
		return e
	}
	it := t.NewIterator(nil, nil)
	defer it.Release()
	if it.First() {
		return fmt.Errorf("unmerged java-tron v1 checkpoint: use a consolidated offline snapshot")
	}
	return it.Error()
}
