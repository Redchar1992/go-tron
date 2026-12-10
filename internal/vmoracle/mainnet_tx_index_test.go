package vmoracle

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

type positionWitness struct {
	Header struct {
		Number, Timestamp int64
		Hash, ParentHash  string
	}
	Transactions []struct {
		TransactionIndex *int
		Hash             string
	}
}
type txIndexWitness struct {
	SchemaVersion                                          int
	NativeEndpoint, SQDEndpoint, Target, PreviousSignature string
	Previous                                               replay.BlockFixture
	Positions                                              []positionWitness
}
type txIndexBatch struct {
	BlockID, Slot, RecentHex          string
	Inclusion                         map[string]string
	AcceptedInModel, RejectedAfterPut int
	PresentLegacyRejected             bool
}

func TestMainnetContractBlockTransactionIndex(t *testing.T) { checkHistoricalTxIndex(t, nil) }

// Parent index entries here are explicit controls. The historical evidence is the
// signed canonical bodies, independent positions, and target receipt archive.
func checkHistoricalTxIndex(t *testing.T, java *OracleClient) {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test", "differential", "testdata")
	path := filepath.Join(dir, "contract_block.json")
	f, err := replay.LoadContractBlock(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Source struct{ TransactionIndexEvidence, TransactionIndexSHA256 string }
	}
	if json.Unmarshal(raw, &meta) != nil || meta.Source.TransactionIndexEvidence != "contract_block.tx-index.json.gz" {
		t.Fatal("missing bound transaction index evidence")
	}
	var h txIndexWitness
	readApprovalInput(t, filepath.Join(dir, meta.Source.TransactionIndexEvidence), meta.Source.TransactionIndexSHA256, &h)
	if h.SchemaVersion != 1 || h.NativeEndpoint != "https://api.trongrid.io/wallet/getblockbynum" || h.SQDEndpoint != "https://portal.sqd.dev/datasets/tron-mainnet/stream" || h.Target != f.Block.BlockID || h.Previous.Number+65536 != f.Block.Number || len(h.Positions) != 2 {
		t.Fatal("wrong source or overwrite interval")
	}
	old, err := h.Previous.Build()
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Previous.Check(old); err != nil {
		t.Fatal(err)
	}
	old.BlockHeader.WitnessSignature, err = hex.DecodeString(h.PreviousSignature)
	if err != nil || len(old.BlockHeader.WitnessSignature) != 65 {
		t.Fatal("missing old block signature")
	}
	target, err := f.SignedBlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Block.Check(target); err != nil {
		t.Fatal(err)
	}
	_, _, bills, err := f.CheckpointOracles()
	if err != nil || len(bills) != len(target.Transactions) {
		t.Fatal("invalid target receipt archive", err)
	}
	st := state.New(db.NewDatabase(db.NewMemKV()))
	in := TxIndexInput{}
	var batches []txIndexBatch
	var summaries []map[string]any
	var previousSlot, previousRow []byte
	for j, b := range []*core.Block{old, target} {
		anchor := h.Positions[j].Header
		rows := h.Positions[j].Transactions
		num := block.Number(b)
		hdr := b.BlockHeader.RawData
		id, err := block.ID(b)
		if err != nil || hex.EncodeToString(id) != anchor.Hash || anchor.Number != num || hdr.Timestamp != anchor.Timestamp || hex.EncodeToString(hdr.ParentHash) != anchor.ParentHash || len(rows) != len(b.Transactions) || len(rows) != []int{324, 556}[j] {
			t.Fatal("unbound independent positions")
		}
		wire, err := proto.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		in.Blocks = append(in.Blocks, hex.EncodeToString(wire))
		batch := txIndexBatch{BlockID: hex.EncodeToString(id), Inclusion: map[string]string{}}
		ids := make([][]byte, 0, len(rows))
		height := binary.BigEndian.AppendUint64(nil, uint64(num))
		for k, tx := range b.Transactions {
			tid := actuator.TxID(tx)
			str := hex.EncodeToString(tid)
			if rows[k].TransactionIndex == nil || *rows[k].TransactionIndex != k || rows[k].Hash != str || (j == 1 && bills[k].ID != str) {
				t.Fatalf("unbound tx at %d/%d", num, k)
			}
			if err = st.RequireUnseenTransaction(tid); err != nil {
				t.Fatal(err)
			}
			batch.AcceptedInModel++
			if err = st.IndexTransaction(num, tid); err != nil {
				t.Fatal(err)
			}
			key, err := state.TransactionIndexKey(tid)
			if err != nil {
				t.Fatal(err)
			}
			v, err := st.DB.Get(key)
			if err != nil || !bytes.Equal(v, height) {
				t.Fatal("not a native height index")
			}
			batch.Inclusion[str] = hex.EncodeToString(v)
			if st.RequireUnseenTransaction(tid) == nil {
				t.Fatal("included transaction was not detected")
			}
			batch.RejectedAfterPut++
			ids = append(ids, tid)
		}
		slot, row, err := state.RecentTransactionRow(num, ids)
		if err != nil {
			t.Fatal(err)
		}
		if j == 1 && (!bytes.Equal(slot, previousSlot) || bytes.Equal(row, previousRow)) {
			t.Fatal("not the same ring slot with different membership")
		}
		if err = st.SaveRecentTransactions(num, ids); err != nil {
			t.Fatal(err)
		}
		v, err := st.DB.Get(state.RecentTransactionKey(slot))
		if err != nil || !bytes.Equal(v, row) {
			t.Fatal("wrong ring write")
		}
		// Decode independently against the publisher, not just a second call to the encoder.
		var decoded struct {
			Num            int64
			TransactionIDs []string
		}
		if json.Unmarshal(v, &decoded) != nil || decoded.Num != num || len(decoded.TransactionIDs) != len(rows) {
			t.Fatal("invalid native ring capsule")
		}
		for k, x := range decoded.TransactionIDs {
			if x != rows[k].Hash {
				t.Fatalf("wrong ring position %d", k)
			}
		}
		batch.Slot = hex.EncodeToString(slot)
		batch.RecentHex = hex.EncodeToString(v)
		batches = append(batches, batch)
		summaries = append(summaries, map[string]any{"height": num, "blockID": batch.BlockID, "includedTxIDs": len(rows), "heightValueHex": hex.EncodeToString(height), "ringSlot": batch.Slot, "ringValueBytes": len(v), "ringSHA256": fmt.Sprintf("%x", sha256.Sum256(v))})
		previousSlot, previousRow = slot, row
	}
	if java != nil {
		var native struct {
			Batches      []txIndexBatch
			EmptyRingHex string
		}
		if err = java.roundTrip(Request{Method: "txIndex", TxIndex: &in}, &native); err != nil {
			t.Fatal(err)
		}
		slot, empty, e := state.RecentTransactionRow(65536, nil)
		if e != nil || hex.EncodeToString(slot) != "0000" || native.EmptyRingHex != hex.EncodeToString(empty) {
			t.Fatal("empty native ring capsule differs", e)
		}
		refs := native.Batches
		if len(refs) != len(batches) {
			t.Fatal("missing original JVM results")
		}
		for j, b := range batches {
			r := refs[j]
			if r.BlockID != b.BlockID || r.Slot != b.Slot || r.RecentHex != b.RecentHex || len(r.Inclusion) != len(b.Inclusion) || r.AcceptedInModel != b.AcceptedInModel || r.RejectedAfterPut != b.RejectedAfterPut || !r.PresentLegacyRejected {
				t.Fatalf("native index differs at batch %d: height-row counts %d/%d, slot %s/%s, ring bytes equal=%t, duplicate controls %d/%d/%t", j, len(r.Inclusion), len(b.Inclusion), r.Slot, b.Slot, r.RecentHex == b.RecentHex, r.AcceptedInModel, r.RejectedAfterPut, r.PresentLegacyRejected)
			}
			for id, v := range b.Inclusion {
				if r.Inclusion[id] != v {
					t.Fatalf("v37 stored a different height for %s", id)
				}
			}
		}
		if path := os.Getenv("GOTRON_TX_INDEX_REPORT"); path != "" {
			if err = writeMeteringReport(path, map[string]any{"referenceRevision": historicalV37Revision, "blocks": summaries, "source": meta.Source.TransactionIndexSHA256, "nativeMethods": []string{"Manager.validateDup", "TransactionStore.put", "Manager.updateRecentTransaction"}, "scope": "independently indexed signed mainnet bodies; duplicate admission on explicitly modeled KV. No historical raw trans membership, finalization state, or VM execution credited."}); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Logf("same ring slot %x: 324 historical IDs replaced by 556 target IDs; original JVM=%t; no raw parent state claimed", previousSlot, java != nil)
}
