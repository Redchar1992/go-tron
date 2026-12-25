package nileobserve

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/anypb"
)

func localTx109(tag byte, fee int64) *core.Transaction {
	return &core.Transaction{
		RawData: &core.TransactionRaw{Data: []byte{tag}, Timestamp: 7},
		Ret:     []*core.Transaction_Result{{Fee: fee}},
	}
}

// Independently assemble the small synthetic schema: raw fields 10 and 14,
// full transaction fields 1 and 5, and the result fee at field 1.
func txWireOracle109(t *testing.T, tx *core.Transaction) (raw, full []byte) {
	t.Helper()
	if len(tx.Signature) != 0 || tx.RawData == nil || len(tx.Ret) != 1 {
		t.Fatal("expected one unsigned synthetic result")
	}
	raw = protowire.AppendBytes(protowire.AppendTag(nil, 10, protowire.BytesType), tx.RawData.Data)
	raw = protowire.AppendVarint(protowire.AppendTag(raw, 14, protowire.VarintType), uint64(tx.RawData.Timestamp))
	full = protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), raw)
	ret := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(tx.Ret[0].Fee))
	full = protowire.AppendBytes(protowire.AppendTag(full, 5, protowire.BytesType), ret)
	if !bytes.Equal(raw, nativeHeader107(t, tx.RawData)) || !bytes.Equal(full, nativeHeader107(t, tx)) {
		t.Fatal("independent synthetic wire differs from native serialized bytes")
	}
	return raw, full
}

func txRootOracle109(t *testing.T, txs []*core.Transaction, logWires bool) []byte {
	t.Helper()
	if len(txs) == 0 {
		return make([]byte, 32)
	}
	level := make([][32]byte, len(txs))
	for i, tx := range txs {
		raw, full := txWireOracle109(t, tx)
		level[i] = sha256.Sum256(full)
		if logWires {
			t.Logf("position=%d raw_data=%x ret.fee=%d transaction=%x txid=%x full-leaf=%x",
				i+1, raw, tx.Ret[0].Fee, full, sha256.Sum256(raw), level[i])
		}
	}
	for len(level) > 1 {
		next := make([][32]byte, 0, (len(level)+1)/2)
		for i := 0; i < len(level); i += 2 {
			if i+1 == len(level) {
				next = append(next, level[i])
				continue
			}
			var joined [64]byte
			copy(joined[:32], level[i][:])
			copy(joined[32:], level[i+1][:])
			next = append(next, sha256.Sum256(joined[:]))
		}
		level = next
	}
	return level[0][:]
}

func txWindow109(t *testing.T, txs []*core.Transaction, logWires bool) ([]byte, *core.Block, *core.Block) {
	t.Helper()
	h := headerChain74(t)
	h[0].TxTrieRoot = make([]byte, 32)
	h[4].TxTrieRoot = txRootOracle109(t, txs, logWires)
	for i := 1; i < len(h); i++ {
		h[i].ParentHash = unhex(independentID99(t, h[i-1]))
	}
	a := sixReads74(t, h[0], h[2], observed)
	b := sixReads74(t, h[4], h[5], observed.Add(time.Second))
	middle := make([][]byte, 3)
	for i := range middle {
		middle[i] = heightRecord99(t, h[i+1], h[i+1], observed.Add(time.Duration(i+2)*time.Second))
	}
	x := newWindowExchange103(t, a, b, middle)
	window, err := recordWindow(t.Context(), x, x.now)
	if err != nil {
		t.Fatal(err)
	}
	x.closed(18)

	// Check the old replay and all complete parent links independently of
	// the candidate comparator; no forged proof or patched-in root.
	replayed, err := ReplayWindow(bytes.NewReader(window))
	if err != nil {
		t.Fatal(err)
	}
	assertBridge99(t, replayed, h[:5])
	if logWires {
		t.Logf("synthetic window=%s", window)
		t.Logf("candidate header id=%s parent=%x root=%x; next visible child id=%s parent=%x",
			independentID99(t, h[4]), h[4].ParentHash, h[4].TxTrieRoot,
			independentID99(t, h[5]), h[5].ParentHash)
	}
	return window, nativeBlock108(h[0]), nativeBlock108(h[4], txs...)
}

func wantDuplicate109(first, second int) string {
	return fmt.Sprintf("candidate block has duplicate transaction IDs at positions %d and %d", first, second)
}

func TestCompareWindowBlockTxIDCounterexample109(t *testing.T) {
	for _, c := range []struct {
		name      string
		txs       []*core.Transaction
		second    int
		identical bool
	}{
		{"adjacent-ret-only-differs", []*core.Transaction{localTx109(1, 1), localTx109(1, 2)}, 2, false},
		{"nonadjacent-identical", []*core.Transaction{localTx109(1, 1), localTx109(2, 3), localTx109(1, 1)}, 3, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, fullA := txWireOracle109(t, c.txs[0])
			b, fullB := txWireOracle109(t, c.txs[c.second-1])
			if !bytes.Equal(a, b) || sha256.Sum256(a) != sha256.Sum256(b) ||
				(bytes.Equal(fullA, fullB) != c.identical) || ((sha256.Sum256(fullA) == sha256.Sum256(fullB)) != c.identical) {
				t.Fatal("fixture must share raw ID and independently isolate full-wire identity")
			}
			w, _, candidate := txWindow109(t, c.txs, true)
			raw := candidate.BlockHeader.RawData
			checkWindowHeaderMatch107(t, w, raw, "after")
			wire := nativeHeader107(t, candidate)
			t.Logf("synthetic unframed candidate=%x", wire)
			got, err := CompareWindowBlock(bytes.NewReader(w), bytes.NewReader(wire))
			if err == nil && got != nil {
				var result windowBlockComparison
				if json.Unmarshal(got, &result) != nil || result.Ready || !result.HistoricalStructureMatch ||
					result.CommonPoint != "after" || result.TransactionCount != len(c.txs) ||
					result.TxTrieRoot != hex.EncodeToString(raw.TxTrieRoot) ||
					result.Header.ID != independentID99(t, raw) {
					t.Fatalf("old comparator did not verify the fixture: output=%s", got)
				}
				t.Logf("G109_BASELINE_ACCEPTED_LIBRARY: %s", got)
			}
			if got != nil || err == nil || err.Error() != wantDuplicate109(1, c.second) {
				t.Fatalf("expected only the local duplicate diagnostic, got bytes=%d err=%v", len(got), err)
			}
			t.Logf("no result: %v", err)

			// Changing raw data requires a new root and a rechecked window;
			// retry in this process, with result fees still allowed to match.
			fixed := []*core.Transaction{localTx109(1, 1), localTx109(2, 1), localTx109(3, 1)}
			w, empty, odd := txWindow109(t, fixed, false)
			compareSyntheticBlock108(t, w, empty, "before")
			compareSyntheticBlock108(t, w, odd, "after")
		})
	}
}

func TestCompareWindowBlockTxIDFirstPairAndPriority109(t *testing.T) {
	t.Run("earliest-repeat-not-lowest-first-position", func(t *testing.T) {
		// A repeats at 4, but B already repeats at 3. Distinct result
		// fees do not make either duplicate a different raw TxID.
		txs := []*core.Transaction{localTx109(1, 1), localTx109(2, 2), localTx109(2, 3), localTx109(1, 4)}
		w, _, block := txWindow109(t, txs, false)
		got, err := CompareWindowBlock(bytes.NewReader(w), bytes.NewReader(nativeHeader107(t, block)))
		if got != nil || err == nil || err.Error() != wantDuplicate109(2, 3) {
			t.Fatalf("not the first repeated pair in original order; bytes=%d err=%v", len(got), err)
		}
		t.Logf("A,B,B,A: %v, no result", err)
	})
	t.Run("root-error-before-duplicate", func(t *testing.T) {
		unique := []*core.Transaction{localTx109(1, 1), localTx109(2, 1), localTx109(3, 1)}
		w, _, good := txWindow109(t, unique, false)
		repeated := []*core.Transaction{localTx109(1, 1), localTx109(1, 2), localTx109(3, 1)}
		candidate := nativeBlock108(good.BlockHeader.RawData, repeated...)
		root := txRootOracle109(t, repeated, true)
		if bytes.Equal(root, candidate.BlockHeader.RawData.TxTrieRoot) {
			t.Fatal("priority fixture must disagree on the full transaction root")
		}
		got, err := CompareWindowBlock(bytes.NewReader(w), bytes.NewReader(nativeHeader107(t, candidate)))
		if got != nil || !errors.Is(err, errWindowBlockRootMismatch) {
			t.Fatalf("existing root-error precedence changed; bytes=%d err=%v", len(got), err)
		}
		t.Logf("duplicates and wrong root: %v, no result", err)
		compareSyntheticBlock108(t, w, good, "after")
	})
}

func TestCheckCandidateBlockTxIDsMarshalError109(t *testing.T) {
	tx := localTx109(1, 1)
	// Not a valid candidate wire; exercise propagation from the private
	// encoder even if the earlier native wire guard were bypassed.
	tx.RawData.Contract = []*core.Transaction_Contract{
		{Parameter: &anypb.Any{TypeUrl: string([]byte{0xff})}},
	}
	if err := checkCandidateBlockTxIDs([]*core.Transaction{tx}); !errors.Is(err, errInvalidCandidateBlock) {
		t.Fatalf("raw_data encoding error not handled as invalid input: %v", err)
	}
}
