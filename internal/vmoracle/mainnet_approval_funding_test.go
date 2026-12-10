package vmoracle

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// Both accounts were activated immediately before the target. Direct-history
// checks establish the signed grants and absence of outgoing stake/usage. A
// resource transfer through another contract would not appear in those pages.
func stableGrantInterval(i approvalInterval, actions map[string]indexedAction) error {
	control, holdout := i.accounts[0], i.accounts[1]
	// Conservatively reject even a rejected action touching either participant.
	for _, a := range actions {
		if a.From == control.Owner || a.To == control.Owner || a.From == holdout.Owner || a.To == holdout.Owner {
			return fmt.Errorf("indexed internal action involves a calibration participant")
		}
	}
	body := i.fixture.Block.Transactions
	for n := control.Index; n <= holdout.Index; n++ {
		tf := body[n]
		for _, a := range actions {
			if a.Root == tf.TxID {
				return fmt.Errorf("internal action in rate interval at %d", n)
			}
		}
		full, err := tf.BuildTx()
		if err != nil || len(full.GetRawData().GetContract()) != 1 {
			return fmt.Errorf("invalid signed operation at %d", n)
		}
		c := full.RawData.Contract[0]
		switch c.Type {
		case core.Transaction_Contract_TransferContract, core.Transaction_Contract_TransferAssetContract,
			core.Transaction_Contract_DelegateResourceContract, core.Transaction_Contract_UnDelegateResourceContract:
			// Transfer existing holdings or reassign existing weight; none freezes new TRX.
		case core.Transaction_Contract_TriggerSmartContract:
			var call core.TriggerSmartContract
			if c.Parameter.UnmarshalTo(&call) != nil || hex.EncodeToString(call.ContractAddress) != historicalUSDT || len(call.Data) != 68 || (hex.EncodeToString(call.Data[:4]) != "a9059cbb" && hex.EncodeToString(call.Data[:4]) != "095ea7b3") {
				return fmt.Errorf("unmodeled contract in rate interval at %d", n)
			}
		default:
			return fmt.Errorf("possibly weight-changing operation at %d: %s", n, c.Type)
		}
	}
	return nil
}

// Only the other account's caller-paid stake is an observation. If the rate
// were <=3.5 Energy/TRX, even its entire principal could not have paid this
// much. Leave one unit for rounding. Never infer an exact global denominator.
func stakeOnlyFloor(controlSUN, controlUsage, holderSUN, feeLimit, price int64) (int64, error) {
	if controlSUN <= 0 || controlSUN > math.MaxInt64/7 || holderSUN <= 0 || price <= 0 || feeLimit < 0 {
		return 0, fmt.Errorf("invalid principal/price")
	}
	if controlUsage <= controlSUN*7/2_000_000+1 {
		return 0, fmt.Errorf("control does not establish rate >7/2")
	}
	// Round principal down to whole TRX: conservative under both native weight formulas.
	return min(holderSUN/1_000_000*7/2, feeLimit/price), nil
}

func pureApprovalOp(op tvm.OpCode) bool {
	// Local pure arithmetic/stack/memory/storage/calldata/logs only. In particular
	// GAS, external account reads, calls, resource operations and creation are not allowed.
	return op <= tvm.KECCAK256 || op == tvm.ADDRESS || (op >= tvm.ORIGIN && op <= tvm.CODECOPY) ||
		(op >= tvm.POP && op <= tvm.MSIZE) || op == tvm.JUMPDEST || (op >= tvm.PUSH1 && op <= tvm.LOG4) || op == tvm.RETURN || op == tvm.CALLTOKENID || op == tvm.CALLTOKENVALUE
}

func TestMainnetContractBlockBoundedApproval(t *testing.T) { checkBoundedApproval(t, nil) }

func checkBoundedApproval(t *testing.T, java *OracleClient) {
	t.Helper()
	// Re-execute the signed deployment/ownership and verify the continuous
	// admin-event history behind words 2 and 10. Never trust a default zero.
	checkContractHistory(t, nil)
	i := verifiedApprovalInterval(t)
	actions := verifyApprovalActions(t, i)
	if len(actions) != 217 {
		t.Fatal("wrong lifetime action count")
	}
	if err := stableGrantInterval(i, actions); err != nil {
		t.Fatal(err)
	}
	f := i.fixture
	control, a := i.accounts[0], i.accounts[1]
	if control.Index != 110 || a.Index != 131 || control.Owner == a.Owner {
		t.Fatal("not a disjoint control")
	}
	id := f.Block.Transactions[a.Index].TxID
	w, tx, err := signedContractBlockWorld(f, id)
	if err != nil || tx.Owner != a.Owner || tx.Contract != historicalUSDT || w.DynamicEnergy != nil || f.ChainState != nil {
		t.Fatalf("wrong bounded input: %v", err)
	}
	ref := i.windows[len(i.windows)-1].Infos[control.Index]
	if ref.Receipt.Result != "SUCCESS" || ref.Receipt.Stake != ref.Receipt.Total || ref.Receipt.Fee != 0 || ref.Receipt.Origin != 0 {
		t.Fatal("not an independently staked control")
	}
	floor, err := stakeOnlyFloor(i.grantedSUN[control.Owner], ref.Receipt.Stake, i.grantedSUN[a.Owner], tx.FeeLimit, i.price)
	if err != nil || floor != 106_526 {
		t.Fatalf("stake-only lower bound %d: %v", floor, err)
	}
	key := approvalKey(t, a.Owner, tx.Data[32:72])
	amount := tx.Data[72:]
	zero := fmt.Sprintf("%064x", 0)
	token := w.Accounts[tx.Contract]
	if _, exists := token.Storage[key]; exists {
		t.Fatal("second allowance must come from verified history, not an inline oracle")
	}
	token.Storage[key] = zero
	var proof meteringWitness
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "test", "differential", "testdata", "contract_block_metering.json"))
	if err != nil || json.Unmarshal(raw, &proof) != nil {
		t.Fatal("missing independent transfer controls")
	}
	factor, _ := calibrateControls(t, f.Block, f.PreState, append(slices.Clone(f.Scope.ContractTxIDs), id), proof)
	meterWorld(&w, tx.Contract, factor)
	w.Block.ResourceParentTimestamp = &f.ParentHeader.Timestamp
	expectStorage := map[string]map[string]string{tx.Contract: {key: amount}}
	wantEvent := LogEntry{Address: tx.Contract, Data: amount, Topics: []string{hex.EncodeToString(crypto.Keccak256([]byte("Approval(address,address,uint256)"))), fmt.Sprintf("%064s", tx.Owner[2:]), tx.Data[8:72]}}
	var checks []Execution
	var readKeys []string
	for n, numerator := range []int64{7, 8} {
		// These are modeled rate points, NOT mainnet global stocks. The first
		// additionally removes ALL spendable liquid and models zero sponsor stake.
		w.DynamicProps = DynamicProps{TotalEnergyCurrentLimit: numerator * 20_000_000_000, TotalEnergyWeight: 40_000_000_000, SupportUnfreezeDelay: true, EnergyFee: i.price}
		owner := Account{AcquiredDelegatedV2Energy: i.grantedSUN[a.Owner]}
		if n != 0 {
			owner.Balance = *a.Balances[0].Balance
		}
		w.Accounts[a.Owner] = owner
		seen := map[string]bool{}
		result, err := executeObserved(w, tx, func(depth, pc int, op tvm.OpCode, _ uint64) {
			if depth != 0 || !pureApprovalOp(op) {
				t.Fatalf("external or budget-dependent opcode %x at %d", byte(op), pc)
			}
		}, func(addr []byte, slot [32]byte) {
			k := hex.EncodeToString(slot[:])
			_, exists := token.Storage[k]
			if hex.EncodeToString(addr) != tx.Contract || !exists {
				t.Fatalf("unbound storage read %x/%s", addr, k)
			}
			seen[k] = true
		})
		var differences []Divergence
		diffLogs(&differences, result.Logs, []LogEntry{wantEvent})
		if err != nil || !seen[key] || result.Result != "SUCCESS" || result.Return != fmt.Sprintf("%064x", 1) || result.EnergyUsed <= 0 || result.EnergyUsed > floor || result.EnergyLimit < floor || len(differences) != 0 || !equalOracleStorage(result.StorageWrites, expectStorage) {
			t.Fatalf("bounded VM approval mismatched: limit=%d used=%d reads=%v diffs=%v err=%v", result.EnergyLimit, result.EnergyUsed, seen, differences, err)
		}
		if java != nil {
			v, err := java.Execute(w, tx)
			if err != nil {
				t.Fatal(err)
			}
			if differences = Diff(result, v); len(differences) != 0 {
				t.Fatalf("target-release JVM at modeled rate %d/2: %+v; JVM %s", numerator, differences, v.VMError)
			}
		}
		keys := slices.Sorted(maps.Keys(seen))
		if !slices.Equal(keys, []string{word256(2), word256(10), key}) {
			t.Fatalf("unexpected read set for the historical approve: %v", keys)
		}
		if n == 0 {
			readKeys = keys
		} else if !slices.Equal(readKeys, keys) {
			t.Fatal("budget changed storage reads")
		}
		checks = append(checks, result)
	}
	// Consult the held-out receipt only AFTER constructing and executing both worlds.
	receipts, _, err := f.ResolvedReceipts()
	if err != nil {
		t.Fatal(err)
	}
	chain := receipts[id]
	if chain.EnergyPenaltyTotal == nil || len(chain.Logs) != 1 || !slices.Equal(chain.ContractResult, []string{checks[0].Return}) || chain.Logs[0].Address != wantEvent.Address[2:] || !slices.Equal(chain.Logs[0].Topics, wantEvent.Topics) || chain.Logs[0].Data != wantEvent.Data {
		t.Fatal("held-out receipt event or return differs")
	}
	for _, r := range checks {
		if r.Result != chain.Result || r.EnergyUsed != chain.EnergyUsageTotal || r.EnergyPenaltyTotal != *chain.EnergyPenaltyTotal || !maps.Equal(r.StorageWrites[tx.Contract], expectStorage[tx.Contract]) {
			t.Fatal("held-out execution or meter differs")
		}
	}
	if checks[0].EnergyLimit >= checks[1].EnergyLimit {
		t.Fatal("controls did not vary available budget")
	}
	if path := os.Getenv("GOTRON_APPROVAL_FUNDING_REPORT"); java != nil && path != "" {
		report := map[string]any{
			"height": f.Block.Number, "blockID": f.Block.BlockID, "parent": f.Block.ParentHash, "index": a.Index, "txID": id,
			"referenceRevision": historicalV37Revision, "intervalBlocks": len(i.windows), "signedTransactionsInInterval": 3_148, "twoSourceInternalActions": len(actions),
			"controlTxID": ref.ID, "controlPrincipalSUN": i.grantedSUN[control.Owner], "controlCallerStakedUsage": ref.Receipt.Stake, "callerPrincipalSUN": i.grantedSUN[a.Owner],
			"stakeOnlyLowerBound": floor, "modeledVMLimits": []int64{checks[0].EnergyLimit, checks[1].EnergyLimit}, "factorFromSeparateTransfers": factor,
			"base": checks[0].EnergyUsed - checks[0].EnergyPenaltyTotal, "penalty": checks[0].EnergyPenaltyTotal, "total": checks[0].EnergyUsed,
			"return": checks[0].Return, "event": checks[0].Logs[0], "reads": readKeys, "derivedWrites": checks[0].StorageWrites,
			"assumption":  "both published indexes include internal actions in their closed ranges; they can share upstream data",
			"notVerified": []string{"historical global stocks or exact available quota", "raw parent/post state and allowance row", "payer split, full bandwidth/fee execution", "this transaction in the ordered Manager or the whole block"},
		}
		if err := writeMeteringReport(path, report); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("#%d: signed principal=%d SUN; stake-only floor=%d; modeled caps=%d/%d; base=%d penalty=%d total=%d; allowance=%s; JVM=%t (no historical payer/stock or full-block claim)", a.Index, i.grantedSUN[a.Owner], floor, checks[0].EnergyLimit, checks[1].EnergyLimit, checks[0].EnergyUsed-checks[0].EnergyPenaltyTotal, checks[0].EnergyPenaltyTotal, checks[0].EnergyUsed, key, java != nil)
}

func TestMainnetContractBlockFundingGuardrails(t *testing.T) {
	i := verifiedApprovalInterval(t)
	actions := verifyApprovalActions(t, i)
	t.Run("an agreement between indexes is not proof of no contact", func(t *testing.T) {
		changed := maps.Clone(actions)
		for k, r := range changed {
			r.To = i.accounts[1].Owner
			changed[k] = r
			break
		}
		if stableGrantInterval(i, changed) == nil {
			t.Fatal("accepted internal receipt by the holder")
		}
	})
	t.Run("a sibling internal action between observations invalidates rate", func(t *testing.T) {
		changed := maps.Clone(actions)
		for k, r := range changed {
			r.Root = i.fixture.Block.Transactions[120].TxID
			changed[k] = r
			break
		}
		if stableGrantInterval(i, changed) == nil {
			t.Fatal("ignored intervening internal action")
		}
	})
	t.Run("unmodeled signed operation cannot carry rate forward", func(t *testing.T) {
		for _, window := range i.windows {
			for _, tf := range window.Block.Transactions {
				tx, err := tf.BuildTx()
				if err != nil {
					t.Fatal(err)
				}
				kind := tx.RawData.Contract[0].Type
				if kind != core.Transaction_Contract_FreezeBalanceV2Contract && kind != core.Transaction_Contract_UnfreezeBalanceV2Contract {
					continue
				}
				f := *i.fixture
				f.Block.Transactions = slices.Clone(f.Block.Transactions)
				f.Block.Transactions[120] = tf
				other := i
				other.fixture = &f
				if stableGrantInterval(other, actions) == nil {
					t.Fatal("accepted change in total network weight")
				}
				return
			}
		}
		t.Fatal("missing real stake-changing negative control")
	})
	// 28,401 TRX * 3.5 gives 99,403.5. Exactly the floor, and one
	// additional rounding unit, do not qualify; the next unit does.
	for _, v := range []struct {
		usage, fee int64
		good       bool
		floor      int64
	}{
		{99403, 150_000_000, false, 0}, {99404, 150_000_000, false, 0}, {99405, 150_000_000, true, 106526},
		{99764, 10_652_599, true, 106525}, {99764, 10_652_600, true, 106526},
	} {
		f, e := stakeOnlyFloor(28_401_000_000, v.usage, 30_436_881_227, v.fee, 100)
		if (e == nil) != v.good || f != v.floor {
			t.Errorf("usage %d feeLimit %d: floor=%d err=%v", v.usage, v.fee, f, e)
		}
	}
}
