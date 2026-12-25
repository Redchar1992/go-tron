package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func historicalID84(t *testing.T, block *core.Block) [32]byte {
	t.Helper()
	raw := block.GetBlockHeader().GetRawData()
	if raw == nil {
		t.Fatal("missing fixture header")
	}
	wire, err := proto.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(wire)
	binary.BigEndian.PutUint64(id[:8], uint64(raw.Number))
	return id
}

func historicalTxID84(t *testing.T, tx *core.Transaction) [32]byte {
	t.Helper()
	wire, err := proto.Marshal(tx.GetRawData())
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(wire)
}

func historyArchive84(t *testing.T) [4]*core.Block {
	t.Helper()
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	zero, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	zeroID := historicalID84(t, zero)
	if fmt.Sprintf("%x", zeroID) != config.NileGenesisID {
		t.Fatal("wrong fixture genesis")
	}
	f, err := os.Open("../p2p/testdata/nile-first-three.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const limit = 128 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || fmt.Sprintf("%x", sha256.Sum256(data)) != "408e08fb9a898db2cdc6bd3bf2d858ba1baecc2ac068c2034ac44fe6dbe761df" {
		t.Fatal("archive changed")
	}
	var fixture struct {
		Blocks []struct {
			Number, Timestamp                               int64
			Version                                         int32
			ParentHash, TxTrieRoot, WitnessAddress, BlockID string
			Transactions                                    []json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil || len(fixture.Blocks) != 3 {
		t.Fatalf("bad archive shape: %v", err)
	}
	decode := func(h string) []byte {
		b, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	blocks := [4]*core.Block{zero}
	prev := zeroID
	for i, row := range fixture.Blocks {
		raw := &core.BlockHeaderRaw{Number: row.Number, Timestamp: row.Timestamp, Version: row.Version,
			ParentHash: decode(row.ParentHash), TxTrieRoot: decode(row.TxTrieRoot), WitnessAddress: decode(row.WitnessAddress)}
		b := &core.Block{BlockHeader: &core.BlockHeader{RawData: raw}}
		id := historicalID84(t, b)
		if raw.Number != int64(i+1) || len(row.Transactions) != 0 || row.BlockID != fmt.Sprintf("%x", id) || !bytes.Equal(raw.ParentHash, prev[:]) {
			t.Fatalf("unverified header at index %d", i)
		}
		t.Logf("archived height=%d timestamp=%d id=%x parent=%x", raw.Number, raw.Timestamp, id, prev)
		blocks[i+1], prev = b, id
	}
	return blocks
}

func historySyntheticBranch84(t *testing.T, archive [4]*core.Block) ([4]*core.Block, *core.Transaction) {
	t.Helper()
	tx := &core.Transaction{
		RawData: &core.TransactionRaw{Timestamp: 1, Data: []byte("G84 synthetic not executed")},
		Ret:     []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS, Fee: 17}},
	}
	branch := [4]*core.Block{archive[0]}
	for n := 1; n <= 3; n++ {
		id := historicalID84(t, branch[n-1])
		ts := archive[n].GetBlockHeader().GetRawData().Timestamp
		if n == 1 {
			branch[n] = mkBlock(t, int64(n), id[:], ts, tx)
		} else {
			branch[n] = mkBlock(t, int64(n), id[:], ts)
		}
	}
	return branch, tx
}

type historyReader84 struct {
	t       *testing.T
	blocks  map[[32]byte]*core.Block
	trace   [][32]byte
	replace func([32]byte, []byte) (*core.Block, error)
}

func newHistoryReader84(t *testing.T, blocks ...*core.Block) *historyReader84 {
	t.Helper()
	r := &historyReader84{t: t, blocks: make(map[[32]byte]*core.Block)}
	for _, b := range blocks {
		r.blocks[historicalID84(t, b)] = b
	}
	return r
}

func (r *historyReader84) read(id []byte) (*core.Block, error) {
	if len(id) != 32 {
		r.t.Fatalf("bad history callback selector: %x", id)
	}
	k := [32]byte(id)
	r.trace = append(r.trace, k)
	if r.replace != nil {
		return r.replace(k, id)
	}
	return r.lookup(k)
}

func (r *historyReader84) lookup(k [32]byte) (*core.Block, error) {
	if b := r.blocks[k]; b != nil {
		return b, nil
	}
	return nil, db.ErrNotFound
}

func (r *historyReader84) take(want ...[32]byte) {
	r.t.Helper()
	r.t.Logf("history reads=%d targets=%x", len(r.trace), r.trace)
	if !slices.Equal(r.trace, want) {
		r.t.Errorf("wrong history targets: got=%x want=%x", r.trace, want)
	}
	r.trace = nil
}

// Seed an isolated read-only fixture without processing or pushing a block.
func historyManager84(t *testing.T, head *core.Block, r *historyReader84) *Manager {
	t.Helper()
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	if err := m.khaos.Start(proto.CloneOf(head)); err != nil {
		t.Fatal(err)
	}
	if err := m.State().Accounts.Put(&core.Account{Address: addrA, Balance: 123}); err != nil {
		t.Fatal(err)
	}
	m.db.BuildSession()
	if err := m.State().Accounts.Put(&core.Account{Address: addrB, Balance: 456}); err != nil {
		t.Fatal(err)
	}
	if r != nil {
		m.SetHistoricalBlockReader(r.read)
	}
	return m
}

func keepHistoryState84(t *testing.T, m *Manager) func() {
	t.Helper()
	head := m.Head()
	depth := m.db.Depth()
	ledger, err := m.db.Scan(nil)
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		got, dataErr := m.db.Scan(nil)
		now := m.Head()
		if dataErr != nil || !reflect.DeepEqual(ledger, got) || m.db.Depth() != depth ||
			head.Num != now.Num || !bytes.Equal(head.ID, now.ID) || !bytes.Equal(head.ParentID, now.ParentID) || !proto.Equal(head.Block, now.Block) {
			t.Error("historical read mutated the ledger, session or retained head")
		}
	}
}

func TestManagerHistoryRejectsUnrelatedBranch84(t *testing.T) {
	archive := historyArchive84(t)
	branch, tx := historySyntheticBranch84(t, archive)
	id2, id1 := historicalID84(t, archive[2]), historicalID84(t, archive[1])
	txID := historicalTxID84(t, tx)
	r := newHistoryReader84(t, archive[0], archive[1], archive[2], branch[1], branch[2])
	m := historyManager84(t, archive[3], r)
	for _, name := range []string{"archived", "same-height-wrong-id", "skip-height", "restored"} {
		t.Run(name, func(t *testing.T) {
			defer keepHistoryState84(t, m)()
			bad := name == "same-height-wrong-id" || name == "skip-height"
			r.replace = nil
			if bad {
				target := branch[2]
				if name == "skip-height" {
					target = branch[1]
				}
				r.replace = func(k [32]byte, _ []byte) (*core.Block, error) {
					if k == id2 {
						return target, nil
					}
					return r.lookup(k)
				}
			}
			got, err := m.BlockByNumber(1)
			if got != nil {
				t.Logf("block returned=%x", historicalID84(t, got))
			}
			if bad {
				if got != nil || err == nil {
					t.Error("unrelated historical block accepted")
				}
				r.take(id2)
			} else {
				if err != nil || !proto.Equal(got, archive[1]) {
					t.Errorf("expected archived parent: %v", err)
				}
				r.take(id2, id1)
			}
			gotTx, containing, txErr := m.TransactionByID(txID[:])
			if gotTx != nil {
				t.Logf("transaction returned=%x in block=%x", historicalTxID84(t, gotTx), historicalID84(t, containing))
			}
			if gotTx != nil || containing != nil || txErr == nil {
				t.Error("unrelated transaction accepted")
			}
			if bad {
				r.take(id2)
			} else {
				r.take(id2, id1, historicalID84(t, archive[0]))
			}
			info, infoErr := m.TransactionInfoByID(txID[:])
			if info != nil {
				t.Logf("receipt returned=%x result=%s", info.Id, info.GetReceipt().GetResult())
			}
			if info != nil || infoErr == nil {
				t.Error("unrelated receipt accepted")
			}
			if bad {
				r.take(id2)
			} else {
				r.take(id2, id1, historicalID84(t, archive[0]))
			}
		})
	}
}

func TestManagerHistoryArchiveAndDetachedSnapshots84(t *testing.T) {
	archive := historyArchive84(t)
	r := newHistoryReader84(t, archive[0], archive[1], archive[2])
	m := historyManager84(t, archive[3], r)
	defer keepHistoryState84(t, m)()
	ids := [3][32]byte{historicalID84(t, archive[2]), historicalID84(t, archive[1]), historicalID84(t, archive[0])}
	for height := 2; height >= 0; height-- {
		got, err := m.BlockByNumber(int64(height))
		r.take(ids[:3-height]...)
		if err != nil || !proto.Equal(got, archive[height]) || historicalID84(t, got) != ids[2-height] {
			t.Fatalf("wrong archive block %d: %v", height, err)
		}
		got.BlockHeader.RawData.ParentHash[0] ^= 1
		again, err := m.BlockByNumber(int64(height))
		r.take(ids[:3-height]...)
		if err != nil || proto.Equal(got, again) || historicalID84(t, again) != ids[2-height] {
			t.Fatalf("historical block result aliased archive block %d: %v", height, err)
		}
	}
}

func TestManagerHistorySyntheticReceipt84(t *testing.T) {
	archive := historyArchive84(t)
	branch, tx := historySyntheticBranch84(t, archive)
	id2, id1 := historicalID84(t, branch[2]), historicalID84(t, branch[1])
	txID := historicalTxID84(t, tx)
	r := newHistoryReader84(t, branch[0], branch[1], branch[2])
	m := historyManager84(t, branch[3], r)
	defer keepHistoryState84(t, m)()
	// Cover all returned snapshots, then alter only the body while preserving
	// the linked header ID to exercise the existing receipt root check.
	got, containing, err := m.TransactionByID(txID[:])
	r.take(id2, id1)
	if err != nil || !proto.Equal(got, tx) || !proto.Equal(containing, branch[1]) || historicalID84(t, containing) != id1 {
		t.Fatalf("wrong transaction or containing block: %v", err)
	}
	got.Ret[0].ContractRet = core.Transaction_Result_REVERT
	containing.BlockHeader.RawData.ParentHash[0] ^= 1
	containing.Transactions[0].RawData.Data[0] ^= 1
	readInfo := func() {
		t.Helper()
		info, header, err := m.TransactionInfoWithHeaderByID(txID[:])
		r.take(id2, id1)
		if err != nil || info.GetBlockNumber() != 1 || info.GetBlockTimeStamp() != branch[1].BlockHeader.RawData.Timestamp ||
			!bytes.Equal(info.GetId(), txID[:]) || info.GetFee() != 17 ||
			info.GetReceipt().GetResult() != core.Transaction_Result_SUCCESS || !proto.Equal(header, branch[1].BlockHeader.RawData) {
			t.Fatalf("wrong synthetic receipt snapshots: %v", err)
		}
		t.Logf("synthetic transaction=%x containing=%x receipt=%s fee=%d", txID, id1, info.GetReceipt().GetResult(), info.GetFee())
		header.ParentHash[0] ^= 1
		info.Id[0] ^= 1
		info.Receipt.Result = core.Transaction_Result_REVERT
	}
	readInfo()
	tx.Ret[0].Fee++ // No header/ID change; now the body's commitment is wrong.
	if historicalID84(t, branch[1]) != id1 {
		t.Fatal("fixture changed the parent ID")
	}
	info, header, err := m.TransactionInfoWithHeaderByID(txID[:])
	r.take(id2, id1)
	if info != nil || header != nil || !errors.Is(err, errInvalidRetainedReceipt) {
		t.Fatalf("linked header with corrupt body returned a receipt: %v", err)
	}
	tx.Ret[0].Fee--
	readInfo()
}

func TestManagerHistoryLookupArgumentDoesNotAlias84(t *testing.T) {
	archive := historyArchive84(t)
	branch, _ := historySyntheticBranch84(t, archive)
	r := newHistoryReader84(t, archive[0], archive[1], archive[2])
	m := historyManager84(t, archive[3], r)
	defer keepHistoryState84(t, m)()
	id2, id1 := historicalID84(t, archive[2]), historicalID84(t, archive[1])
	badID := historicalID84(t, branch[2])
	r.replace = func(_ [32]byte, arg []byte) (*core.Block, error) {
		copy(arg, badID[:])
		return branch[2], nil
	}
	got, err := m.BlockByNumber(1)
	r.take(id2)
	if got != nil || !errors.Is(err, errInvalidHistoricalQueryParent) {
		t.Fatalf("callback poisoned the lookup target: %v", err)
	}
	r.replace = func(key [32]byte, arg []byte) (*core.Block, error) {
		clear(arg)
		return r.lookup(key)
	}
	got, err = m.BlockByNumber(1)
	r.take(id2, id1)
	if err != nil || !proto.Equal(got, archive[1]) {
		t.Fatalf("callback scratch reuse corrupted the current header or its read baseline: %v", err)
	}
}

func TestManagerHistoryRejectsMalformedTransitions84(t *testing.T) {
	archive := historyArchive84(t)
	branch, _ := historySyntheticBranch84(t, archive)
	for _, c := range []struct {
		name   string
		change func(*core.Block, *historyReader84)
		want   []int
		err    error
	}{
		{"short-parent-id", func(h *core.Block, _ *historyReader84) {
			h.BlockHeader.RawData.ParentHash = h.BlockHeader.RawData.ParentHash[:31]
		}, nil, errInvalidHistoricalQueryParent},
		{"wrong-height-prefix", func(h *core.Block, _ *historyReader84) { h.BlockHeader.RawData.ParentHash[7] = 1 }, nil, errInvalidHistoricalQueryParent},
		{"nonpositive-child-time", func(h *core.Block, _ *historyReader84) { h.BlockHeader.RawData.Timestamp = 0 }, nil, errInvalidHistoricalQueryParent},
		{"time-reversal", func(h *core.Block, _ *historyReader84) {
			h.BlockHeader.RawData.Timestamp = archive[2].BlockHeader.RawData.Timestamp - 1
		}, []int{2}, errInvalidHistoricalQueryParent},
		{"equal-time", func(h *core.Block, _ *historyReader84) {
			h.BlockHeader.RawData.Timestamp = archive[2].BlockHeader.RawData.Timestamp
		}, []int{2}, errInvalidHistoricalQueryParent},
		{"missing-returned-header", func(_ *core.Block, r *historyReader84) {
			r.replace = func(_ [32]byte, _ []byte) (*core.Block, error) { return &core.Block{}, nil }
		}, []int{2}, errInvalidHistoricalQueryParent},
		{"lookup-error", func(_ *core.Block, r *historyReader84) {
			r.replace = func(_ [32]byte, _ []byte) (*core.Block, error) { return nil, errors.New("private callback fault84") }
		}, []int{2}, errHistoricalQueryReadFailed},
		{"lookup-missing", func(_ *core.Block, r *historyReader84) {
			r.replace = func(_ [32]byte, _ []byte) (*core.Block, error) { return nil, db.ErrNotFound }
		}, []int{2}, nil},
		{"second-hop-wrong-id", func(_ *core.Block, r *historyReader84) {
			id1 := historicalID84(t, archive[1])
			r.replace = func(k [32]byte, _ []byte) (*core.Block, error) {
				if k == id1 {
					return branch[1], nil
				}
				return r.lookup(k)
			}
		}, []int{2, 1}, errInvalidHistoricalQueryParent},
	} {
		t.Run(c.name, func(t *testing.T) {
			tip := proto.CloneOf(archive[3])
			r := newHistoryReader84(t, archive[0], archive[1], archive[2])
			c.change(tip, r)
			m := historyManager84(t, tip, r)
			defer keepHistoryState84(t, m)()
			var trace [][32]byte
			for _, n := range c.want {
				trace = append(trace, historicalID84(t, archive[n]))
			}
			check := func(err error) {
				t.Helper()
				if c.err == nil {
					if err == nil || !strings.Contains(err.Error(), "not retained") || errors.Is(err, db.ErrNotFound) {
						t.Errorf("lost opaque absence contract: %v", err)
					}
				} else if !errors.Is(err, c.err) || strings.Contains(err.Error(), "private") {
					t.Errorf("unexpected lookup failure: %v", err)
				}
				t.Logf("history result error=%v", err)
			}
			got, err := m.BlockByNumber(1)
			check(err)
			if got != nil {
				t.Error("bad link returned block")
			}
			r.take(trace...)
			id := historicalTxID84(t, &core.Transaction{RawData: &core.TransactionRaw{Data: []byte("not retained")}})
			tx, containing, err := m.TransactionByID(id[:])
			check(err)
			if tx != nil || containing != nil {
				t.Error("bad link returned transaction")
			}
			r.take(trace...)
		})
	}
}

func TestManagerHistoryNeedsAnchoredChildAndStopsAtGenesis84(t *testing.T) {
	archive := historyArchive84(t)
	t.Run("synthetic-anchor-is-not-child-proof", func(t *testing.T) {
		r := newHistoryReader84(t, archive[2])
		m := historyManager84(t, archive[3], r)
		fake := historicalID84(t, archive[3])
		fake[31] ^= 1
		if err := m.khaos.StartWithID(proto.CloneOf(archive[3]), fake[:]); err != nil {
			t.Fatal(err)
		}
		defer keepHistoryState84(t, m)()
		if b, err := m.BlockByNumber(2); b != nil || !errors.Is(err, errInvalidHistoricalQueryParent) {
			t.Fatalf("unbound child allowed historical lookup: %v", err)
		}
		r.take()
	})
	t.Run("genesis-boundary", func(t *testing.T) {
		r := newHistoryReader84(t)
		m := historyManager84(t, archive[0], r)
		defer keepHistoryState84(t, m)()
		if b, err := m.BlockByNumber(-1); b != nil || err == nil {
			t.Fatal("read below genesis")
		}
		r.take()
		if tx, b, err := m.TransactionByID(make([]byte, 32)); tx != nil || b != nil || err == nil {
			t.Fatal("unexpected genesis transaction")
		}
		r.take()
	})
}
