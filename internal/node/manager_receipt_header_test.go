package node

import (
	"bytes"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func receiptBlockID73(t *testing.T, b *core.Block) []byte {
	t.Helper()
	id, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestManagerReceiptHeaderSnapshot73(t *testing.T) {
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	genesis, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"known", "other-genesis", "negative-version", "negative-witness",
		"wrong-address-prefix", "short-state-root", "known-revert", "restore"} {
		t.Run(name, func(t *testing.T) {
			m := NewManager(db.NewDatabase(db.NewMemKV()), 8)
			zero := proto.Clone(genesis).(*core.Block)
			if name == "other-genesis" {
				zero.BlockHeader.RawData.Timestamp++
			}
			outcome := core.Transaction_Result_SUCCESS
			if name == "known-revert" {
				outcome = core.Transaction_Result_REVERT
			}
			tx := bindingRow72("retained-snapshot-73", outcome, 7)
			// Retain a full-root child ending in an unrelated tip. No
			// Manager admission: the API, not Manager, checks chain identity.
			child := mkBlock(t, 1, receiptBlockID73(t, zero), 3217, tx)
			original := child.GetBlockHeader().GetRawData()
			switch name {
			case "negative-version":
				original.Version = -1
			case "negative-witness":
				original.WitnessId = -1
			case "wrong-address-prefix":
				original.WitnessAddress = make([]byte, 21)
				original.WitnessAddress[0] = 0x42
			case "short-state-root":
				original.AccountStateRoot = make([]byte, 31)
			}
			before := proto.Clone(original)
			tip := mkBlock(t, 2, receiptBlockID73(t, child), 6221)
			if err := m.khaos.Start(zero); err != nil {
				t.Fatal(err)
			}
			if _, err := m.khaos.Push(child); err != nil {
				t.Fatal(err)
			}
			if _, err := m.khaos.Push(tip); err != nil {
				t.Fatal(err)
			}
			m.historicalBlock = func([]byte) (*core.Block, error) {
				t.Error("retained receipt read beyond the local Khaos snapshot")
				return nil, errors.New("unexpected historical read")
			}
			id := txID71(t, tx.GetRawData())
			info, header, err := m.TransactionInfoWithHeaderByID(id)
			wantTotal := core.TransactionInfo_SUCESS
			if outcome == core.Transaction_Result_REVERT {
				wantTotal = core.TransactionInfo_FAILED
			}
			if err != nil || !proto.Equal(header, original) || !bytes.Equal(info.GetId(), id) ||
				info.GetBlockNumber() != 1 || info.GetBlockTimeStamp() != 3217 ||
				info.GetResult() != wantTotal || info.GetReceipt().GetResult() != outcome {
				t.Fatalf("did not preserve child evidence: info=%+v header=%+v err=%v", info, header, err)
			}
			t.Logf("case=%s tx=%x head=%d containing=%d ms=%d parent=%x version=%d witnessID=%d outcome=%s",
				name, id, m.Head().Num, header.GetNumber(), header.GetTimestamp(),
				header.GetParentHash(), header.GetVersion(), header.GetWitnessId(), info.GetReceipt().GetResult())
			legacy, err := m.TransactionInfoByID(id)
			if err != nil || !proto.Equal(legacy, info) {
				t.Fatalf("original info-only method changed: %+v %v", legacy, err)
			}
			header.Timestamp++
			header.ParentHash[31] ^= 1
			header.TxTrieRoot[31] ^= 1
			info.Id[0] ^= 1
			info.Receipt.Result = core.Transaction_Result_DEFAULT
			again, againHeader, err := m.TransactionInfoWithHeaderByID(id)
			if err != nil || !proto.Equal(again, legacy) || !proto.Equal(againHeader, before) ||
				!proto.Equal(original, before) || !proto.Equal(tip, m.HeadBlock()) || m.db.Depth() != 0 {
				t.Fatalf("receipt evidence was not a detached snapshot: %v", err)
			}
		})
	}
}

func TestManagerReceiptHeaderOneLookup73(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 4)
	tx := bindingRow72("receipt-single-lookup-73", core.Transaction_Result_SUCCESS, 7)
	retained := mkBlock(t, 71, make([]byte, 32), 7001, tx)
	parentID := receiptBlockID73(t, retained)
	tip := mkBlock(t, 72, parentID, 8001)
	// Count the existing TransactionByID fallback with an in-memory stub,
	// not a real history store. The containing header must not come from tip.
	if err := m.khaos.Start(tip); err != nil {
		t.Fatal(err)
	}
	before, depth := m.Head(), m.db.Depth()
	checkState := func() {
		t.Helper()
		after := m.Head()
		if after == nil || !bytes.Equal(after.ID, before.ID) ||
			!proto.Equal(after.Block, before.Block) || m.db.Depth() != depth {
			t.Fatal("historical lookup changed the head or database depth")
		}
	}
	reads := 0
	m.historicalBlock = func(id []byte) (*core.Block, error) {
		reads++
		if !bytes.Equal(id, parentID) {
			t.Fatalf("wrong fallback target %x", id)
		}
		return retained, nil
	}
	id := txID71(t, tx.GetRawData())
	info, header, err := m.TransactionInfoWithHeaderByID(id)
	if reads != 1 || err != nil || info.GetBlockNumber() != 71 || !proto.Equal(header, retained.BlockHeader.RawData) {
		t.Fatalf("want one lookup of the containing block, got reads=%d info=%v header=%v error=%v", reads, info, header, err)
	}
	t.Logf("retained parent lookup reads=%d tip=72 containing=%d", reads, header.GetNumber())
	checkState()
	if !bytes.Equal(info.GetId(), id) || info.GetFee() != 7 || info.GetResult() != core.TransactionInfo_SUCESS ||
		info.GetReceipt().GetResult() != core.Transaction_Result_SUCCESS {
		t.Fatalf("unexpected initial receipt: %+v", info)
	}
	restored := func(caseName string) {
		t.Helper()
		reads = 0
		again, againHeader, err := m.TransactionInfoWithHeaderByID(id)
		if reads != 1 || err != nil || !proto.Equal(again, info) || !proto.Equal(againHeader, header) {
			t.Fatalf("%s restore did not return original evidence in one read: reads=%d info=%v header=%v err=%v",
				caseName, reads, again, againHeader, err)
		}
		checkState()
		t.Logf("%s restored reads=%d ID=%x height=%d outcome=%s fee=%d", caseName, reads, again.GetId(),
			againHeader.GetNumber(), again.GetReceipt().GetResult(), again.GetFee())
	}

	// A fee in Ret contributes to the full-transaction root, but not to
	// the TxID. Leave the header and the tip's parent ID unchanged.
	ret := tx.Ret[0]
	fee := ret.Fee
	ret.Fee++
	root, rootErr := block.CalcTxTrieRoot(retained.Transactions)
	if rootErr != nil || bytes.Equal(root, header.GetTxTrieRoot()) ||
		!bytes.Equal(txID71(t, tx.GetRawData()), id) || !proto.Equal(retained.BlockHeader.RawData, header) ||
		!bytes.Equal(receiptBlockID73(t, retained), parentID) {
		t.Fatalf("body-only change must break just the root: recomputed=%x original=%x err=%v",
			root, header.GetTxTrieRoot(), rootErr)
	}
	reads = 0
	badInfo, badHeader, err := m.TransactionInfoWithHeaderByID(id)
	if reads != 1 || badInfo != nil || badHeader != nil || !errors.Is(err, errInvalidRetainedReceipt) ||
		errors.Is(err, errInvalidHistoricalQueryParent) {
		t.Fatalf("invalid root returned partial evidence, retried or misclassified: reads=%d info=%v header=%v err=%v",
			reads, badInfo, badHeader, err)
	}
	t.Logf("body-only reads=%d info=%t header=%t error=%v txID=%x parent=%x root=%x computed=%x",
		reads, badInfo != nil, badHeader != nil, err, id, parentID, header.GetTxTrieRoot(), root)
	checkState()
	ret.Fee = fee
	restored("body-only")

	// The original header mutation now proves the earlier link rejection,
	// with the full transaction body already restored.
	root, rootErr = block.CalcTxTrieRoot(retained.Transactions)
	if rootErr != nil || !bytes.Equal(root, header.GetTxTrieRoot()) {
		t.Fatalf("body was not restored before the parent-link case: root=%x err=%v", root, rootErr)
	}
	retained.BlockHeader.RawData.TxTrieRoot[31] ^= 1
	wrongParentID := receiptBlockID73(t, retained)
	if bytes.Equal(wrongParentID, parentID) {
		t.Fatal("header change must change the retained block ID")
	}
	reads = 0
	badInfo, badHeader, err = m.TransactionInfoWithHeaderByID(id)
	if reads != 1 || badInfo != nil || badHeader != nil || !errors.Is(err, errInvalidHistoricalQueryParent) ||
		errors.Is(err, errInvalidRetainedReceipt) {
		t.Fatalf("wrong parent returned partial evidence, retried or misclassified: reads=%d info=%v header=%v err=%v",
			reads, badInfo, badHeader, err)
	}
	t.Logf("header-only reads=%d info=%t header=%t error=%v requested=%x returned=%x",
		reads, badInfo != nil, badHeader != nil, err, parentID, wrongParentID)
	checkState()
	retained.BlockHeader.RawData.TxTrieRoot[31] ^= 1
	restored("header-only")
}
