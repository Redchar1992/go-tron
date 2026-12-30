package node

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// An unsigned, synthetic native-format read set for the fee step. Full
// Manager admission is exercised separately with an existing signed control.
func activationSizeReadSet(t *testing.T, flags map[string][]byte, exists bool) (string, checkpoint.Anchor) {
	t.Helper()
	parent := mkBlock(t, 1, make([]byte, 32), 3000)
	id, err := block.ID(parent)
	if err != nil {
		t.Fatal(err)
	}
	anchor := checkpoint.Anchor{Number: 1, ID: hex.EncodeToString(id), Timestamp: 3000}
	stores := nativeStores{}
	storeAnchor(t, stores, parent)
	for k, n := range map[string]int64{
		"ALLOW_HARDEN_RESOURCE_CALCULATION": 0,
		"ALLOW_CREATION_OF_CONTRACTS":       1, "FREE_NET_LIMIT": 5000, "TOTAL_NET_WEIGHT": 0, "TOTAL_NET_LIMIT": 1,
		"TRANSACTION_FEE": 10, "UNFREEZE_DELAY_DAYS": 0, "PUBLIC_NET_LIMIT": 5000, "PUBLIC_NET_USAGE": 0,
		"PUBLIC_NET_TIME": 0, "MEMO_FEE": 0, "ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		"CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT": 1_000_000, "CREATE_NEW_ACCOUNT_BANDWIDTH_RATE": 1,
		"CREATE_ACCOUNT_FEE": 100_000, burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
	} {
		stores.add("properties", []byte(k), n64(n))
	}
	for k, row := range flags {
		stores.add("properties", []byte(k), row)
	}
	stores.add("account", addrA, enc(t, &core.Account{Address: addrA, Balance: 2_000_000}))
	var target []byte
	if exists {
		target = enc(t, &core.Account{Address: addrC})
	}
	stores.add("account", addrC, target) // observed absence, not an unknown read
	points := map[string][]byte{}
	for store, rows := range stores {
		for k, row := range rows {
			points[store+":"+hex.EncodeToString([]byte(k))] = row
		}
	}
	pack := map[string]json.RawMessage{}
	for k, v := range map[string]any{
		"version": 1, "stateTip": anchor, "points": points, "completeAccountAssetPrefixes": map[string]any{},
	} {
		p, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		pack[k] = p
	}
	return writeControlReadSet(t, pack), anchor
}

func TestCheckpointActivationTxSizeEvidence(t *testing.T) {
	const limit = "MAX_CREATE_ACCOUNT_TX_SIZE"
	const opt = "CONSENSUS_LOGIC_OPTIMIZATION"
	makeFlags := func(optimization int64, value []byte, present bool) map[string][]byte {
		m := map[string][]byte{opt: n64(optimization)}
		if present {
			m[limit] = value
		}
		return m
	}
	// Keep the original fee-only inputs intact. Add separate complete
	// controls for the subsequent native creation step.
	atLimit := makeFlags(1, n64(1000), true)
	legacy := makeFlags(0, nil, false)
	atLimit["ALLOW_MULTI_SIGN"], legacy["ALLOW_MULTI_SIGN"] = n64(0), n64(0)
	for _, tc := range []struct {
		name, reason             string
		flags                    map[string][]byte
		n                        int
		pending, exists, readMax bool
		fault                    bool
	}{
		{"at native limit", "", makeFlags(1, n64(1000), true), 1000, false, false, true, false},
		{"below proposal lower endpoint", "invalid MAX_CREATE_ACCOUNT_TX_SIZE 499", makeFlags(1, n64(499), true), 700, false, false, true, false},
		{"above proposal upper endpoint", "invalid MAX_CREATE_ACCOUNT_TX_SIZE 10001", makeFlags(1, n64(10001), true), 700, false, false, true, false},
		{"native lower limit wins", "size 701 exceeds MAX_CREATE_ACCOUNT_TX_SIZE 700", makeFlags(1, n64(700), true), 701, false, false, true, false},
		{"key not exported", "unknown checkpoint point", makeFlags(1, nil, false), 1000, false, false, true, true},
		{"key observed absent", "key not found", makeFlags(1, nil, true), 1000, false, false, true, true},
		{"malformed native long", "property MAX_CREATE_ACCOUNT_TX_SIZE is not a long", makeFlags(1, []byte{0}, true), 1000, false, false, true, true},
		{"legacy create does not read the limit", "", makeFlags(0, nil, false), 1001, false, false, false, false},
		{"optimized transfer to existing account does not read the limit", "", makeFlags(1, nil, false), 1001, false, true, false, false},
		{"pending bound does not read the optimization row", "size 701 exceeds MAX_CREATE_ACCOUNT_TX_SIZE 700",
			map[string][]byte{limit: n64(700)}, 701, true, false, true, false},
		{"pending still requires native evidence", "unknown checkpoint point", map[string][]byte{}, 1000, true, false, true, true},
		{"at native limit with creation state", "", atLimit, 1000, false, false, true, false},
		{"legacy with creation state", "", legacy, 1001, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, anchor := activationSizeReadSet(t, tc.flags, tc.exists)
			m, src := openMemoFeeState(t, path, anchor)
			ledger, err := openFeeLedger(m.state.Properties, true)
			if err != nil {
				t.Fatal(err)
			}
			tx := transfer(t, addrA, addrC, 100)
			setActivationControlSize(t, tx, tc.n, true)
			var fee *bandwidth.Receipt
			if tc.pending {
				fee, err = m.applyTransactionFeeFor(tx, ledger, bandwidth.ResultPending)
			} else {
				fee, err = m.applyTransactionFee(tx, ledger)
			}
			if src.read["p/"+limit] != tc.readMax || src.read["p/"+opt] != (!tc.pending && !tc.exists) ||
				(src.Fault() != nil) != tc.fault {
				t.Fatalf("native activation read scope: limit=%t opt=%t sourceFault=%v, feeErr=%v",
					src.read["p/"+limit], src.read["p/"+opt], src.Fault(), err)
			}
			if tc.reason != "" {
				if err == nil || !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), limit) ||
					fee != nil || bal(t, m, addrA) != 2_000_000 || bal(t, m, addrC) != -1 ||
					memoFeeStocks(t, m) != [3]int64{20, 40, 60} || len(src.writes) != 0 {
					t.Fatalf("bad native evidence or size must reject without debit: %v", err)
				}
				if tc.fault {
					if _, e := src.Export(t.TempDir()); e == nil {
						t.Fatal("cannot export a verified read set after unknown/absent/malformed source")
					}
				}
				t.Logf("strict fee step rejected: size=%d readMAX=%t readOpt=%t sticky=%t: %v",
					tc.n, tc.readMax, src.read["p/"+opt], tc.fault, err)
				return
			}
			if err != nil || fee == nil {
				t.Fatalf("strict fee step: %v", err)
			}
			_, err = actuator.Apply(m.state, tx, actuator.BlockContext{Number: 2, Timestamp: 6000})
			if _, ok := tc.flags["ALLOW_MULTI_SIGN"]; !tc.exists && !ok {
				if err == nil || !strings.Contains(err.Error(), "ALLOW_MULTI_SIGN: unknown checkpoint point") ||
					src.Fault() == nil || fee.NetFee != 100_000 || fee.Fee != 1_100_000 ||
					bal(t, m, addrA) != 900_000 || bal(t, m, addrC) != -1 || len(src.writes) != 0 {
					t.Fatalf("fee step must pass but cannot prove creation: fee=%+v err=%v", fee, err)
				}
				t.Logf("original size %d admitted by fee step; creation stopped: %v", tc.n, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantA, wantFee, wantNet, wantStocks := int64(899_900), int64(1_100_000), int64(100_000), [3]int64{1_100_020, 40, 100_060}
			if tc.exists {
				wantA, wantFee, wantNet, wantStocks = 1_999_900, 0, 0, [3]int64{20, 40, 60}
			}
			row, err := checkpointTransaction(0, *fee, nil)
			if err != nil || bal(t, m, addrA) != wantA || bal(t, m, addrC) != 100 ||
				row.TotalFee != wantFee || row.NetFee != wantNet || row.MemoFee != 0 ||
				memoFeeStocks(t, m) != wantStocks || len(src.writes) != 0 || src.Verify() != nil {
				t.Fatalf("strict fee-step observation: %+v %v", row, err)
			}
			t.Logf("strict fee step only: size=%d readMAX=%t readOpt=%t A=%d C=100 netFee=%d totalFee=%d stocks=%v txID=%s",
				tc.n, tc.readMax, src.read["p/"+opt], wantA, row.NetFee, row.TotalFee, wantStocks, row.ID)
		})
	}
}
