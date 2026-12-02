package vmoracle

import (
	"os"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/resource"
)

// This test calls the real java-tron VM/ContractStateCapsule, including its
// floating-point cycle transition, and checks the persisted usage as well as the bill.
func TestJavaOracleDynamicEnergy(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("set JTRON_ORACLE_INTEGRATION=1")
	}
	client, err := NewOracleClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	requireMainnetReference(t, client)
	for _, v := range []struct {
		name, code                   string
		current, last, usage, factor int64
	}{
		{"same cycle", "600060000100", 7, 7, 20, 3334},
		{"below threshold", "600060000100", 7, 6, 9, 10000},
		{"at threshold", "600060000100", 7, 6, 10, 10000},
		{"above threshold", "600060000100", 7, 6, 11, 10000},
		{"skip two cycles", "600060000100", 7, 4, 11, 10000},
		{"three decays off integer boundary", "600060000100", 7, 4, 9, 14001},
		{"many inactive cycles", "600060000100", 177, 4, 11, 10000},
		{"revert", "60006000fd", 7, 7, 11, 34000},
		{"fault", "6000fe", 7, 7, 11, 34000},
	} {
		t.Run(v.name, func(t *testing.T) {
			w, tx := baseWorld(v.code, 0, 0, 0)
			w.DynamicEnergy = &resource.DynamicEnergyParams{CurrentCycle: v.current, Threshold: 10, IncreaseFactor: 2000, MaxFactor: 34000}
			w.ContractEnergy = map[string]resource.ContractEnergyState{tx.Contract: {EnergyUsage: v.usage, EnergyFactor: v.factor, UpdateCycle: v.last}}
			a, err := Execute(w, tx)
			if err != nil {
				t.Fatal(err)
			}
			b, err := client.Execute(w, tx)
			if err != nil {
				t.Fatal(err)
			}
			if d := Diff(a, b); len(d) > 0 {
				t.Fatalf("dynamic-energy diff: %+v\nGo=%+v\nJava=%+v", d, a, b)
			}
		})
	}
	// The child's reserve is not a second opcode charge. STATICCALL uses the
	// child's context, DELEGATECALL/CALLCODE keep the caller's, and a failed
	// child still contributes a penalty but no committed usage.
	dest := hexAddr(0x13)
	precompile := "41" + strings.Repeat("00", 19) + "04" // identity
	for _, v := range []struct{ name, op, address, child string }{
		{"static", "fa", dest, "600060000100"}, {"delegate", "f4", dest, "600060000100"},
		{"callcode", "f2", dest, "600060000100"}, {"call", "f1", dest, "600060000100"},
		{"child reverts", "fa", dest, "60006000fd"}, {"child faults", "fa", dest, "6000fe"},
		{"precompile", "fa", precompile, ""},
	} {
		t.Run(v.name, func(t *testing.T) {
			stack := "6000600060006000"
			if v.op == "f1" || v.op == "f2" {
				stack += "6000"
			}
			w, tx := baseWorld(stack+"73"+v.address[2:]+"6064"+v.op+"00", 0, 0, 0)
			if v.child != "" {
				w.Accounts[v.address] = Account{Code: v.child}
			}
			w.DynamicEnergy = &resource.DynamicEnergyParams{CurrentCycle: 7}
			w.ContractEnergy = map[string]resource.ContractEnergyState{tx.Contract: {EnergyFactor: 5000, UpdateCycle: 7}, v.address: {EnergyFactor: 20000, UpdateCycle: 7}}
			a, err := Execute(w, tx)
			if err != nil {
				t.Fatal(err)
			}
			b, err := client.Execute(w, tx)
			if err != nil {
				t.Fatal(err)
			}
			if d := Diff(a, b); len(d) > 0 {
				t.Fatalf("nested dynamic-energy diff: %+v; Go=%+v Java=%+v", d, a, b)
			}
		})
	}
}
