package node

import (
	"encoding/hex"
	"google.golang.org/protobuf/proto"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// Keep authentic end-state clock evidence separate from synthetic parent
// balances. This is a Manager controls test, not the canonical 556-tx child.
func TestMainnetContractBlockRetainedRecallExecution(t *testing.T) {
	f, err := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	all, err := f.Block.Build()
	if err != nil {
		t.Fatal(err)
	}
	audit, err := f.AuditDelegations(all)
	if err != nil || len(audit.Retained) != 5 {
		t.Fatalf("no held-out fields: %+v %v", audit, err)
	}
	p, pb := parentControl(t)
	s := nativeStores{"account": {}, "DelegatedResource": {}, "DelegatedResourceAccountIndex": {}}
	storeAnchor(t, s, pb)
	seedFeeControl(s, 73, 41, 29) // controlled parent, not historical fee stocks
	for k, v := range map[string]int64{"ALLOW_CREATION_OF_CONTRACTS": 1, "ALLOW_DELEGATE_RESOURCE": 1, "UNFREEZE_DELAY_DAYS": 14, "ALLOW_CANCEL_ALL_UNFREEZE_V2": 1, "TOTAL_ENERGY_CURRENT_LIMIT": 180000000000, "TOTAL_ENERGY_WEIGHT": 20000000000, "TOTAL_NET_LIMIT": 100000, "TOTAL_NET_WEIGHT": 100, "FREE_NET_LIMIT": 600, "PUBLIC_NET_LIMIT": 50000, "PUBLIC_NET_USAGE": 0, "PUBLIC_NET_TIME": 0, "TRANSACTION_FEE": 1000, "WITNESS_PAY_PER_BLOCK": 0, "CHANGE_DELEGATION": 0, "NEXT_MAINTENANCE_TIME": p.Timestamp + 86400000} {
		s.add("properties", []byte(k), n64(v))
	}
	accts := map[string]*core.Account{}
	get := func(addr []byte) *core.Account {
		if accts[string(addr)] == nil {
			accts[string(addr)] = &core.Account{Address: addr, Balance: 9000000, AccountResource: &core.Account_AccountResource{}}
		}
		return accts[string(addr)]
	}
	var txs []*core.Transaction
	for _, field := range audit.Retained {
		tx := all.Transactions[field.Indices[0]]
		var op core.UnDelegateResourceContract
		if err := tx.RawData.Contract[0].Parameter.UnmarshalTo(&op); err != nil {
			t.Fatal(err)
		}
		if hex.EncodeToString(op.ReceiverAddress) != field.Address || field.Resource != "ENERGY" {
			t.Fatal("wrong receiver")
		}
		owner, recv := get(op.OwnerAddress), get(op.ReceiverAddress)
		owner.AccountResource.DelegatedFrozenV2BalanceForEnergy += op.Balance
		recv.AccountResource.AcquiredDelegatedFrozenV2BalanceForEnergy += op.Balance
		// Deliberately seed an EARLIER receiver time and positive usage: retaining
		// either the old clock or a millisecond timestamp must fail the post-check.
		recv.AccountResource.LatestConsumeTimeForEnergy = p.Timestamp/3000 - 15
		recv.AccountResource.EnergyUsage = 321
		d := &core.DelegatedResource{From: op.OwnerAddress, To: op.ReceiverAddress, FrozenBalanceForEnergy: op.Balance}
		key := append(append([]byte{1}, op.OwnerAddress...), op.ReceiverAddress...)
		s.add("DelegatedResource", key, enc(t, d))
		txs = append(txs, tx)
	}
	for _, a := range accts {
		s.add("account", a.Address, enc(t, a))
	}
	dir := filepath.Join(t.TempDir(), "parent")
	saveStores(t, dir, s)
	base, err := checkpoint.Open(dir, checkpoint.Anchor{Number: p.Number, ID: p.BlockID, Timestamp: p.Timestamp})
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	overlay := &checkpointOverlay{Snapshot: base, read: map[string]bool{}, writes: map[string]db.Mutation{}}
	m := NewManager(db.NewDatabase(overlay), 0)
	if err = m.khaos.Start(pb); err != nil {
		t.Fatal(err)
	}
	pid, _ := block.ID(pb)
	// Recalling the same now-exhausted pair again fails AFTER the first
	// charge/recall. The Manager must revoke all its writes on block rejection.
	invalid := proto.Clone(txs[0]).(*core.Transaction)
	invalid.RawData.Timestamp++
	badBlock := mkBlock(t, p.Number+1, pid, p.Timestamp+3000, txs[0], invalid)
	fail := m.PushBlock(badBlock)
	if fail == nil || !strings.Contains(fail.Error(), "delegated Resource does not exist") || m.Head().Num != p.Number {
		t.Fatalf("unrevoked control: %v", fail)
	}
	for _, a := range accts {
		saved, e := m.state.Accounts.Get(a.Address)
		if e != nil || !proto.Equal(saved, a) {
			t.Fatalf("rejected block changed affected account %+v: %v", saved, e)
		}
	}
	target := mkBlock(t, p.Number+1, pid, p.Timestamp+3000, txs...)
	if err = m.PushBlock(target); err != nil {
		t.Fatal(err)
	}
	if base.Fault() != nil {
		t.Fatal(base.Fault())
	}
	report := &CheckpointReport{ContractBlockReport: replay.ContractBlockReport{DelegationAudit: audit}}
	if err = compareRecallClocks(report, m.state); err != nil || report.RecallClocksMatched != 5 || report.RecallClocksChecked != 5 || len(report.Divergences) != 0 {
		t.Fatalf("missing native historical clock: %+v %v", report, err)
	}
	addr, _ := hex.DecodeString(audit.Retained[0].Address)
	wrong, err := m.state.Accounts.Get(addr)
	if err != nil {
		t.Fatal(err)
	}
	wrong.AccountResource.LatestConsumeTimeForEnergy = p.Timestamp
	if err = m.state.Accounts.Put(wrong); err != nil {
		t.Fatal(err)
	}
	bad := &CheckpointReport{ContractBlockReport: replay.ContractBlockReport{DelegationAudit: audit}}
	if err = compareRecallClocks(bad, m.state); err != nil || bad.RecallClocksChecked != 5 || bad.RecallClocksMatched != 4 || len(bad.Divergences) != 1 {
		t.Fatalf("millisecond slot accepted: %+v %v", bad, err)
	}
}
