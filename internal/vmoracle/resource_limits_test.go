package vmoracle

import (
	"os"
	"testing"

	"github.com/Redchar1992/go-tron/internal/replay"
)

// The JVM cases use VMActuator.getTotalEnergyLimit and ReceiptCapsule.payEnergyBill;
// no expected budget, split or quota is sent over the oracle protocol.
func TestMainnetContractBlockResourceLimits(t *testing.T) { checkReferenceLimits(t, nil) }
func TestJavaOracleMainnetContractBlockResourceLimits(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron")
	}
	j, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	requireMainnetReference(t, j)
	checkReferenceLimits(t, j)
}
func checkReferenceLimits(t *testing.T, j *OracleClient) {
	t.Helper()
	const caller = "410000000000000000000000000000000000000011"
	const origin = "410000000000000000000000000000000000000022"
	const callee = "410000000000000000000000000000000000000033"
	for _, c := range []struct {
		name                                                                                                       string
		block, balance, fee, stake, leftUsage, age, pct, cap, originStake, limit, used, deployer, callerUsed, burn int64
	}{
		{"float one below parent", 4727889, 1_000_000, 1_000_000, 2_000_000, 0, 0, 100, 0, 0, 10, 6, 0, 6, 0},
		{"float at parent", 4727890, 1_000_000, 1_000_000, 2_000_000, 0, 0, 100, 0, 0, 10, 6, 0, 6, 0},
		{"fixed first child", 4727891, 1_000_000, 1_000_000, 2_000_000, 0, 0, 100, 0, 0, 10000, 6, 0, 6, 0},
		{"below whole TRX", 86495208, 0, 10000, 999999, 0, 0, 100, 0, 0, 0, 0, 0, 0, 0},
		{"exact whole TRX", 86495208, 0, 10000, 1000000, 0, 0, 100, 0, 0, 10, 6, 0, 6, 0},
		{"above whole TRX", 86495208, 0, 10000, 1000001, 0, 0, 100, 0, 0, 10, 6, 0, 6, 0},
		// 100 available when fully recovered (ten whole TRX, ten energy each).
		{"window - 1", 86495208, 0, 20000, 10_000_000, 100, 9, 100, 0, 0, 90, 6, 0, 6, 0},
		{"window exact", 86495208, 0, 20000, 10_000_000, 100, 10, 100, 0, 0, 100, 6, 0, 6, 0},
		{"window + 1", 86495208, 0, 20000, 10_000_000, 100, 11, 100, 0, 0, 100, 6, 0, 6, 0},
		{"no caller stake; fully sponsored", 86495208, 0, 0, 0, 0, 0, 0, 0, 1_000_000, 10, 6, 6, 0, 0},
		{"round sponsor ratio down", 86495208, 200, 10000, 0, 0, 0, 30, 0, 1_000_000, 6, 6, 4, 0, 200},
		{"one below sponsor cap", 86495208, 300, 10000, 0, 0, 0, 50, 2, 1_000_000, 5, 5, 2, 0, 300},
		{"old sponsor cap ignored", 4727890, 300, 10000, 0, 0, 0, 50, 2, 1_000_000, 6, 6, 3, 0, 300},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &replay.PreContract{OriginAddress: origin, ConsumeUserResourcePercent: c.pct, OriginEnergyLimit: c.cap}
			w := World{Version: 32, Block: Block{Number: c.block, ResourceSlot: 10 + c.age}, DynamicProps: DynamicProps{TotalEnergyWeight: 1, TotalEnergyCurrentLimit: 10, EnergyFee: 100, SupportUnfreezeDelay: c.block > 4727890},
				Accounts: map[string]Account{caller: {Balance: c.balance, EnergyStake: c.stake, EnergyUsage: c.leftUsage, LatestConsumeSlot: 10, EnergyWindowSize: 10_000, EnergyWindowOptimized: true}, origin: {EnergyStake: c.originStake}, callee: {Code: "6001600200", Contract: p}}}
			tx := Tx{Type: "TriggerSmartContract", Owner: caller, Contract: callee, FeeLimit: c.fee}
			g, e := Execute(w, tx)
			if e != nil {
				t.Fatal(e)
			}
			status := "SUCCESS"
			if c.limit < 6 {
				status = "OUT_OF_ENERGY"
			}
			if g.Result != status || g.EnergyLimit != c.limit || g.EnergyUsed != c.used || g.OriginEnergyUsage != c.deployer || g.CallerEnergyUsage != c.callerUsed || g.EnergyFee != c.burn {
				t.Fatalf("Go %s limit/used/share/caller/burn=%d/%d/%d/%d/%d", g.Result, g.EnergyLimit, g.EnergyUsed, g.OriginEnergyUsage, g.CallerEnergyUsage, g.EnergyFee)
			}
			if j != nil {
				r, e := j.Execute(w, tx)
				if e != nil {
					t.Fatal(e)
				}
				if d := Diff(g, r); len(d) != 0 {
					t.Fatal(d)
				}
			}
		})
	}
}
