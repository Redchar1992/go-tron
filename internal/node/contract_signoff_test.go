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
)

func signoffAddr(last byte) []byte {
	a := make([]byte, 21)
	a[0] = 0x41
	a[20] = last
	return a
}

// TestSignoffContractBlock exercises the same path used by the first real-mainnet fixture:
// recompute the target block roots, seed a mid-chain provider, execute through Manager, then
// compare a captured receipt by tx id.  It also proves a synthetic snapshot cannot forge the
// target parent linkage because StartAt is given the real parent hash.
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
	root := bytes32(0xa1)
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
}

func bytes32(value byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = value
	}
	return b
}
