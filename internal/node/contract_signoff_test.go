package node

import (
	"encoding/hex"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
)

func signoffAddr(last byte) []byte {
	a := make([]byte, 21)
	a[0] = 0x41
	a[20] = last
	return a
}

// TestSignoffContractBlock exercises the same path used by the first real-mainnet fixture:
// recompute the target block roots, seed a mid-chain provider, execute through Manager, then
// compare a captured receipt by tx id, and reject fabricated parent or snapshot identities.
func TestSignoffContractBlock(t *testing.T) {
	owner, contract, witness := signoffAddr(1), signoffAddr(2), signoffAddr(3)
	param, err := anypb.New(&core.TriggerSmartContract{
		OwnerAddress: owner, ContractAddress: contract,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type: core.Transaction_Contract_TriggerSmartContract, Parameter: param,
		}},
		FeeLimit: 1_000_000_000,
	}}
	raw, err := proto.Marshal(tx.RawData)
	if err != nil {
		t.Fatal(err)
	}
	txID := hex.EncodeToString(actuator.TxID(tx))
	parent := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: 99, Timestamp: 1_699_999_997_000, WitnessAddress: witness,
		Version: 23, TxTrieRoot: block.ZeroHash(), ParentHash: bytes32(0xa1),
	}}}
	root, err := block.ID(parent)
	if err != nil {
		t.Fatal(err)
	}
	b := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: 100, Timestamp: 1_700_000_000_000, ParentHash: root,
		WitnessAddress: witness, Version: 23,
	}}, Transactions: []*core.Transaction{tx}}
	trie, err := block.CalcTxTrieRoot(b.Transactions)
	if err != nil {
		t.Fatal(err)
	}
	b.BlockHeader.RawData.TxTrieRoot = trie
	bid, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}

	f := &replay.ContractBlockFixture{
		SchemaVersion: 1,
		Network:       "mainnet",
		ParentHeader: &replay.BlockFixture{
			Number: 99, BlockID: hex.EncodeToString(root), Timestamp: parent.BlockHeader.RawData.Timestamp,
			ParentHash: hex.EncodeToString(parent.BlockHeader.RawData.ParentHash),
			TxTrieRoot: hex.EncodeToString(block.ZeroHash()), WitnessAddress: hex.EncodeToString(witness), Version: 23,
		},
		Block: replay.BlockFixture{
			Number: b.BlockHeader.RawData.Number, BlockID: hex.EncodeToString(bid),
			Timestamp: b.BlockHeader.RawData.Timestamp, ParentHash: hex.EncodeToString(root),
			TxTrieRoot: hex.EncodeToString(trie), WitnessAddress: hex.EncodeToString(witness),
			Version:      23,
			Transactions: []replay.TxFixture{{TxID: txID, RawDataHex: hex.EncodeToString(raw)}},
		},
		Receipts: map[string]replay.Receipt{txID: {Result: "SUCCESS"}},
		PreState: &replay.PreState{Accounts: map[string]replay.PreAccount{
			hex.EncodeToString(owner):    {Balance: 1_000_000_000_000},
			hex.EncodeToString(contract): {Code: "00"},
		}},
		Scope: replay.ContractBlockScope{ContractTxIDs: []string{txID}},
	}
	report, err := SignoffContractBlock(f)
	if err != nil {
		t.Fatal(err)
	}
	if !report.RootMatched || !report.ParentLinked || report.Checked != 1 || report.Matched != 1 || len(report.Divergences) != 0 {
		t.Fatalf("unexpected sign-off report: %+v", report)
	}
	t.Run("raw checkpoint compares VM total and penalty not payer split", func(t *testing.T) {
		x := *f
		addr := hex.EncodeToString(contract)
		x.Scope.CompareVMEnergy = true
		x.DynamicEnergy = &replay.DynamicEnergyCheckpoint{Number: 99, BlockID: f.ParentHeader.BlockID, Params: &resource.DynamicEnergyParams{CurrentCycle: 7, MaxFactor: 34000}, Contracts: map[string]resource.ContractEnergyState{addr: {EnergyFactor: 34000, UpdateCycle: 7}}}
		x.PreState = &replay.PreState{Accounts: map[string]replay.PreAccount{hex.EncodeToString(owner): f.PreState.Accounts[hex.EncodeToString(owner)], addr: {Code: "600060000100"}}}
		penalty := int64(30)
		x.Receipts = map[string]replay.Receipt{txID: {Result: "SUCCESS", EnergyUsageTotal: 39, EnergyPenaltyTotal: &penalty}}
		report, err := SignoffContractBlock(&x)
		if err != nil || report.Matched != 1 || len(report.VMEnergyChecks) != 1 || report.VMEnergyChecks[0] != (replay.VMEnergyCheck{TxID: txID, Total: 39, Penalty: 30, ReceiptTotal: 39, ReceiptPenalty: 30}) {
			t.Fatalf("metered report=%+v err=%v", report, err)
		}
		penalty-- // a matching total alone must never sign off the penalty
		report, err = SignoffContractBlock(&x)
		if err != nil || report.Matched != 0 || len(report.Divergences) != 1 || report.Divergences[0].Field != "energyPenaltyTotal" {
			t.Fatalf("missed penalty divergence: report=%+v err=%v", report, err)
		}
		x.DynamicEnergy.BlockID = hex.EncodeToString(bytes32(0xff))
		if _, err := SignoffContractBlock(&x); err == nil {
			t.Fatal("accepted dynamic checkpoint from another fork")
		}
	})
	t.Run("anchored storage requires known reads including zero", func(t *testing.T) {
		x := *f
		addr := hex.EncodeToString(contract)
		x.PreState = &replay.PreState{Number: 99, BlockID: f.ParentHeader.BlockID, Accounts: map[string]replay.PreAccount{
			hex.EncodeToString(owner): f.PreState.Accounts[hex.EncodeToString(owner)],
			addr:                      {Code: "60005400"}, // SLOAD(0); STOP
		}}
		report, err := SignoffContractBlock(&x)
		if err == nil || report == nil || len(report.StorageReads) != 1 || report.StorageReads[0].Provided {
			t.Fatalf("accepted or omitted unknown slot: report=%+v err=%v", report, err)
		}
		slot := hex.EncodeToString(block.ZeroHash())
		x.PreState.Accounts[addr] = replay.PreAccount{Code: "60005400", Storage: map[string]string{slot: slot}}
		report, err = SignoffContractBlock(&x)
		if err != nil || !report.PreStateAnchorMatched || len(report.StorageReads) != 1 ||
			report.StorageReads[0] != (replay.StorageRead{Address: addr, Slot: slot, Provided: true}) {
			t.Fatalf("lost explicit zero storage evidence: report=%+v err=%v", report, err)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*replay.ContractBlockFixture)
	}{
		{"total and penalty without checkpoint", func(x *replay.ContractBlockFixture) { x.Scope.CompareVMEnergy = true }},
		{"missing parent header", func(x *replay.ContractBlockFixture) { x.ParentHeader = nil }},
		{"parent header bytes", func(x *replay.ContractBlockFixture) { x.ParentHeader.Timestamp++ }},
		{"older parent", func(x *replay.ContractBlockFixture) { x.ParentHeader.Number-- }},
		{"too recent parent", func(x *replay.ContractBlockFixture) { x.ParentHeader.Number++ }},
		{"different valid parent", func(x *replay.ContractBlockFixture) {
			p := proto.Clone(parent).(*core.Block)
			p.BlockHeader.RawData.Timestamp++
			hash, err := block.ID(p)
			if err != nil {
				t.Fatal(err)
			}
			x.ParentHeader.Timestamp++
			x.ParentHeader.BlockID = hex.EncodeToString(hash)
		}},
		{"snapshot on other fork", func(x *replay.ContractBlockFixture) {
			x.PreState.Number = 99
			x.PreState.BlockID = hex.EncodeToString(bytes32(0xbb))
		}},
		{"full energy without historical resources", func(x *replay.ContractBlockFixture) { x.Scope.CompareEnergy = true }},
		{"duplicate oracle alias", func(x *replay.ContractBlockFixture) {
			x.Receipts = map[string]replay.Receipt{txID: f.Receipts[txID], "0x" + txID: f.Receipts[txID]}
		}},
		{"missing oracle for all-VM scope", func(x *replay.ContractBlockFixture) { x.Scope.ContractTxIDs = nil; x.Receipts = nil }},
		{"missing requested storage", func(x *replay.ContractBlockFixture) { x.Scope.CompareStorage = true }},
		{"missing requested logs", func(x *replay.ContractBlockFixture) { x.Scope.CompareLogs = true }},
		{"missing requested return", func(x *replay.ContractBlockFixture) { x.Scope.CompareReturn = true }},
		{"missing requested penalty", func(x *replay.ContractBlockFixture) { x.Scope.CompareBaseEnergy = true }},
		{"partial scope not found", func(x *replay.ContractBlockFixture) {
			x.Scope.ContractTxIDs = []string{txID, hex.EncodeToString(bytes32(0xcc))}
		}},
		{"duplicate scoped ID", func(x *replay.ContractBlockFixture) { x.Scope.ContractTxIDs = []string{txID, "0x" + txID} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := *f
			h := *f.ParentHeader
			ps := *f.PreState
			x.ParentHeader = &h
			x.PreState = &ps
			tc.change(&x)
			if _, err := SignoffContractBlock(&x); err == nil {
				t.Fatal("accepted invalid sign-off")
			}
		})
	}
}

func bytes32(value byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = value
	}
	return b
}
