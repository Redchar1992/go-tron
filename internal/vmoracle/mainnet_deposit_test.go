package vmoracle

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Deliberately vary only the MODEL caller balance around the measured receipt.
// These are negative/boundary controls, never inputs to the historical run.
func checkDepositBudgets(t *testing.T, java *OracleClient, w World, tx Tx, signed *core.Transaction, ctx actuator.BlockContext, price int64) {
	t.Helper()
	const cost int64 = 129_929 + 14_689*200
	owner, _ := hex.DecodeString(tx.Owner)
	contract, _ := hex.DecodeString(tx.Contract)
	for _, budget := range []int64{cost - 1, cost, cost + 1} {
		w.Accounts[tx.Owner] = Account{Balance: budget * price}
		r, err := Execute(w, tx)
		if err != nil {
			t.Fatal(err)
		}
		st := state.New(db.NewDatabase(db.NewMemKV()))
		if err := st.Properties.PutInt64([]byte("ENERGY_FEE"), price); err != nil {
			t.Fatal(err)
		}
		if err := st.Accounts.Put(&core.Account{Address: owner, Balance: budget * price}); err != nil {
			t.Fatal(err)
		}
		x, err := actuator.Apply(st, signed, ctx)
		if err != nil || len(x.Receipts) != 1 {
			t.Fatalf("budget %d: %v", budget, err)
		}
		ar := x.Receipts[0]
		payer, err := st.Accounts.Get(owner)
		if err != nil || payer.GetBalance() != (budget-min(cost, budget))*price {
			t.Fatalf("budget %d: caller balance after deposit = %d (%v)", budget, payer.GetBalance(), err)
		}
		exists, err := st.Contracts.Has(contract)
		if err != nil {
			t.Fatal(err)
		}
		status := "SUCCESS"
		if budget < cost {
			status = "OUT_OF_ENERGY"
		}
		if r.Result != status || ar.Result != status || exists != (budget >= cost) || r.EnergyUsed != min(cost, budget) ||
			ar.Energy.EnergyUsageTotal != r.EnergyUsed || ar.Energy.EnergyFee != r.EnergyFee || r.EnergyPenaltyTotal != 0 || !equalOracleStorage(r.StorageWrites, ar.StorageWrites) {
			t.Fatalf("budget %d: result=%s total=%d stored=%t", budget, r.Result, r.EnergyUsed, exists)
		}
		if budget < cost && (r.FaultPC != -1 || r.FaultOp != "" || r.CreatedAddress != "" || storageSlotCount(r.StorageWrites) != 0 || r.DeployedCode != "" || !ar.Reverted) {
			t.Fatalf("failed deposit retained state or attributed an opcode")
		}
		if java != nil {
			ref, err := java.Execute(w, tx)
			if err != nil {
				t.Fatal(err)
			}
			if diffs := Diff(r, ref); len(diffs) != 0 {
				var fields []string
				for _, d := range diffs {
					fields = append(fields, d.Field)
				}
				t.Fatalf("budget %d: java mismatch %s; Go %s/%d/%d/%s, java %s/%d/%d/%s (%s)", budget, strings.Join(fields, ","), r.Result, r.EnergyUsed, r.FaultPC, r.FaultOp, ref.Result, ref.EnergyUsed, ref.FaultPC, ref.FaultOp, ref.VMError)
			}
		}
	}
	t.Log("original constructor: one energy short rolls back code and storage; exact/+1 persist the same runtime")
}
