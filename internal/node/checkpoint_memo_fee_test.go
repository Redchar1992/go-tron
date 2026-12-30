package node

import (
	"encoding/hex"
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// Construct only native-format reads used by the fee + transfer path. This is
// not a block-admission fixture; it has no private keys or signatures.
func memoReadSet(t *testing.T, memo []byte, present bool) (string, checkpoint.Anchor) {
	t.Helper()
	parent := mkBlock(t, 1, make([]byte, 32), 3000)
	id, err := block.ID(parent)
	if err != nil {
		t.Fatal(err)
	}
	anchor := checkpoint.Anchor{Number: 1, ID: hex.EncodeToString(id), Timestamp: 3000}
	stores := nativeStores{}
	storeAnchor(t, stores, parent)
	for key, value := range map[string]int64{
		"ALLOW_HARDEN_RESOURCE_CALCULATION": 0,
		"ALLOW_TRANSACTION_FEE_POOL":        0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
		"ALLOW_CREATION_OF_CONTRACTS": 0, "FREE_NET_LIMIT": 600, "TOTAL_NET_LIMIT": 1,
		"TOTAL_NET_WEIGHT": 0, "TRANSACTION_FEE": 10, "UNFREEZE_DELAY_DAYS": 0,
		"PUBLIC_NET_LIMIT": 600, "PUBLIC_NET_USAGE": 0, "PUBLIC_NET_TIME": 0,
	} {
		stores.add("properties", []byte(key), n64(value))
	}
	if present {
		stores.add("properties", []byte("MEMO_FEE"), memo)
	}
	stores.add("account", addrA, enc(t, &core.Account{Address: addrA, Balance: 118}))
	stores.add("account", addrB, enc(t, &core.Account{Address: addrB}))
	points := make(map[string][]byte)
	for store, rows := range stores {
		for name, value := range rows {
			points[store+":"+hex.EncodeToString([]byte(name))] = value
		}
	}
	raw, err := json.Marshal(map[string]any{
		"version": 1, "stateTip": anchor, "points": points, "completeAccountAssetPrefixes": map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var pack map[string]json.RawMessage
	if err := json.Unmarshal(raw, &pack); err != nil {
		t.Fatal(err)
	}
	return writeControlReadSet(t, pack), anchor
}

func openMemoFeeState(t *testing.T, path string, anchor checkpoint.Anchor) (*Manager, *checkpointOverlay) {
	t.Helper()
	snap, err := checkpoint.Open(path, anchor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { snap.Close() })
	overlay := &checkpointOverlay{Snapshot: snap, read: map[string]bool{}, writes: map[string]db.Mutation{}}
	m := NewManager(db.NewDatabase(overlay), 0)
	m.checkpointAdmission = true // strict fee properties; do not run unsigned native admission
	m.db.BuildSession()
	t.Cleanup(func() { m.db.Revoke() })
	return m, overlay
}

func TestCheckpointMemoFeeReadSet(t *testing.T) {
	t.Run("strict fee step and observer on reopened read set", func(t *testing.T) {
		path, anchor := memoReadSet(t, n64(17), true)
		tx := memoTransfer(t, 100)
		run := func(t *testing.T, path string) (CheckpointTransaction, *checkpointOverlay) {
			t.Helper()
			m, src := openMemoFeeState(t, path, anchor)
			ledger, err := openFeeLedger(m.state.Properties, true)
			if err != nil {
				t.Fatal(err)
			}
			fee, err := m.applyTransactionFee(tx, ledger)
			if err != nil || fee == nil {
				t.Fatalf("strict fee step failed: %v", err)
			}
			if _, err := actuator.Apply(m.state, tx, actuator.BlockContext{Number: 2, Timestamp: 6000}); err != nil {
				t.Fatal(err)
			}
			row, err := checkpointTransaction(0, *fee, nil)
			if err != nil || row.ID != hex.EncodeToString(actuator.TxID(tx)) || row.State != "NATIVE" ||
				row.Owner != hex.EncodeToString(addrA) || row.MemoPayer != row.Owner || row.MemoFee != 17 ||
				row.NetFee != 0 || row.TotalFee != 17 || bal(t, m, addrA) != 1 ||
				bal(t, m, addrB) != 100 || memoFeeStocks(t, m) != [3]int64{37, 40, 60} || !src.read["p/MEMO_FEE"] {
				t.Fatalf("strict fee/observer mismatch: row=%+v err=%v", row, err)
			}
			if err := src.Verify(); err != nil {
				t.Fatal(err)
			}
			if len(src.writes) != 0 {
				t.Fatal("fee-step control must leave the read-only parent untouched")
			}
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("strict fee step only: A 118 -> 1, B 0 -> 100, stocks [20 40 60] -> [37 40 60], observation=%s", raw)
			return row, src
		}
		first, src := run(t, path)
		reopened, err := src.Export(t.TempDir())
		if err != nil || reopened == path {
			t.Fatalf("first canonical export should not replace the handcrafted input: %q %v", reopened, err)
		}
		second, reopenedSrc := run(t, reopened)
		if !reflect.DeepEqual(first, second) {
			t.Fatal("strict observation changed after reopening")
		}
		// The handcrafted JSON does not need to have the exporter's field order.
		// Check digest stability between two actual canonical exports instead.
		again, err := reopenedSrc.Export(t.TempDir())
		if err != nil || again == reopened || filepath.Base(again) != filepath.Base(reopened) {
			t.Fatalf("re-exported canonical read-set digest changed: %q %q %v", reopened, again, err)
		}
		t.Logf("reopened exact canonical read-set digest: %s", filepath.Base(reopened))
	})
	for _, tc := range []struct {
		name, want string
		data       []byte
		present    bool
		sticky     bool
	}{
		{"unknown omitted row", "unknown checkpoint point", nil, false, true},
		{"known absent row", "key not found", nil, true, true},
		{"bad width", "not a long", []byte{17}, true, true},
		{"negative rate", "negative MEMO_FEE", n64(-1), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, anchor := memoReadSet(t, tc.data, tc.present)
			m, src := openMemoFeeState(t, path, anchor)
			ledger, err := openFeeLedger(m.state.Properties, true)
			if err != nil {
				t.Fatal(err)
			}
			fee, err := m.applyTransactionFee(memoTransfer(t, 100), ledger)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "MEMO_FEE") ||
				fee != nil || !src.read["p/MEMO_FEE"] || (src.Fault() != nil) != tc.sticky ||
				bal(t, m, addrA) != 118 || bal(t, m, addrB) != 0 || memoFeeStocks(t, m) != [3]int64{20, 40, 60} {
				t.Fatalf("native checkpoint should fail without a receipt or debit, got %v", err)
			}
			if tc.sticky {
				if _, err := src.Export(t.TempDir()); err == nil {
					t.Fatal("cannot export an unverified set after a failed source read")
				}
			}
			t.Logf("strict input rejected: %v", err)
		})
	}
	for _, tc := range []struct {
		name    string
		present bool
	}{
		{"unused rate need not be in read set", false},
		{"pinned zero is not missing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, anchor := memoReadSet(t, n64(0), tc.present)
			m, src := openMemoFeeState(t, path, anchor)
			ledger, err := openFeeLedger(m.state.Properties, true)
			if err != nil {
				t.Fatal(err)
			}
			tx := transfer(t, addrA, addrB, 100)
			if tc.present {
				tx.RawData.Data = []byte("m")
			}
			fee, err := m.applyTransactionFee(tx, ledger)
			if err != nil || fee == nil || fee.MemoFee != 0 || fee.Fee != 0 ||
				src.read["p/MEMO_FEE"] != tc.present || src.Fault() != nil {
				t.Fatalf("wrong historical memo lookup: %+v %v", fee, err)
			}
		})
	}
}

func TestCheckpointMemoFeeCombinedTotalOverflow(t *testing.T) {
	fee := bandwidth.Receipt{Owner: addrA, MemoFee: math.MaxInt64, Fee: math.MaxInt64}
	vm := &actuator.Receipt{Energy: resource.Receipt{EnergyFee: 1}}
	if _, err := checkpointTransaction(3, fee, vm); err == nil ||
		!strings.Contains(err.Error(), "invalid total fee with energy at tx 3") {
		t.Fatalf("strict observation must not report a wrapped total fee: %v", err)
	}
}
