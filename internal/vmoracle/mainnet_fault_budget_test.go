package vmoracle

import (
	"encoding/hex"
	"os"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestMainnetContractBlockResourceEvidence(t *testing.T) {
	f, history := readContractHistory(t)
	h := readResourceHistory(t, f)
	p, err := reconstructPolicy(h.OriginPages, history)
	if err != nil {
		t.Fatal(err)
	}
	committed := f.PreState.Accounts[historicalUSDT].Contract
	if committed == nil || *committed != p || p.ConsumeUserResourcePercent != 30 || p.OriginEnergyLimit != 10_000_000 {
		t.Fatalf("deployed/unchanged terms %+v, target fixture %v", p, committed)
	}
	if count := h.originTxCount(); count != 498 {
		t.Fatalf("unexpected origin history length: %d", count)
	}
	balances := bindFaultFunding(t, f, h)
	price, err := replay.PriceAt(history.Prices[0].Energy, f.Block.Timestamp)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range h.Cases {
		if v := balances[c.Owner]; v != []int64{0, 38, 0, 0, 8, 0, 0}[i] || v/price != 0 {
			t.Fatalf("case %d: unexpected purchasable energy (%d SUN)", c.Index, v)
		}
	}
	t.Log("498 signed outgoing origin transactions in three complete pages, unchanged 30% caller / 10,000,000 origin cap; seven resolved balances buy zero energy")
	for _, tc := range []struct {
		name   string
		modify func([]originPage) []originPage
	}{
		{"short page chain", func(x []originPage) []originPage { return x[:2] }},
		{"lost next token", func(x []originPage) []originPage { v := ""; x[0].Next = &v; return x }},
		{"unbound funding address", func(x []originPage) []originPage { x[0].Query += "&only_to=true"; return x }},
		{"missing birth row", func(x []originPage) []originPage {
			x[0].Rows = x[0].Rows[1:]
			n := len(x[0].Rows)
			x[0].PageSize = &n
			return x
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, e := reconstructPolicy(tc.modify(slices.Clone(h.OriginPages)), history); e == nil {
				t.Fatal("accepted invalid history")
			}
		})
	}
}

func TestMainnetContractBlockFaultBudgets(t *testing.T) { checkMainnetFaultBudgets(t, nil, "") }
func TestJavaOracleMainnetContractBlockFaultBudgets(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron")
	}
	java, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer java.Close()
	requireMainnetReference(t, java)
	checkMainnetFaultBudgets(t, java, mainnetOracleRevision)
}

func checkMainnetFaultBudgets(t *testing.T, java *OracleClient, revision string) {
	t.Helper()
	f, history := readContractHistory(t)
	h := readResourceHistory(t, f)
	policy, e := reconstructPolicy(h.OriginPages, history)
	if e != nil {
		t.Fatal(e)
	}
	balances := bindFaultFunding(t, f, h)
	b, e := f.Block.Build()
	if e != nil {
		t.Fatal(e)
	}
	receipts, _, e := f.ResolvedReceipts()
	if e != nil {
		t.Fatal(e)
	}
	price, e := replay.PriceAt(history.Prices[0].Energy, f.Block.Timestamp)
	if e != nil {
		t.Fatal(e)
	}
	addr, _ := hex.DecodeString(historicalUSDT)
	origin, _ := hex.DecodeString(policy.OriginAddress)
	captured := f.PreState.Accounts[historicalUSDT]
	params := resource.DynamicEnergyParams{CurrentCycle: 1}
	factor := resource.ContractEnergyState{UpdateCycle: 1, EnergyFactor: 34_000}
	bound, e := f.HistoricalZeroBudget()
	if e != nil || bound == nil || bound.TxID != f.Block.Transactions[125].TxID || bound.Price != price || bound.Liquid != balances[bound.Owner] {
		t.Fatalf("unbound fault inputs: %+v %v", bound, e)
	}
	var conditional, verified []map[string]any
	for i, c := range h.Cases {
		signed := b.Transactions[c.Index]
		var call core.TriggerSmartContract
		if e = signed.RawData.Contract[0].Parameter.UnmarshalTo(&call); e != nil {
			t.Fatal(e)
		}
		tx := Tx{Type: "TriggerSmartContract", Owner: c.Owner, Contract: historicalUSDT, Data: hex.EncodeToString(call.Data), FeeLimit: signed.RawData.FeeLimit, TxID: c.TxID}
		chain := receipts[c.TxID]
		msg, e := hex.DecodeString(chain.ResMessageHex)
		if e != nil || string(msg) != "Not enough energy for 'PUSH1' operation executing: curInvokeEnergyLimit[0], curOpEnergy[3], penaltyEnergy[10], usedEnergy[0]" || chain.Result != "OUT_OF_ENERGY" || chain.EnergyPenaltyTotal != nil || len(chain.Logs) != 0 || chain.NetUsage != 345 || chain.Fee != 0 {
			t.Fatalf("unexpected independently archived fault: %s %+v", msg, chain)
		}
		// These resource stocks and normalized rate globals are controls. Neither the actual budget
		// nor the actual caller stake is passed from the receipt to either engine.
		type scenario struct {
			caller, origin, limit int64
			pc                    int
		}
		caller := int64(0) // conditional model, except when both bound and signed owner match below
		eligible := c.TxID == bound.TxID && c.Index == bound.Index && c.Owner == bound.Owner
		if eligible {
			caller = bound.CallerStake
		}
		cases := []scenario{{caller, 0, 0, 0}, {caller, 10_000, 0, 0}}
		if eligible {
			cases = append(cases, scenario{caller, policy.OriginEnergyLimit, 0, 0})
		}
		if i == 0 {
			cases = append(cases, scenario{1, 10_000, 3, 0}, scenario{3, 10_000, 10, 0}, scenario{4, 10_000, 13, 2}, scenario{5, 10_000, 16, 2}, scenario{4, 0, 4, 0})
		}
		for _, m := range cases {
			w := World{Version: f.Block.Version, Block: Block{Number: f.Block.Number, Timestamp: f.Block.Timestamp, Witness: f.Block.WitnessAddress},
				Accounts:     map[string]Account{c.Owner: {Balance: balances[c.Owner], EnergyStake: m.caller * 1_000_000}, historicalUSDT: {Balance: captured.Balance, Code: captured.Code, Storage: captured.Storage, Contract: &policy}, historicalOrigin: {EnergyStake: m.origin * 1_000_000}},
				DynamicProps: DynamicProps{EnergyFee: price, TotalEnergyCurrentLimit: 1, TotalEnergyWeight: 1}, DynamicEnergy: &params, ContractEnergy: map[string]resource.ContractEnergyState{historicalUSDT: factor}}
			got, e := Execute(w, tx)
			if e != nil {
				t.Fatal(e)
			}
			if got.Result != "OUT_OF_ENERGY" || got.EnergyLimit != m.limit || got.EnergyUsed != m.limit || got.FaultPC != m.pc || got.FaultOp != "60" || got.EnergyFee != 0 || got.Return != "" || len(got.Logs) != 0 || storageSlotCount(got.StorageWrites) != 0 {
				t.Fatalf("fault %d, model %+v: Go %s limit=%d used=%d fault=%d/%s fee=%d", c.Index, m, got.Result, got.EnergyLimit, got.EnergyUsed, got.FaultPC, got.FaultOp, got.EnergyFee)
			}
			st := state.New(db.NewDatabase(db.NewMemKV()))
			for name, a := range w.Accounts {
				k, _ := hex.DecodeString(name)
				acc := &core.Account{Address: k, Balance: a.Balance, AccountResource: &core.Account_AccountResource{FrozenBalanceForEnergy: &core.Account_Frozen{FrozenBalance: a.EnergyStake}}}
				if e = st.Accounts.Put(acc); e != nil {
					t.Fatal(e)
				}
			}
			if e = st.Contracts.PutMetadata(&core.SmartContract{ContractAddress: addr, OriginAddress: origin, ConsumeUserResourcePercent: policy.ConsumeUserResourcePercent, OriginEnergyLimit: policy.OriginEnergyLimit}); e != nil {
				t.Fatal(e)
			}
			code, _ := hex.DecodeString(captured.Code)
			if e = st.Contracts.PutCode(addr, code); e != nil {
				t.Fatal(e)
			}
			for k, v := range map[string]int64{"ENERGY_FEE": price, "TOTAL_ENERGY_CURRENT_LIMIT": 1, "TOTAL_ENERGY_WEIGHT": 1} {
				if e = st.Properties.PutInt64([]byte(k), v); e != nil {
					t.Fatal(e)
				}
			}
			if e = st.Properties.SaveLatestBlockHeaderTimestamp(f.ParentHeader.Timestamp); e != nil {
				t.Fatal(e)
			}
			if e = st.Properties.SaveDynamicEnergy(params); e != nil {
				t.Fatal(e)
			}
			if e = st.Contracts.PutEnergyState(addr, factor); e != nil {
				t.Fatal(e)
			}
			ar, e := actuator.Apply(st, signed, actuator.BlockContext{Number: f.Block.Number, Timestamp: f.Block.Timestamp, Version: f.Block.Version})
			if e != nil || len(ar.Receipts) != 1 {
				t.Fatalf("actor %d: %v", c.Index, e)
			}
			a := ar.Receipts[0]
			if a.Result != got.Result || !a.Reverted || a.EnergyLimit != got.EnergyLimit || a.FaultPC != got.FaultPC || a.FaultOp != 0x60 || a.Energy.EnergyUsageTotal != got.EnergyUsed || a.Energy.EnergyFee != got.EnergyFee || a.Energy.OriginEnergyUsage != got.OriginEnergyUsage || a.Energy.EnergyUsage != got.CallerEnergyUsage || a.Energy.EnergyPenaltyTotal != got.EnergyPenaltyTotal || len(a.Logs) != 0 || len(a.Return) != 0 || storageSlotCount(a.StorageWrites) != 0 {
				t.Fatalf("production fault/settlement differs: %+v %+v", a, got)
			}
			if java != nil {
				ref, e := java.Execute(w, tx)
				if e != nil {
					t.Fatal(e)
				}
				if diff := Diff(got, ref); len(diff) != 0 {
					t.Fatalf("case %d, model %+v: %+v (%s)", c.Index, m, diff, ref.VMError)
				}
				if m.caller == 0 && m.origin == 0 {
					if ref.VMError != string(msg) {
						t.Fatalf("case %d: JVM %q; on-chain %q", c.Index, ref.VMError, msg)
					}
					row := map[string]any{"index": c.Index, "txID": c.TxID, "caller": c.Owner, "liquidSun": balances[c.Owner], "buyableEnergy": balances[c.Owner] / price, "callerStakeEnergy": m.caller,
						"goBudget": got.EnergyLimit, "javaBudget": ref.EnergyLimit, "goFaultPC": got.FaultPC, "javaFaultPC": ref.FaultPC, "opcode": got.FaultOp, "onChainMessage": string(msg), "result": got.Result}
					if eligible {
						verified = append(verified, row)
					} else {
						conditional = append(conditional, row)
					}
				}
			}
		}
	}
	if java != nil && (len(verified) != 1 || len(conditional) != len(h.Cases)-1) {
		t.Fatal("incorrect verified/conditional fault split")
	}
	if path := os.Getenv("GOTRON_FAULT_REPORT"); java != nil && path != "" {
		doc := map[string]any{"targetBlock": f.Block.Number, "targetBlockID": f.Block.BlockID, "parentBlockID": h.ParentBlockID, "javaTronRevision": revision, "nativeTraceTransactions": len(h.Trace.Txs), "originHistoryTransactions": h.originTxCount(),
			"resourceTerms": policy, "liquidPriceSun": price, "conditionalFaultReproductions": conditional, "independentlyBoundFaults": verified, "historicalPrincipalBound": bound, "independentlyVerifiedInputs": []string{"two anchored native balances per caller and in-block balance operations", "signed deployment and confirmed outgoing deployer history", "code-bound first opcode and independent held-out energy factor"},
			"notVerified": []string{"the other six callers: zero available stake is a model; no raw account or historical recovery windows", "historical dynamic ContractState and parent-wide state", "bandwidth bill and whole-block execution"}}
		if e = writeMeteringReport(path, doc); e != nil {
			t.Fatal(e)
		}
	}
	t.Logf("signed fault #%d independently bound to a zero VM budget; first PUSH1 rolls back, %d other faults conditional", bound.Index, len(h.Cases)-1)
}

// The compatibility reference remains independently pinned. To sign off the
// historical cohort also execute it on the release that actually declares
// the target block's version, not a caller-supplied or arbitrary latest SHA.
func TestJavaOracleTargetV37ContractCohort(t *testing.T) {
	if os.Getenv("JTRON_TARGET_V37_INTEGRATION") != "1" {
		t.Skip("requires clean java-tron GreatVoyage-v4.8.2.2")
	}
	const revision = historicalV37Revision
	java, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer java.Close()
	requireReferenceRevision(t, java, revision)
	t.Run("storage-keys", func(t *testing.T) { checkCheckpointStorage(t, java, revision) })
	t.Run("hash-history", func(t *testing.T) { checkHistoryGetter(t, java) })
	t.Run("headers", func(t *testing.T) { checkMainnetHeaderAdmission(t, java, revision) })
	t.Run("bounded-approval", func(t *testing.T) { checkBoundedApproval(t, java) })
	t.Run("sweeps", func(t *testing.T) { checkSweeps(t, java, revision) })
	t.Run("permissions", func(t *testing.T) { checkPermissionAdmission(t, java) })
	t.Run("common-admission", func(t *testing.T) { checkCommonAdmission(t, java) })
	t.Run("rewards", func(t *testing.T) { checkRewardControls(t, java) })
	t.Run("transaction-index", func(t *testing.T) { checkHistoricalTxIndex(t, java) })
	t.Run("funded", func(t *testing.T) { checkMainnetMetering(t, java, revision) })
	t.Run("faults", func(t *testing.T) { checkMainnetFaultBudgets(t, java, revision) })
}
