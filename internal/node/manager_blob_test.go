package node

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const blobProposal = "ALLOW_TVM_BLOB"

func blobProgram(op byte) []byte {
	code := []byte{op}
	if op == 0x49 {
		code = []byte{0x60, 42, op}
	}
	return append(code, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
}

// The same candidate is simulated, then accepted. A VM fault is still
// billable; a dry run must not change the ledger or publish either sink.
func blobRun(t *testing.T, m *Manager, b *core.Block, result string, pc int, fault byte, want []byte, units int64) {
	t.Helper()
	rows, depth, head := trcState(t, m), m.db.Depth(), m.Head().ID
	balance := bal(t, m, addrA)
	storage, err := m.db.Scan([]byte("s/"))
	if err != nil {
		t.Fatal(err)
	}
	m.SetReceiptSink(func(int64, []*actuator.Receipt) { t.Error("published dry VM result") })
	m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { t.Error("published dry fees") })
	pre, err := m.simulateTransaction(b.Transactions[0], chainIDPending(m))
	m.SetReceiptSink(nil)
	m.SetFeeReceiptSink(nil)
	if err != nil || len(pre) != 1 || !reflect.DeepEqual(rows, trcState(t, m)) || depth != m.db.Depth() || !bytes.Equal(head, m.Head().ID) {
		t.Fatalf("simulation changed state or failed: %v", err)
	}
	check := func(stage string, r *actuator.Receipt, debit int64) {
		t.Helper()
		after := bal(t, m, addrA)
		t.Logf("stage=%s result=%s return=%x fault=%d/%02x reverted=%t base=%d used=%d fee=%d balance=%d->%d writes=%d changes=%d",
			stage, r.Result, r.Return, r.FaultPC, r.FaultOp, r.Reverted, r.BaseEnergy, r.Energy.EnergyUsageTotal, r.Energy.EnergyFee, balance, after, len(r.StorageWrites), len(r.StorageChanges))
		if r.Result != result || !bytes.Equal(r.Return, want) || r.FaultPC != pc || r.FaultOp != fault || r.Reverted != (fault != 0) ||
			r.BaseEnergy != units || r.Energy.EnergyUsageTotal != units || r.Energy.EnergyFee != units*100 || r.Energy.EnergyPenaltyTotal != 0 ||
			len(r.StorageWrites)+len(r.StorageChanges)+len(r.Logs) != 0 || balance-after != debit {
			t.Errorf("%s want %s:%x pc=%d op=%02x used=%d debit=%d", stage, result, want, pc, fault, units, debit)
		}
	}
	check("pre", pre[0], 0)
	check("block", chainIDReceipt(t, m, b), units*100)
	after, err := m.db.Scan([]byte("s/"))
	if err != nil || !reflect.DeepEqual(storage, after) || !bytes.Equal(m.Head().ID, historyOracle(t, b)) {
		t.Fatal("unexpected storage change or head")
	}
}

func TestManagerBlobMatrix(t *testing.T) {
	root, _ := chainIDRoot(t, "nile")
	for _, on := range []int64{0, 1} {
		for _, cancun := range []int64{0, 1} {
			for _, op := range []byte{0x49, 0x4a} {
				t.Run(fmt.Sprintf("blob%d-cancun%d-op%02x", on, cancun, op), func(t *testing.T) {
					m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
					if err := m.Start(root); err != nil {
						t.Fatal(err)
					}
					seedChainIDContract(t, m, blobProgram(op))
					for key, n := range map[string]int64{
						blobProposal: on, mcopyProposal: cancun, memoryProposal: 1, "ENERGY_FEE": 100,
					} {
						putMemoTestProperty(t, m.state.Properties, key, n)
					}
					b := chainIDTrigger(t, m, 37)
					// Three pushes, one adjusted MSTORE and one word.
					pc, cost := 0, int64(2+3*3+1+3)
					if op == 0x49 {
						pc, cost = 2, 3+3+3*3+1+3
					}
					if on == 0 {
						blobRun(t, m, b, "ILLEGAL_OPERATION", pc, op, nil, 100_000)
						return
					}
					blobRun(t, m, b, "SUCCESS", -1, 0, make([]byte, 32), cost)
				})
			}
		}
	}
}
