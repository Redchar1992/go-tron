package checkpoint

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/syndtr/goleveldb/leveldb/util"
)

// Read sets contain native java-tron bytes, not a Go balance map or target
// receipt. null means an observed missing record. An omitted key is UNKNOWN.
const readSetLimit = 64 << 20
const readSetSuffix = ".readset.json.gz"

type rawRow struct {
	Key   []byte `json:"key"`
	Value []byte `json:"value"`
}
type readSet struct {
	WitnessRange *witnessRange       `json:"completeWitnessRange,omitempty"`
	Version      int                 `json:"version"`
	Anchor       Anchor              `json:"stateTip"`
	Points       map[string][]byte   `json:"points"`
	AssetRanges  map[string][]rawRow `json:"completeAccountAssetPrefixes"`
}

func newReadSet(a Anchor) *readSet {
	return &readSet{Version: 1, Anchor: a, Points: map[string][]byte{}, AssetRanges: map[string][]rawRow{}}
}
func rawKey(table string, k []byte) string { return table + ":" + hex.EncodeToString(k) }
func (r *readSet) point(key string) ([]byte, error) {
	b, ok := r.Points[key]
	if !ok {
		return nil, fmt.Errorf("unknown checkpoint point %s (not an observed absence)", key)
	}
	if b == nil {
		return nil, db.ErrNotFound
	}
	return bytes.Clone(b), nil
}
func openReadSet(path string, a Anchor) (*Snapshot, error) {
	name := filepath.Base(path)
	if !strings.HasSuffix(name, readSetSuffix) {
		return nil, errors.New("checkpoint file must be named <SHA-256>" + readSetSuffix)
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	z, e := gzip.NewReader(f)
	if e != nil {
		return nil, e
	}
	defer z.Close()
	raw, e := io.ReadAll(io.LimitReader(z, readSetLimit+1))
	if e != nil {
		return nil, e
	}
	if len(raw) > readSetLimit || fmt.Sprintf("%x%s", sha256.Sum256(raw), readSetSuffix) != name {
		return nil, errors.New("oversized or digest-mismatched checkpoint read set")
	}
	var data readSet
	if e = json.Unmarshal(raw, &data); e != nil {
		return nil, e
	}
	if data.Version != 1 || data.Anchor != a || data.Points == nil || data.AssetRanges == nil {
		return nil, errors.New("incomplete or foreign checkpoint read set")
	}
	s := &Snapshot{anchor: a, path: path, data: &data, portable: true}
	if e = s.checkAnchor(); e != nil {
		return nil, e
	}
	return s, nil
}
func (s *Snapshot) assetRows(addr []byte) ([]rawRow, error) {
	id := hex.EncodeToString(addr)
	if s.portable {
		rows, ok := s.data.AssetRanges[id]
		if !ok || rows == nil {
			return nil, fmt.Errorf("unknown account-asset prefix %s", id)
		}
		return rows, nil
	}
	if r, ok := s.data.AssetRanges[id]; ok {
		return r, nil
	}
	t, e := s.t.open("account-asset")
	if e != nil {
		return nil, e
	}
	it := t.NewIterator(util.BytesPrefix(addr), nil)
	defer it.Release()
	rows := []rawRow{}
	for it.Next() {
		if len(rows) >= 100000 || len(it.Key()) > len(addr)+256 || len(it.Value()) != 8 {
			return nil, errors.New("invalid or excessive asset range")
		}
		rows = append(rows, rawRow{bytes.Clone(it.Key()), bytes.Clone(it.Value())})
	}
	if e = it.Error(); e != nil {
		return nil, e
	}
	s.data.AssetRanges[id] = rows
	return rows, nil
}

// Inventory describes a verified source, not a proof of its provenance. For
// LevelDB the digest covers just the rows read by the probe, never the full DB.
type Inventory struct {
	Tip            Anchor `json:"stateTip"`
	Format         string `json:"format"`
	Points         int    `json:"points"`
	Witnesses      int    `json:"witnesses"`
	ObservedSHA256 string `json:"observedSHA256"`
	ReadSetSHA256  string `json:"readSetSHA256,omitempty"`
}

func (s *Snapshot) Inventory() (*Inventory, error) {
	if !s.witnessesScanned {
		return nil, errors.New("inventory requires a complete witness scan")
	}
	raw, err := s.verifiedBytes()
	if err != nil {
		return nil, err
	}
	i := &Inventory{Tip: s.anchor, Format: "leveldb", Points: len(s.data.Points),
		Witnesses: s.data.WitnessRange.Count, ObservedSHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
	if s.portable {
		i.Format = "readset"
		// openReadSet already checked the digest of the uncompressed input.
		i.ReadSetSHA256 = strings.TrimSuffix(filepath.Base(s.path), readSetSuffix)
	}
	return i, nil
}

func (s *Snapshot) verifiedBytes() ([]byte, error) {
	if e := s.Verify(); e != nil {
		return nil, e
	}
	raw, e := json.Marshal(s.data)
	if e != nil {
		return nil, e
	}
	if len(raw) > readSetLimit {
		return nil, errors.New("checkpoint read set exceeds portable limit")
	}
	return raw, nil
}

// Export writes only the observed native reads. Publish a fully closed file
// atomically without replacing an existing artifact with the same name.
func (s *Snapshot) Export(dir string) (string, error) {
	if e := ValidateExport(dir, s.path); e != nil {
		return "", e
	}
	raw, e := s.verifiedBytes()
	if e != nil {
		return "", e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return "", e
	}
	path := filepath.Join(dir, fmt.Sprintf("%x%s", sha256.Sum256(raw), readSetSuffix))
	temp, e := os.CreateTemp(dir, ".readset-*")
	if e != nil {
		return "", e
	}
	defer os.Remove(temp.Name())
	z := gzip.NewWriter(temp)
	_, we := z.Write(raw)
	if e = errors.Join(we, z.Close(), temp.Close()); e != nil {
		return "", e
	}
	if e = os.Link(temp.Name(), path); e != nil {
		if !errors.Is(e, os.ErrExist) {
			return "", e
		}
		if _, e = openReadSet(path, s.anchor); e != nil {
			return "", e
		}
	}
	return path, nil
}
