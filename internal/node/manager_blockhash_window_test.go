package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Independent of block.ID and the Manager lookup. Only synthetic headers.
func historyOracle(t *testing.T, b *core.Block) []byte {
	t.Helper()
	raw := b.BlockHeader.RawData
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(data)
	binary.BigEndian.PutUint64(id[:8], uint64(raw.Number))
	return id[:]
}

func historyBlock(t *testing.T, n int64, parent []byte, ts int64, tx ...*core.Transaction) *core.Block {
	t.Helper()
	b := mkBlock(t, n, parent, ts, tx...)
	b.BlockHeader.RawData.Version = 37
	return b
}

// Each result takes 30 energy in a v37 test block: PUSHn, BLOCKHASH,
// PUSH1, MSTORE and expansion by one word. Final two PUSH operands cost 6.
func historyWords(queries ...[]byte) []byte {
	var code []byte
	for i, q := range queries {
		code = append(code, 0x5f+byte(len(q)))
		code = append(code, q...)
		code = append(code, 0x40, 0x60, byte(32*i), 0x52)
	}
	n := len(queries) * 32
	return append(code, 0x61, byte(n>>8), byte(n), 0x60, 0, 0xf3)
}

func TestManagerBlockHashWindow(t *testing.T) {
	root, id := chainIDRoot(t, "mainnet")
	m := NewManager(db.NewDatabase(db.NewMemKV()), 2)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	history := make(map[string]*core.Block)
	var second []byte
	for n := int64(1); n <= 257; n++ {
		b := historyBlock(t, n, id, n*3000)
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
		id = historyOracle(t, b)
		if n == 2 {
			second = id
		}
		history[string(id)] = b
	}
	// N=258. Request the oldest allowed row twice. Wrapping the large
	// fourth-byte overflow to 2 would incorrectly return a nonzero ID.
	code := historyWords([]byte{1, 1}, []byte{2}, []byte{1}, []byte{1, 2}, []byte{1, 3},
		[]byte{1, 0, 0, 0, 2}, bytes.Repeat([]byte{0xff}, 32), []byte{2})
	seedChainIDContract(t, m, code)
	var reads int
	m.SetHistoricalBlockReader(func(key []byte) (*core.Block, error) {
		b := history[string(key)]
		if b == nil || b.BlockHeader.RawData.Number != int64(254-reads%253) {
			t.Fatalf("unexpected lookup %x after %d reads", key, reads)
		}
		reads++
		return b, nil
	})
	want := make([]byte, 8*32)
	copy(want, id)
	copy(want[32:], second)
	copy(want[224:], second)
	if bytes.Equal(want[32:64], make([]byte, 32)) {
		t.Fatal("missing oracle block 2")
	}
	priceRun(t, m, chainIDTrigger(t, m, 37), want, 0, -1, 246, 246, 100)
	if reads != 2*253 {
		t.Fatalf("not bounded to one walk per execution: %d reads", reads)
	}
	t.Logf("N=258 #257=%x #2=%x durableReads=%d", id, want[32:64], reads)
}

func TestManagerBlockHashIntValueSafe(t *testing.T) {
	// At N=MaxInt32+1 saturation is observable: a 256-bit query selects
	// the last ancestor, not zero and not the truncated low word.
	root := historyBlock(t, math.MaxInt32, make([]byte, 32), 7000)
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	m.EnableReplayProvisioning() // a mid-chain header is not a complete tx index
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	seedChainIDContract(t, m, historyWords([]byte{0x80, 0, 0, 0}, []byte{1, 0, 0, 0, 0}, bytes.Repeat([]byte{0xff}, 32)))
	id := historyOracle(t, root)
	priceRun(t, m, chainIDTrigger(t, m, 37), bytes.Repeat(id, 3), 0, -1, 96, 96, 100)
}

func TestManagerBlockHashUnrelated(t *testing.T) {
	root := historyBlock(t, 300, make([]byte, 32), 7000)
	for _, tc := range []struct {
		name       string
		code, want []byte
		used       int64
	}{
		{"PUSH-data", []byte{0x60, 0x40, 0x50, 0}, nil, 5},
		{"old-current-future", historyWords([]byte{44}, []byte{1, 45}, []byte{1, 46}), make([]byte, 96), 96},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
			m.EnableReplayProvisioning()
			if err := m.Start(root); err != nil {
				t.Fatal(err)
			}
			m.SetHistoricalBlockReader(func([]byte) (*core.Block, error) { t.Fatal("unexpected history read"); return nil, nil })
			seedChainIDContract(t, m, tc.code)
			priceRun(t, m, chainIDTrigger(t, m, 37), tc.want, 0, -1, tc.used, tc.used, 100)
		})
	}
}
