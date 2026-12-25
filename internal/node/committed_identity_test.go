package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

type committedImage112 struct {
	store  *db.MemKV
	blocks []*core.Block
	ids    [][32]byte
	rows   [][][]byte
}

func nativeBytes112(t *testing.T, msg proto.Message) []byte {
	t.Helper()
	got, err := (proto.MarshalOptions{Deterministic: true}).Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Build the full-transaction leaf/root and the height-prefixed native ID
// directly, independently of validateBlock, block.ID and actuator.TxID.
func nativeBlock112(t *testing.T, height int64, parent []byte, txs []*core.Transaction) (*core.Block, [32]byte) {
	t.Helper()
	var root [32]byte
	leaves := make([][32]byte, len(txs))
	for i, tx := range txs {
		leaves[i] = sha256.Sum256(nativeBytes112(t, tx))
	}
	for len(leaves) > 1 {
		next := make([][32]byte, 0, (len(leaves)+1)/2)
		for i := 0; i < len(leaves); i += 2 {
			if i+1 == len(leaves) {
				next = append(next, leaves[i])
				continue
			}
			var pair [64]byte
			copy(pair[:32], leaves[i][:])
			copy(pair[32:], leaves[i+1][:])
			next = append(next, sha256.Sum256(pair[:]))
		}
		leaves = next
	}
	if len(leaves) == 1 {
		root = leaves[0]
	}
	raw := &core.BlockHeaderRaw{Number: height, ParentHash: bytes.Clone(parent),
		Timestamp: 1000 + 3000*height, TxTrieRoot: root[:]}
	id := sha256.Sum256(nativeBytes112(t, raw))
	binary.BigEndian.PutUint64(id[:8], uint64(height))
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: raw}, Transactions: txs}, id
}

func indexKey112(t *testing.T, tx *core.Transaction) []byte {
	t.Helper()
	var wire []byte
	if raw := tx.GetRawData(); raw != nil {
		wire = nativeBytes112(t, raw)
	}
	// The test deliberately populates even the empty-wire hash for a
	// missing object to isolate the existing indexed-read behavior.
	id := sha256.Sum256(wire)
	return append([]byte("txi/"), id[:]...)
}

func image112(t *testing.T, indexed bool, txsets ...[]*core.Transaction) committedImage112 {
	t.Helper()
	f := committedImage112{store: db.NewMemKV(), rows: make([][][]byte, len(txsets))}
	put := func(k, v []byte) {
		t.Helper()
		if err := f.store.Put(k, v); err != nil {
			t.Fatal(err)
		}
	}
	var parent []byte
	for height, txs := range txsets {
		b, id := nativeBlock112(t, int64(height), parent, txs)
		f.blocks = append(f.blocks, b)
		f.ids = append(f.ids, id)
		parent = id[:]
		encoded := nativeBytes112(t, b)
		put(append([]byte("meta/chain/blocks/"), id[:]...), encoded)
		if height == 0 {
			put([]byte("meta/chain/root"), encoded)
		}
		if height == len(txsets)-1 {
			put([]byte("meta/chain/head"), encoded)
			put([]byte("p/LATEST_BLOCK_HEADER_TIMESTAMP"), binary.BigEndian.AppendUint64(nil, uint64(b.BlockHeader.RawData.Timestamp)))
			if indexed {
				put([]byte(localTxIndexTip), id[:])
			}
		}
		if indexed {
			for _, tx := range txs {
				key := indexKey112(t, tx)
				f.rows[height] = append(f.rows[height], key)
				put(key, binary.BigEndian.AppendUint64(nil, uint64(height)))
			}
		}
	}
	return f
}

func localTx112(tag byte) *core.Transaction {
	return &core.Transaction{RawData: &core.TransactionRaw{Data: []byte{tag}, Timestamp: 9},
		Ret: []*core.Transaction_Result{{Fee: int64(tag)}}}
}

func chainTxs112() [][]*core.Transaction {
	return [][]*core.Transaction{nil,
		{localTx112(11), localTx112(12)},
		{localTx112(21), localTx112(22)},
	}
}

type auditedMemKV112 struct {
	db.KV
	txiReads []string
	writes   int
}

func (s *auditedMemKV112) Get(key []byte) ([]byte, error) {
	if bytes.HasPrefix(key, []byte("txi/")) {
		s.txiReads = append(s.txiReads, string(key))
	}
	return s.KV.Get(key)
}

func (s *auditedMemKV112) Put(_, _ []byte) error       { return s.mutation() }
func (s *auditedMemKV112) Delete(_ []byte) error       { return s.mutation() }
func (s *auditedMemKV112) Apply(_ []db.Mutation) error { return s.mutation() }

func (s *auditedMemKV112) mutation() error {
	s.writes++
	return errors.New("checkpoint audit attempted to write")
}

func (f committedImage112) audit(t *testing.T) *auditedMemKV112 {
	t.Helper()
	before, err := f.store.Scan(nil)
	if err != nil {
		t.Fatal(err)
	}
	input := make([][]byte, len(f.blocks))
	for i, b := range f.blocks {
		input[i] = nativeBytes112(t, b)
	}
	s := &auditedMemKV112{KV: f.store}
	t.Cleanup(func() {
		after, err := f.store.Scan(nil)
		if err != nil || s.writes != 0 || !reflect.DeepEqual(before, after) {
			t.Fatalf("checkpoint changed during read: writes=%d err=%v", s.writes, err)
		}
		for i, b := range f.blocks {
			if !bytes.Equal(nativeBytes112(t, b), input[i]) {
				t.Fatalf("input block at height %d changed", i)
			}
		}
		t.Logf("KV snapshot equal (%d rows, including tip and clock), input bytes unchanged, writes=%d", len(before), s.writes)
	})
	return s
}

func requireIndexReads112(t *testing.T, s *auditedMemKV112, keys ...[]byte) {
	t.Helper()
	if len(s.txiReads) != len(keys) {
		t.Fatalf("expected %d index reads, got %d", len(keys), len(s.txiReads))
	}
	for i, key := range keys {
		if s.txiReads[i] != string(key) {
			t.Fatalf("index read %d hit a different key", i+1)
		}
	}
}

func requireBoundary112(t *testing.T, f committedImage112, base *committedBoundary, indexed bool) {
	t.Helper()
	h := len(f.blocks) - 1
	if base == nil || base.indexed != indexed || !bytes.Equal(base.rootID, f.ids[0][:]) ||
		!bytes.Equal(base.headID, f.ids[h][:]) || !proto.Equal(base.root, f.blocks[0]) || !proto.Equal(base.head, f.blocks[h]) {
		t.Fatal("boundary differs from independent image")
	}
}

func requireCanonical112(t *testing.T, f committedImage112, bodies []*core.Block, available bool) {
	t.Helper()
	if !available || len(bodies)+1 != len(f.blocks) {
		t.Fatal("retained chain is incomplete")
	}
	for i, b := range bodies {
		if !proto.Equal(b, f.blocks[i+1]) {
			t.Fatalf("retained height %d differs from independent image", i+1)
		}
	}
}

func healthyBoundary112(t *testing.T, f committedImage112) {
	t.Helper()
	s := f.audit(t)
	base, err := loadCommittedBoundary(s)
	if err != nil {
		t.Fatal(err)
	}
	requireBoundary112(t, f, base, true)
	bodies, available, err := loadCanonicalBlocks(s, base)
	if err != nil {
		t.Fatal(err)
	}
	requireCanonical112(t, f, bodies, available)
	reads := append(append([][]byte(nil), f.rows[2]...), f.rows[1]...)
	requireIndexReads112(t, s, reads...)
	t.Logf("valid height 2 boundary and height 1 ancestor accepted; each of %d index rows read once", len(reads))
}

func TestCommittedIdentityReadPaths112(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		healthyBoundary112(t, image112(t, true, chainTxs112()...))
	})
	for _, c := range []struct {
		role   string
		height int
	}{
		{"head", 2}, {"ancestor", 1},
	} {
		t.Run("present-empty-"+c.role, func(t *testing.T) {
			txsets := chainTxs112()
			txsets[c.height][1].RawData = &core.TransactionRaw{}
			f := image112(t, true, txsets...)
			var decoded core.Transaction
			if err := proto.Unmarshal(nativeBytes112(t, txsets[c.height][1]), &decoded); err != nil || decoded.RawData == nil {
				t.Fatal("fixture must encode a present empty raw_data object")
			}
			healthyBoundary112(t, f)
			t.Logf("%s tx 1 accepted a present empty raw_data object", c.role)
		})
		t.Run("missing-"+c.role, func(t *testing.T) {
			txsets := chainTxs112()
			txsets[c.height][1].RawData = nil
			f := image112(t, true, txsets...)
			var decoded core.Transaction
			if err := proto.Unmarshal(nativeBytes112(t, txsets[c.height][1]), &decoded); err != nil || decoded.RawData != nil {
				t.Fatal("fixture must omit raw_data")
			}
			alias := f.rows[c.height][1]
			empty := sha256.Sum256(nil)
			row, err := f.store.Get(alias)
			if !bytes.Equal(alias[4:], empty[:]) || err != nil || len(row) != 8 || binary.BigEndian.Uint64(row) != uint64(c.height) {
				t.Fatal("fixture must include the old SHA-256(empty) index alias at the correct height")
			}
			t.Logf("synthetic role=%s height=%d tx=1 raw_data absent; root=%x id=%x parent=%x tip=%x clock=%d alias-height=%d",
				c.role, c.height, f.blocks[c.height].BlockHeader.RawData.TxTrieRoot, f.ids[c.height],
				f.blocks[c.height].BlockHeader.RawData.ParentHash, f.ids[2], f.blocks[2].BlockHeader.RawData.Timestamp, c.height)

			s := f.audit(t)
			base, err := loadCommittedBoundary(s)
			wantReads := f.rows[2][:1]
			if c.role == "head" {
				if err == nil {
					requireBoundary112(t, f, base, true)
					requireIndexReads112(t, s, f.rows[2]...)
					t.Log("G112_BASELINE_ACCEPTED head: indexed boundary accepted an omitted raw_data and read its empty-wire hash row")
				} else if base != nil {
					t.Fatal("failed boundary must not return a base")
				}
			} else {
				if err != nil {
					t.Fatalf("valid head should load before testing its malformed ancestor: %v", err)
				}
				requireBoundary112(t, f, base, true)
				requireIndexReads112(t, s, f.rows[2]...)
				var bodies []*core.Block
				var available bool
				bodies, available, err = loadCanonicalBlocks(s, base)
				requireBoundary112(t, f, base, true)
				wantReads = append(append([][]byte(nil), f.rows[2]...), f.rows[1][0])
				if err == nil {
					requireCanonical112(t, f, bodies, available)
					requireIndexReads112(t, s, append(append([][]byte(nil), f.rows[2]...), f.rows[1]...)...)
					t.Log("G112_BASELINE_ACCEPTED ancestor: canonical read returned the malformed retained ancestor and read its empty-wire hash row")
				} else if bodies != nil || !available {
					t.Fatal("failed retained-chain read must return no bodies and retain the availability signal")
				}
			}
			want := fmt.Sprintf("node: committed %s %x height %d tx 1: transaction raw_data is missing",
				c.role, f.ids[c.height], c.height)
			if !errors.Is(err, txidentity.ErrMissingRawData) || err.Error() != want {
				t.Fatalf("expected the raw-data failure at the selected row, got %v", err)
			}
			requireIndexReads112(t, s, wantReads...)
			t.Logf("rejected before reading malformed transaction's row: %v", err)
			healthyBoundary112(t, image112(t, true, chainTxs112()...))
		})
	}
}
