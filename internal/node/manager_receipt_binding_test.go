package node

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	bindingHeight72 = 71
	bindingTime72   = 1798013397123
)

func bindingRow72(label string, result core.Transaction_ResultContractResult, fee int64) *core.Transaction {
	return &core.Transaction{
		RawData: &core.TransactionRaw{Timestamp: 200, Data: []byte(label)},
		Ret:     []*core.Transaction_Result{receiptRow71(fee, core.Transaction_Result_SUCESS, result)},
	}
}

func installBinding72(t *testing.T, m *Manager, b *core.Block) {
	t.Helper()
	// Only retain this already-constructed fixture. Do not run PushBlock,
	// admit transactions, apply state changes or mark the block confirmed.
	if err := m.khaos.Start(b); err != nil {
		t.Fatal(err)
	}
}

func TestManagerReceiptBindingOriginal72(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 4)
	template := bindingRow72("retained-target-72", core.Transaction_Result_SUCCESS, 14)
	id := txID71(t, template.GetRawData())
	var originalID []byte
	for _, name := range []string{"known", "wrong-root", "missing-root", "ret-after-root",
		"two-positions", "two-reversed", "unrelated-duplicate", "known-revert", "restore"} {
		t.Run(name, func(t *testing.T) {
			ok := proto.Clone(template).(*core.Transaction)
			revert := bindingRow72("retained-target-72", core.Transaction_Result_REVERT, 14)
			other := bindingRow72("retained-other-72", core.Transaction_Result_SUCCESS, 0)
			rows := []*core.Transaction{ok}
			rootMatches, reject := true, true
			switch name {
			case "known", "restore":
				reject = false
			case "wrong-root", "missing-root":
				rootMatches = false
			case "ret-after-root":
				rows[0], rootMatches = revert, false
			case "two-positions":
				rows = []*core.Transaction{ok, revert}
			case "two-reversed":
				rows = []*core.Transaction{revert, ok}
			case "unrelated-duplicate":
				rows = []*core.Transaction{other, ok, proto.Clone(other).(*core.Transaction)}
			case "known-revert":
				reject, rows[0] = false, revert
			}
			b := mkBlock(t, bindingHeight72, make([]byte, 32), bindingTime72, rows...)
			raw := b.BlockHeader.RawData
			switch name {
			case "wrong-root":
				raw.TxTrieRoot[31] ^= 1
			case "missing-root":
				raw.TxTrieRoot = nil
			case "ret-after-root":
				rows[0].Ret[0].ContractRet = core.Transaction_Result_SUCCESS
			}
			recomputed, err := block.CalcTxTrieRoot(rows)
			if err != nil || bytes.Equal(raw.TxTrieRoot, recomputed) != rootMatches {
				t.Fatal("fixture does not have the expected root relationship", err)
			}
			installBinding72(t, m, b)
			before := m.Head()
			if name == "known" {
				originalID = bytes.Clone(before.ID)
			} else if name == "restore" && !bytes.Equal(before.ID, originalID) {
				t.Fatal("restore changed the original block")
			}
			tx, location, err := m.TransactionByID(id)
			if err != nil || !bytes.Equal(txID71(t, tx.GetRawData()), id) || !proto.Equal(location, b) {
				t.Fatalf("same-ID retained lookup did not return the fixture: %v", err)
			}
			m.historicalBlock = func([]byte) (*core.Block, error) {
				t.Error("a retained hit must not consult durable history")
				return nil, errors.New("unexpected durable lookup")
			}
			info, err := m.TransactionInfoByID(id)
			t.Logf("tx=%x block=%x root=%x computed=%x first=%s info=%t result=%s outcome=%s fee=%d error=%v",
				id, before.ID, raw.TxTrieRoot, recomputed, tx.GetRet()[0].GetContractRet(), info != nil,
				info.GetResult(), info.GetReceipt().GetResult(), info.GetFee(), err)
			if reject {
				if info != nil || !errors.Is(err, errInvalidRetainedReceipt) || errors.Is(err, db.ErrNotFound) {
					t.Errorf("want no retained receipt and a data read error, got %+v err=%v", info, err)
				}
			} else if name == "known-revert" {
				infoOutcome71(t, info, err, id, 14, core.TransactionInfo_FAILED, core.Transaction_Result_REVERT)
			} else {
				infoOutcome71(t, info, err, id, 14, core.TransactionInfo_SUCESS, core.Transaction_Result_SUCCESS)
			}
			if after := m.Head(); !proto.Equal(b, before.Block) || !proto.Equal(after.Block, before.Block) ||
				!bytes.Equal(after.ID, before.ID) || m.db.Depth() != 0 {
				t.Fatal("receipt lookup changed the input block or manager state")
			}
		})
	}
}

func TestManagerReceiptBindingEncoding72(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 4)
	targetTemplate := bindingRow72("retained-target-72", core.Transaction_Result_SUCCESS, 0)
	id := txID71(t, targetTemplate.GetRawData())
	for _, name := range []string{"nil-member", "missing-member-raw", "unstable-map", "invalid-unknown-wire",
		"invalid-utf8", "unique-members-reordered-after-root", "short-root", "restore"} {
		t.Run(name, func(t *testing.T) {
			target := proto.Clone(targetTemplate).(*core.Transaction)
			first := bindingRow72("retained-other-72", core.Transaction_Result_SUCCESS, 0)
			last := bindingRow72("retained-last-72", core.Transaction_Result_SUCCESS, 0)
			rows := []*core.Transaction{first, target, last}
			switch name {
			case "nil-member":
				rows[0] = nil
			case "missing-member-raw":
				first.RawData = nil
			case "unstable-map":
				first.Ret[0].CancelUnfreezeV2Amount = map[string]int64{"a": 1, "b": 2}
			case "invalid-unknown-wire":
				first.ProtoReflect().SetUnknown([]byte{0x80})
				wire, err := proto.Marshal(first)
				if err != nil || proto.Unmarshal(wire, new(core.Transaction)) == nil {
					t.Fatal("control must be hashable by the native primitive but not decodable")
				}
			}
			b := mkBlock(t, bindingHeight72, make([]byte, 32), bindingTime72, rows...)
			switch name {
			case "invalid-utf8":
				first.Ret[0].AssetIssueID = string([]byte{0xff})
				if _, err := proto.Marshal(first); err == nil {
					t.Fatal("control must fail encoding")
				}
			case "unique-members-reordered-after-root":
				rows[0], rows[2] = rows[2], rows[0]
			case "short-root":
				b.BlockHeader.RawData.TxTrieRoot = b.BlockHeader.RawData.TxTrieRoot[:31]
			}
			installBinding72(t, m, b)
			before := m.HeadBlock()
			info, err := m.TransactionInfoByID(id)
			t.Logf("root=%x info=%t error=%v", b.BlockHeader.RawData.GetTxTrieRoot(), info != nil, err)
			if name == "restore" {
				infoOutcome71(t, info, err, id, 0, core.TransactionInfo_SUCESS, core.Transaction_Result_SUCCESS)
			} else if info != nil || !errors.Is(err, errInvalidRetainedReceipt) {
				t.Fatalf("unverifiable block yielded receipt=%+v error=%v", info, err)
			}
			if !proto.Equal(before, m.HeadBlock()) || m.db.Depth() != 0 {
				t.Fatal("query changed source snapshot or opened a state session")
			}
		})
	}
}

func TestManagerReceiptBindingCompatible72(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 4)
	for _, c := range []struct {
		name    string
		outcome core.Transaction_ResultContractResult
		fee     int64
		total   core.TransactionInfoCode
		omitRet bool
	}{
		{"odd-count-with-unknown-and-single-map-entry", core.Transaction_Result_SUCCESS, 11, core.TransactionInfo_SUCESS, false},
		{"valid-revert", core.Transaction_Result_REVERT, 0, core.TransactionInfo_FAILED, false},
		{"default-outcome", core.Transaction_Result_DEFAULT, 2, core.TransactionInfo_SUCESS, false},
		{"no-ret", core.Transaction_Result_DEFAULT, 0, core.TransactionInfo_SUCESS, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			first := bindingRow72("first-distinct-72", core.Transaction_Result_SUCCESS, 0)
			target := bindingRow72("retained-target-72", c.outcome, c.fee)
			last := bindingRow72("last-distinct-72", core.Transaction_Result_SUCCESS, 0)
			if c.omitRet {
				target.Ret = nil
			}
			first.Ret[0].CancelUnfreezeV2Amount = map[string]int64{"singleton": 1}
			unknown := protowire.AppendVarint(protowire.AppendTag(nil, 125, protowire.VarintType), 17)
			target.ProtoReflect().SetUnknown(unknown)
			b := mkBlock(t, bindingHeight72, make([]byte, 32), bindingTime72, first, target, last)
			// Independently check the specified three-leaf order: (left+middle)+right,
			// promoting the final leaf rather than duplicating it.
			var leaves [3][32]byte
			for i, member := range b.Transactions {
				data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(member)
				if err != nil {
					t.Fatal(err)
				}
				leaves[i] = sha256.Sum256(data)
			}
			pair := sha256.Sum256(append(bytes.Clone(leaves[0][:]), leaves[1][:]...))
			wantRoot := sha256.Sum256(append(bytes.Clone(pair[:]), leaves[2][:]...))
			if !bytes.Equal(wantRoot[:], b.BlockHeader.RawData.GetTxTrieRoot()) {
				t.Fatalf("expected ordered three-leaf root %x", wantRoot)
			}
			installBinding72(t, m, b)
			id := txID71(t, target.GetRawData())
			info, err := m.TransactionInfoByID(id)
			t.Logf("odd root=%x id=%x info=%t outcome=%s fee=%d error=%v", wantRoot, id, info != nil,
				info.GetReceipt().GetResult(), info.GetFee(), err)
			infoOutcome71(t, info, err, id, c.fee, c.total, c.outcome)
			if !bytes.Equal(m.HeadBlock().Transactions[1].ProtoReflect().GetUnknown(), unknown) ||
				!proto.Equal(b, m.HeadBlock()) {
				t.Fatal("projection changed the retained message or unknown wire")
			}
		})
	}
}
