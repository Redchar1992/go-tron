package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Frozen synthetic expectations from clockG115.vectors. Native bytes, roots,
// IDs, parent links and rows are reconstructed below, not loaded from these IDs.
type committedTimeVector115 struct {
	name     string
	times    [4]int64
	ids      [4]string
	badChild int // zero means all edges increase
}

var committedTimeRoots115 = [4]string{
	"0000000000000000000000000000000000000000000000000000000000000000",
	"279a3d17b4b8df0247dca252dc7337bbf8efe3734757f8e5d33f5ad2a0265dff",
	"c2bbcd4e93c6f67c4a64b3c46bf89f3091fd9fdf8b84da045701a2e013b80e41",
	"12bbf1fb479c5f50f59a89263d7075c4d03b35cd519b7aaa91aec0d03e44d54d",
}
var committedTimeTags115 = [4][]byte{nil, {11, 12}, {21, 22}, {31, 32}}

var committedTimeVectors115 = [...]committedTimeVector115{
	{
		name: "increasing", times: [4]int64{1000, 4000, 7000, 10000},
		ids: [4]string{
			"0000000000000000deddcae61cfa71c7e01627033c5cb462f5775d0d1b725ecc",
			"00000000000000019541b2a93a2237ac91945409a882ae363127b139cdba4361",
			"0000000000000002271d6ef21c5925444694b66f41211e949525c698494ac933",
			"0000000000000003c7a6565577c050e71b0491e836110396a2e0723c3925c007",
		},
	},
	{
		name: "gap", times: [4]int64{1000, 4000, 12000, 13000},
		ids: [4]string{
			"0000000000000000deddcae61cfa71c7e01627033c5cb462f5775d0d1b725ecc",
			"00000000000000019541b2a93a2237ac91945409a882ae363127b139cdba4361",
			"0000000000000002bb55bfdaa063d41d58f20a5e3641837875b2a81498233391",
			"00000000000000034c11b274924e482ed54de5dfabf2c758a9583aea7b36f35b",
		},
	},
	{
		name: "equal-root-edge", times: [4]int64{1000, 1000, 7000, 10000},
		ids: [4]string{
			"0000000000000000deddcae61cfa71c7e01627033c5cb462f5775d0d1b725ecc",
			"00000000000000012ca963aaa5d9eb09329bd4798b05940e7bb6a546c2a56d96",
			"0000000000000002a864ac9ac75712563bb2f98007822e85b70eba8e5eecbc66",
			"00000000000000036780590a40ccfc7d20ae9aae3736a7fe89bc7b90dd811917",
		},
		badChild: 1,
	},
	{
		name: "reverse-ancestor", times: [4]int64{1000, 4000, 3999, 10000},
		ids: [4]string{
			"0000000000000000deddcae61cfa71c7e01627033c5cb462f5775d0d1b725ecc",
			"00000000000000019541b2a93a2237ac91945409a882ae363127b139cdba4361",
			"0000000000000002d5cebb1547e35567bfc3f0f7d640a38c1a8b2f73a79d713d",
			"000000000000000347e67c1a20286fec1522a3b8303dae22266c78795f0a7ce5",
		},
		badChild: 2,
	},
	{
		name: "equal-tip", times: [4]int64{1000, 4000, 7000, 7000},
		ids: [4]string{
			"0000000000000000deddcae61cfa71c7e01627033c5cb462f5775d0d1b725ecc",
			"00000000000000019541b2a93a2237ac91945409a882ae363127b139cdba4361",
			"0000000000000002271d6ef21c5925444694b66f41211e949525c698494ac933",
			"000000000000000321c871c46c34790158cdfe8a2088f65288280be918ece177",
		},
		badChild: 3,
	},
	{
		name: "reverse-tip", times: [4]int64{1000, 4000, 7000, 6999},
		ids: [4]string{
			"0000000000000000deddcae61cfa71c7e01627033c5cb462f5775d0d1b725ecc",
			"00000000000000019541b2a93a2237ac91945409a882ae363127b139cdba4361",
			"0000000000000002271d6ef21c5925444694b66f41211e949525c698494ac933",
			"0000000000000003a6061be5dec3473c8620931f3b92525f73d7b45e81c26b12",
		},
		badChild: 3,
	},
}

const clockKey115 = "p/LATEST_BLOCK_HEADER_TIMESTAMP"

func committedTimeImage115(t *testing.T, v committedTimeVector115) committedImage112 {
	t.Helper()
	f := committedImage112{store: db.NewMemKV(), rows: make([][][]byte, len(v.times))}
	put := func(key, value []byte) {
		t.Helper()
		if err := f.store.Put(key, value); err != nil {
			t.Fatal(err)
		}
	}
	var parent []byte
	for height, ms := range v.times {
		var txs []*core.Transaction
		var root [32]byte
		if tags := committedTimeTags115[height]; len(tags) != 0 {
			// These fixtures have exactly two transactions per non-genesis
			// block: hash the ordered full-transaction leaves, not their IDs.
			txs = []*core.Transaction{localTx112(tags[0]), localTx112(tags[1])}
			var pair [64]byte
			for i, tx := range txs {
				if !bytes.Equal(tx.GetRawData().GetData(), []byte{tags[i]}) {
					t.Fatalf("height %d tx %d has wrong synthetic data", height, i)
				}
				leaf := sha256.Sum256(nativeBytes112(t, tx))
				copy(pair[i*32:(i+1)*32], leaf[:])
			}
			root = sha256.Sum256(pair[:])
		}
		raw := &core.BlockHeaderRaw{
			Number: int64(height), Timestamp: ms,
			ParentHash: bytes.Clone(parent), TxTrieRoot: root[:],
		}
		b := &core.Block{BlockHeader: &core.BlockHeader{RawData: raw}, Transactions: txs}
		id := sha256.Sum256(nativeBytes112(t, raw))
		binary.BigEndian.PutUint64(id[:8], uint64(height))
		var wantParent string
		if height > 0 {
			wantParent = v.ids[height-1]
		}
		if raw.GetNumber() != int64(height) || raw.GetTimestamp() != v.times[height] ||
			hex.EncodeToString(raw.GetTxTrieRoot()) != committedTimeRoots115[height] ||
			hex.EncodeToString(id[:]) != v.ids[height] ||
			hex.EncodeToString(raw.GetParentHash()) != wantParent {
			t.Fatalf("%s height %d differs from frozen vector: timestamp=%d root=%x id=%x parent=%x",
				v.name, raw.GetNumber(), raw.GetTimestamp(), raw.GetTxTrieRoot(), id, raw.GetParentHash())
		}
		f.blocks = append(f.blocks, b)
		f.ids = append(f.ids, id)
		parent = id[:]

		wire := nativeBytes112(t, b)
		put(storedBlockKey(id[:]), wire)
		if height == 0 {
			put(chainRootKey, wire)
		}
		if height == len(v.times)-1 {
			put(chainHeadKey, wire)
			put([]byte(localTxIndexTip), id[:])
			put([]byte(clockKey115), binary.BigEndian.AppendUint64(nil, uint64(ms)))
		}
		for _, tx := range txs {
			key := indexKey112(t, tx)
			f.rows[height] = append(f.rows[height], key)
			put(key, binary.BigEndian.AppendUint64(nil, uint64(height)))
		}
		t.Logf("vector=%s height=%d timestamp_ms=%d root=%x id=%x parent=%x tags=%v",
			v.name, height, ms, root, id, raw.GetParentHash(), committedTimeTags115[height])
	}
	tip, tipErr := f.store.Get([]byte(localTxIndexTip))
	clock, clockErr := f.store.Get([]byte(clockKey115))
	if tipErr != nil || clockErr != nil || hex.EncodeToString(tip) != v.ids[3] ||
		len(clock) != 8 || binary.BigEndian.Uint64(clock) != uint64(v.times[3]) {
		t.Fatal("fixture coverage tip or persisted clock differs from the frozen vector")
	}
	kvs, err := f.store.Scan(nil)
	if err != nil || len(kvs) != 14 {
		t.Fatalf("expected 14 fixture rows, got %d: %v", len(kvs), err)
	}
	for height, keys := range f.rows {
		for _, key := range keys {
			value, err := f.store.Get(key)
			if err != nil || len(value) != 8 || binary.BigEndian.Uint64(value) != uint64(height) {
				t.Fatalf("fixture index row does not cover height %d", height)
			}
		}
	}
	t.Logf("vector=%s indexed tip=%x clock_ms=%d keys=%d", v.name, tip, v.times[3], len(kvs))
	return f
}

type committedTimeRead115 struct {
	stage    string
	complete bool
	err      error
}

func observeCommittedTime115(t *testing.T, label string, f committedImage112) committedTimeRead115 {
	t.Helper()
	s := f.audit(t)
	base, err := loadCommittedBoundary(s)
	indexed := base != nil && base.indexed
	t.Logf("%s stage=boundary base=%t indexed=%t index_reads=%d err=%v", label, base != nil, indexed, len(s.txiReads), err)
	if err != nil {
		if base != nil {
			t.Error("boundary error returned a partial base")
		}
		return committedTimeRead115{stage: "boundary", err: err}
	}
	if !indexed {
		t.Error("no indexed boundary: absent or legacy data is not a timestamp rejection")
		return committedTimeRead115{stage: "boundary"}
	}
	requireBoundary112(t, f, base, true)
	requireIndexReads112(t, s, f.rows[3]...)
	bodies, available, err := loadCanonicalBlocks(s, base)
	t.Logf("%s stage=canonical available=%t suffix_bodies=%d nil_bodies=%t index_reads=%d err=%v",
		label, available, len(bodies), bodies == nil, len(s.txiReads), err)
	if err != nil {
		if bodies != nil {
			t.Error("canonical error returned a partial suffix")
		}
		return committedTimeRead115{stage: "canonical", err: err}
	}
	if !available {
		t.Error("unavailable retained history is not a timestamp rejection")
		return committedTimeRead115{stage: "canonical"}
	}
	requireCanonical112(t, f, bodies, available)
	wantReads := append(append(append([][]byte(nil), f.rows[3]...), f.rows[2]...), f.rows[1]...)
	requireIndexReads112(t, s, wantReads...)
	return committedTimeRead115{stage: "canonical", complete: true}
}

func TestCommittedTimeOrder115(t *testing.T) {
	original := committedTimeImage115(t, committedTimeVectors115[0])
	for _, v := range committedTimeVectors115 {
		t.Run(v.name, func(t *testing.T) {
			f := original
			if v.name != "increasing" {
				f = committedTimeImage115(t, v)
			}
			for height := 1; height < len(f.blocks); height++ {
				err := (consensus.Rules{}).ValidateChild(f.blocks[height-1], f.blocks[height], time.Time{})
				if (height == v.badChild && !errors.Is(err, consensus.ErrTimestampInvalid)) || (height != v.badChild && err != nil) {
					t.Fatalf("vector disagrees with default child validation at %d->%d: %v", height-1, height, err)
				}
				t.Logf("stage=child-rule edge=%d->%d parent_ms=%d child_ms=%d timestamp_invalid=%t err=%v",
					height-1, height, v.times[height-1], v.times[height], errors.Is(err, consensus.ErrTimestampInvalid), err)
			}
			got := observeCommittedTime115(t, "candidate", f)
			if v.badChild == 0 {
				if !got.complete || got.err != nil {
					t.Fatalf("increasing indexed history must be available: stage=%s err=%v", got.stage, got.err)
				}
				return
			}
			// Reuse the untouched original checkpoint on every negative,
			// even if the candidate read wrongly handed out all three bodies.
			restored := observeCommittedTime115(t, "restored-original", original)
			if !restored.complete || restored.err != nil {
				t.Fatalf("original checkpoint did not recover: stage=%s err=%v", restored.stage, restored.err)
			}
			if got.complete {
				t.Errorf("G115_ORDER_DIVERGENCE: indexed canonical read returned all 3 retained bodies with no error; child rule rejects %d->%d (%d <= %d ms)",
					v.badChild-1, v.badChild, v.times[v.badChild], v.times[v.badChild-1])
			} else if !errors.Is(got.err, consensus.ErrTimestampInvalid) {
				t.Errorf("timestamp rejection not established: stage=%s err=%v", got.stage, got.err)
			} else {
				t.Logf("timestamp rejection occurred at %s without a partial result", got.stage)
			}
		})
	}
}
