// Package checkpoint reads a trusted, offline java-tron parent state. The
// source is never used as a writable Go database and is not a history API.
package checkpoint

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/comparer"
	"github.com/syndtr/goleveldb/leveldb/journal"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"

	"github.com/Redchar1992/go-tron/internal/state"
)

// marketOrderPriceComparer matches java-tron MarketOrderPriceComparatorForLevelDB
// so goleveldb can open a native market_pair_price_to_order LevelDB store read-only.
type marketOrderPriceComparer struct{}

func (marketOrderPriceComparer) Name() string               { return "MarketOrderPriceComparator" }
func (marketOrderPriceComparer) Compare(a, b []byte) int    { return state.MarketComparePriceKey(a, b) }
func (marketOrderPriceComparer) Separator(dst, a, b []byte) []byte { return dst }
func (marketOrderPriceComparer) Successor(dst, b []byte) []byte    { return dst }

var _ comparer.Comparer = marketOrderPriceComparer{}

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

type bytesStorageReader struct {
	*bytes.Reader
}

func (bytesStorageReader) Close() error { return nil }

type sectionStorageReader struct {
	*io.SectionReader
	f *os.File
}

func (s sectionStorageReader) Close() error { return s.f.Close() }

func (f *files) Open(fd storage.FileDesc) (storage.Reader, error) {
	if !storage.FileDescOk(fd) {
		return nil, storage.ErrInvalidFile
	}
	if fd.Type == storage.TypeManifest {
		return f.openManifest(fd)
	}
	if fd.Type == storage.TypeJournal {
		return f.openJournal(fd)
	}
	h, e := f.readFile(fd.String())
	if errors.Is(e, fs.ErrNotExist) && fd.Type == storage.TypeTable {
		return f.readFile(strings.TrimSuffix(fd.String(), ".ldb") + ".sst")
	}
	return h, e
}

func (f *files) openJournal(fd storage.FileDesc) (storage.Reader, error) {
	h, err := f.readFile(fd.String())
	if err != nil {
		return nil, err
	}
	return wrapZeroTrimmedJournal(h)
}

// wrapZeroTrimmedJournal handles C++ LevelDB PosixMmapFile preallocated
// MANIFEST and WAL files, which are sized in 64 KiB chunks with an all-zero
// trailing region after the last committed record. C++ LevelDB's log::Reader
// stops cleanly on zero-filled preallocation, whereas goleveldb's strict
// journal.Reader fails with "zero header".
//
// We only trim when a 0/0/0 header occurs on a complete record boundary AND
// every single byte from that offset through EOF is 0x00. Any non-zero byte
// or malformed header leaves the file untouched so goleveldb reports the
// exact corruption error.
func wrapZeroTrimmedJournal(h *os.File) (storage.Reader, error) {
	trimLen, trimmed, err := findJournalZeroTail(h)
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	if trimmed {
		return sectionStorageReader{
			SectionReader: io.NewSectionReader(h, 0, trimLen),
			f:             h,
		}, nil
	}
	if _, err := h.Seek(0, io.SeekStart); err != nil {
		_ = h.Close()
		return nil, err
	}
	return h, nil
}

func findJournalZeroTail(r io.Reader) (trimLen int64, trimmed bool, err error) {
	const (
		journalBlockSize  = 32768
		journalHeaderSize = 7
	)
	var blk [journalBlockSize]byte
	var blockStart int64
	inFragment := false
	for {
		n, readErr := io.ReadFull(r, blk[:])
		if readErr == io.EOF {
			return 0, false, nil
		}
		if readErr != nil && readErr != io.ErrUnexpectedEOF {
			return 0, false, readErr
		}
		off := 0
		for off+journalHeaderSize <= n {
			crc := binary.LittleEndian.Uint32(blk[off : off+4])
			length := int(binary.LittleEndian.Uint16(blk[off+4 : off+6]))
			typ := blk[off+6]
			if crc == 0 && length == 0 && typ == 0 {
				if inFragment {
					return 0, false, nil
				}
				if !allZero(blk[off:n]) {
					return 0, false, nil
				}
				if readErr == nil {
					ok, zErr := restAllZero(r, blk[:])
					if zErr != nil {
						return 0, false, zErr
					}
					if !ok {
						return 0, false, nil
					}
				}
				return blockStart + int64(off), true, nil
			}
			if typ < 1 || typ > 4 || off+journalHeaderSize+length > n {
				return 0, false, nil
			}
			inFragment = typ == 2 || typ == 3
			off += journalHeaderSize + length
		}
		if readErr == io.ErrUnexpectedEOF {
			return 0, false, nil
		}
		blockStart += int64(n)
	}
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func restAllZero(r io.Reader, scratch []byte) (bool, error) {
	for {
		n, err := r.Read(scratch)
		if n > 0 && !allZero(scratch[:n]) {
			return false, nil
		}
		if err == io.EOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// openManifest bridges two read-only compatibility gaps between C++ LevelDB
// (used by java-tron via leveldbjni) and syndtr/goleveldb:
//
//  1. Preallocated PosixMmapFile zero tails (handled via wrapZeroTrimmedJournal).
//  2. In C++ LevelDB, VersionSet::LogAndApply records the DB's live
//     last_sequence_ on every compaction/flush manifest edit even while newer
//     writes remain unflushed in the active WAL (log_number). C++ LevelDB
//     replays all batches in log_number regardless of manifest last_sequence_,
//     whereas goleveldb's recoverJournalRO rejects any batch with
//     seq < manifest.lastSeq.
//
// When the active WAL is strictly monotonic, passes full CRC checks, starts
// below manifest.lastSeq, and reaches at least manifest.lastSeq, we serve an
// in-memory copy of the exact MANIFEST records with a trailing recSeqNum
// override set to the active WAL's first batch sequence. The on-disk snapshot
// is never modified and goleveldb still validates every MANIFEST/WAL/SST
// checksum under opt.StrictAll.
func (f *files) openManifest(fd storage.FileDesc) (storage.Reader, error) {
	h, err := f.readFile(fd.String())
	if err != nil {
		return nil, err
	}
	mr, err := wrapZeroTrimmedJournal(h)
	if err != nil {
		return nil, err
	}
	rewind := func() (storage.Reader, error) {
		if _, seekErr := mr.Seek(0, io.SeekStart); seekErr != nil {
			_ = mr.Close()
			return nil, seekErr
		}
		return mr, nil
	}

	rawRecords, logNum, prevLogNum, manifestLastSeq, ok := scanManifest(mr)
	if !ok {
		return rewind()
	}

	journals, err := f.List(storage.TypeJournal)
	if err != nil {
		return rewind()
	}
	var active []storage.FileDesc
	for _, j := range journals {
		if j.Num >= logNum || (prevLogNum != 0 && j.Num == prevLogNum) {
			active = append(active, j)
		}
	}
	if len(active) == 0 {
		return rewind()
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Num < active[j].Num })

	haveFirst, firstSeq, lastEnd, ok := f.scanActiveJournalSeqs(active)
	if !ok || !haveFirst || firstSeq >= manifestLastSeq || lastEnd < manifestLastSeq {
		return rewind()
	}

	if err := mr.Close(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	jw := journal.NewWriter(&buf)
	for _, rec := range rawRecords {
		w, err := jw.Next()
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(rec); err != nil {
			return nil, err
		}
	}
	w, err := jw.Next()
	if err != nil {
		return nil, err
	}
	var patch [1 + binary.MaxVarintLen64]byte
	patch[0] = 4 // LevelDB VersionEdit tag kLastSequence (recSeqNum)
	n := binary.PutUvarint(patch[1:], firstSeq)
	if _, err := w.Write(patch[:1+n]); err != nil {
		return nil, err
	}
	if err := jw.Close(); err != nil {
		return nil, err
	}
	return bytesStorageReader{bytes.NewReader(buf.Bytes())}, nil
}

func scanManifest(r io.Reader) (rawRecords [][]byte, logNum, prevLogNum int64, lastSeq uint64, ok bool) {
	jr := journal.NewReader(r, nil, true, true)
	var hasLogNum, hasSeq bool
	for {
		recReader, err := jr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, 0, 0, false
		}
		raw, err := io.ReadAll(recReader)
		if err != nil {
			return nil, 0, 0, 0, false
		}
		rawRecords = append(rawRecords, raw)
		br := bytes.NewReader(raw)
		for br.Len() > 0 {
			tag, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, 0, 0, 0, false
			}
			switch tag {
			case 1: // recComparer
				if !skipManifestBytes(br) {
					return nil, 0, 0, 0, false
				}
			case 2: // recJournalNum
				v, err := binary.ReadUvarint(br)
				if err != nil {
					return nil, 0, 0, 0, false
				}
				logNum = int64(v)
				hasLogNum = true
			case 3: // recNextFileNum
				if _, err := binary.ReadUvarint(br); err != nil {
					return nil, 0, 0, 0, false
				}
			case 4: // recSeqNum
				v, err := binary.ReadUvarint(br)
				if err != nil {
					return nil, 0, 0, 0, false
				}
				lastSeq = v
				hasSeq = true
			case 5: // recCompPtr: level, ikey
				if _, err := binary.ReadUvarint(br); err != nil || !skipManifestBytes(br) {
					return nil, 0, 0, 0, false
				}
			case 6: // recDelTable: level, num
				if _, err := binary.ReadUvarint(br); err != nil {
					return nil, 0, 0, 0, false
				}
				if _, err := binary.ReadUvarint(br); err != nil {
					return nil, 0, 0, 0, false
				}
			case 7: // recAddTable: level, num, size, imin, imax
				for range 3 {
					if _, err := binary.ReadUvarint(br); err != nil {
						return nil, 0, 0, 0, false
					}
				}
				if !skipManifestBytes(br) || !skipManifestBytes(br) {
					return nil, 0, 0, 0, false
				}
			case 9: // recPrevJournalNum
				v, err := binary.ReadUvarint(br)
				if err != nil {
					return nil, 0, 0, 0, false
				}
				prevLogNum = int64(v)
			default:
				return nil, 0, 0, 0, false
			}
		}
	}
	return rawRecords, logNum, prevLogNum, lastSeq, hasLogNum && hasSeq
}

func skipManifestBytes(br *bytes.Reader) bool {
	n, err := binary.ReadUvarint(br)
	if err != nil || n > uint64(br.Len()) {
		return false
	}
	_, err = br.Seek(int64(n), io.SeekCurrent)
	return err == nil
}

func (f *files) scanActiveJournalSeqs(active []storage.FileDesc) (haveFirst bool, firstSeq, lastEnd uint64, ok bool) {
	for _, jfd := range active {
		jf, err := f.openJournal(jfd)
		if err != nil {
			return false, 0, 0, false
		}
		jr := journal.NewReader(jf, nil, true, true)
		var hdr [12]byte
		for {
			r, err := jr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				_ = jf.Close()
				return false, 0, 0, false
			}
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				_ = jf.Close()
				return false, 0, 0, false
			}
			if _, err := io.Copy(io.Discard, r); err != nil {
				_ = jf.Close()
				return false, 0, 0, false
			}
			seq := binary.LittleEndian.Uint64(hdr[0:8])
			cnt := uint64(binary.LittleEndian.Uint32(hdr[8:12]))
			if !haveFirst {
				haveFirst = true
				firstSeq = seq
				lastEnd = seq + cnt
			} else {
				if seq < lastEnd {
					_ = jf.Close()
					return false, 0, 0, false
				}
				lastEnd = seq + cnt
			}
		}
		_ = jf.Close()
	}
	return haveFirst, firstSeq, lastEnd, true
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
	openOpts := &opt.Options{ReadOnly: true, ErrorIfMissing: true, Strict: opt.StrictAll, BlockCacheCapacity: 1 << 20, OpenFilesCacheCapacity: 16}
	if name == "market_pair_price_to_order" {
		openOpts.Comparer = marketOrderPriceComparer{}
	}
	h, e := leveldb.Open(f, openOpts)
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
