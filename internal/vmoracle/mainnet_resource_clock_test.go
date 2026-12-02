package vmoracle

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/node"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
)

func TestMainnetContractBlockResourceSnapshotClock(t *testing.T) { checkResourceSnapshotClock(t, nil) }
func TestJavaOracleMainnetContractBlockResourceSnapshotClock(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron")
	}
	j, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	requireMainnetReference(t, j)
	checkResourceSnapshotClock(t, j)
}

// Counterfactual parent snapshot. Uses the real approve as a workload, not its
// receipt as a source for stake or usage. Must never increase mainnet coverage.
func checkResourceSnapshotClock(t *testing.T, java *OracleClient) {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test", "differential", "testdata")
	chain, e := replay.Load(filepath.Join(dir, "chain.json"))
	if e != nil {
		t.Fatal(e)
	}
	g := chain.Blocks[0]
	first := chain.Blocks[1]
	for _, bf := range []replay.BlockFixture{g, first} {
		b, e := bf.Build()
		if e != nil {
			t.Fatal(e)
		}
		if e = bf.Check(b); e != nil {
			t.Fatal(e)
		}
	}
	if g.Number != 0 || g.Timestamp != 0 || first.Number != 1 || first.ParentHash != g.BlockID || first.Timestamp != 1_529_891_469_000 {
		t.Fatal("wrong mainnet genesis and first produced block")
	}
	f, e := replay.LoadContractBlock(filepath.Join(dir, "contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	p := f.ParentHeader
	id := f.Block.Transactions[110].TxID
	_, tx, _, e := contractBlockOracleInputFor(f, id)
	if e != nil {
		t.Fatal(e)
	}
	slot := (p.Timestamp - g.Timestamp) / 3000
	if slot != 596719316 || (f.Block.Timestamp-g.Timestamp)/3000 != slot+1 {
		t.Fatalf("unexpected historical parent/child slots %d", slot)
	}
	f.ChainState = &replay.ChainState{Number: p.Number, BlockID: p.BlockID, DynamicProps: replay.DynamicProps{TotalEnergyWeight: 1, TotalEnergyCurrentLimit: 10000, EnergyFee: 100, UnfreezeDelayDays: 14, AllowNewReward: 1}, Accounts: map[string]replay.AccountResource{
		tx.Owner:         {Balance: f.PreState.Accounts[tx.Owner].Balance, FrozenBalanceForEnergy: 1_000_000, FrozenV2Energy: 2_000_000, AcquiredDelegatedEnergy: 3_000_000, AcquiredDelegatedV2Energy: 4_000_000, EnergyUsage: 80_000, LatestConsumeTimeForEnergy: slot - 5, EnergyWindowSize: 10_000, EnergyWindowOptimized: true},
		historicalOrigin: {AcquiredDelegatedV2Energy: 1_000_000},
	}}
	params := resource.DynamicEnergyParams{CurrentCycle: 1}
	es := resource.ContractEnergyState{EnergyFactor: 34000, UpdateCycle: 1}
	f.DynamicEnergy = &replay.DynamicEnergyCheckpoint{Number: p.Number, BlockID: p.BlockID, Params: &params, Contracts: map[string]resource.ContractEnergyState{tx.Contract: es}}
	w, _, _, e := contractBlockOracleInputFor(f, id)
	if e != nil {
		t.Fatal(e)
	}
	got, e := Execute(w, tx)
	if e != nil {
		t.Fatal(e)
	}
	// Ten whole TRX -> 100,000 units. At five slots into a ten-slot window,
	// 40,000 old usage remains: 60,000 caller stake + 100,000 liquid + 10,000 sponsor.
	const limit, used, caller, origin, burn = 170_000, 99_764, 60_000, 10_000, 2_976_400
	check := func(t *testing.T, l, u, c, o, b int64) {
		t.Helper()
		if l != limit || u != used || c != caller || o != origin || b != burn {
			t.Fatalf("got limit/used/caller/origin/burn %d/%d/%d/%d/%d, want %d/%d/%d/%d/%d", l, u, c, o, b, limit, used, caller, origin, burn)
		}
	}
	t.Run("archive VM adapter", func(t *testing.T) {
		check(t, got.EnergyLimit, got.EnergyUsed, got.CallerEnergyUsage, got.OriginEnergyUsage, got.EnergyFee)
	})
	t.Run("production actuator", func(t *testing.T) {
		m := node.NewManager(db.NewDatabase(db.NewMemKV()), 0)
		hdr, e := p.CapturedHeader()
		if e != nil {
			t.Fatal(e)
		}
		if e = m.Start(&core.Block{BlockHeader: hdr}); e != nil {
			t.Fatal(e)
		}
		if e = m.SeedChainState(f.ChainState); e != nil {
			t.Fatal(e)
		}
		st := m.State()
		if e = st.Properties.SaveDynamicEnergy(params); e != nil {
			t.Fatal(e)
		}
		token, _ := hex.DecodeString(tx.Contract)
		if e = st.Contracts.PutEnergyState(token, es); e != nil {
			t.Fatal(e)
		}
		pr, e := replay.NewMapProvider(f.PreState)
		if e != nil {
			t.Fatal(e)
		}
		signed, e := f.Block.Transactions[110].BuildTx()
		if e != nil {
			t.Fatal(e)
		}
		r, e := actuator.Apply(st, signed, actuator.BlockContext{Number: f.Block.Number, Timestamp: f.Block.Timestamp, Version: f.Block.Version, Provider: pr})
		if e != nil || len(r.Receipts) != 1 {
			t.Fatalf("actuator: %v", e)
		}
		a := r.Receipts[0]
		check(t, a.EnergyLimit, a.Energy.EnergyUsageTotal, a.Energy.EnergyUsage, a.Energy.OriginEnergyUsage, a.Energy.EnergyFee)
		for _, x := range []string{tx.Owner, historicalOrigin} {
			addr, _ := hex.DecodeString(x)
			acc, e := st.Accounts.Get(addr)
			if e != nil || acc.GetAccountResource().GetLatestConsumeTimeForEnergy() != slot {
				t.Fatalf("wrong stored consume slot for %s", x)
			}
		}
	})
	if java != nil {
		r, e := java.Execute(w, tx)
		if e != nil {
			t.Fatal(e)
		}
		check(t, r.EnergyLimit, r.EnergyUsed, r.CallerEnergyUsage, r.OriginEnergyUsage, r.EnergyFee)
		if d := Diff(got, r); len(d) > 0 {
			t.Fatal(d)
		}
	}
	f.ChainState.Accounts[tx.Owner] = replay.AccountResource{Balance: f.PreState.Accounts[tx.Owner].Balance + 1}
	if _, _, _, e = contractBlockOracleInputFor(f, id); e == nil {
		t.Error("contradictory liquid balances accepted")
	}
	f.ChainState.Accounts[tx.Owner] = replay.AccountResource{Balance: f.PreState.Accounts[tx.Owner].Balance, LatestConsumeTimeForEnergy: slot + 1}
	if _, _, _, e = contractBlockOracleInputFor(f, id); e == nil {
		t.Error("accepted a consume slot later than the parent")
	}
	f.ChainState.Accounts[tx.Owner] = replay.AccountResource{Balance: f.PreState.Accounts[tx.Owner].Balance, FrozenV2Energy: 1<<63 - 1, AcquiredDelegatedEnergy: 1}
	if _, _, _, e = contractBlockOracleInputFor(f, id); e == nil {
		t.Error("accepted overflowing frozen collateral")
	}
	f.ChainState.Accounts[tx.Owner] = replay.AccountResource{Balance: f.PreState.Accounts[tx.Owner].Balance}
	f.ParentHeader.Timestamp += 3000
	if _, _, _, e = contractBlockOracleInputFor(f, id); e == nil {
		t.Error("accepted altered raw parent time with the original hash")
	}
	f.ParentHeader.Timestamp -= 3000
	f.ChainState.Number--
	if _, _, _, e = contractBlockOracleInputFor(f, id); e == nil {
		t.Error("wrong-height resource snapshot accepted")
	}
	f.ChainState.Number++
	f.ChainState.BlockID = f.Block.BlockID
	if _, _, _, e = contractBlockOracleInputFor(f, id); e == nil {
		t.Error("wrong-fork resource snapshot accepted")
	}
	t.Logf("controlled parent snapshot: real slot %d, limit %d, caller/origin stake %d/%d, modeled burn %d SUN; not the mainnet payer bill", slot, limit, caller, origin, burn)
	if path := os.Getenv("GOTRON_CLOCK_REPORT"); java != nil && !t.Failed() && path != "" {
		report := map[string]any{"kind": "counterfactual resource snapshot (not an on-chain bill)", "targetBlock": f.Block.Number, "targetBlockID": f.Block.BlockID, "txID": id,
			"javaTronRevision": mainnetOracleRevision, "genesisBlockID": g.BlockID, "genesisTimestampMs": g.Timestamp, "parentBlockID": p.BlockID, "parentTimestampMs": p.Timestamp, "parentResourceSlot": slot,
			"verifiedBy": []string{"Go production actuator", "Go TVM", "pinned java-tron VMActuator/RepositoryImpl/ReceiptCapsule"},
			"modeled":    map[string]int64{"energyLimit": limit, "totalEnergy": used, "callerStakeUsed": caller, "originStakeUsed": origin, "energyFeeSun": burn}, "notVerified": []string{"actual parent resource account stocks and windows", "actual payer split and bandwidth bill", "whole-block execution"}}
		if err := writeMeteringReport(path, report); err != nil {
			t.Fatal(err)
		}
	}
}
