package node

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// The fee + actuator sub-step on small, authored native-format read sets,
// not full header/transaction admission or an independent native child.
func nativeRecipientReadSet(t *testing.T, extra nativeStores) (string, checkpoint.Anchor) {
	t.Helper()
	parent := mkBlock(t, 1, make([]byte, 32), 3000)
	id, err := block.ID(parent)
	if err != nil {
		t.Fatal(err)
	}
	anchor := checkpoint.Anchor{Number: 1, ID: hex.EncodeToString(id), Timestamp: 3000}
	s := nativeStores{}
	storeAnchor(t, s, parent)
	for k, n := range map[string]int64{
		"ALLOW_HARDEN_RESOURCE_CALCULATION": 0,
		"ALLOW_CREATION_OF_CONTRACTS":       1, "FREE_NET_LIMIT": 5000, "TOTAL_NET_WEIGHT": 0, "TOTAL_NET_LIMIT": 1,
		"TRANSACTION_FEE": 10, "UNFREEZE_DELAY_DAYS": 0, "PUBLIC_NET_LIMIT": 5000, "PUBLIC_NET_USAGE": 0,
		"PUBLIC_NET_TIME": 0, "ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		"CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT": 1_000_000, "CREATE_NEW_ACCOUNT_BANDWIDTH_RATE": 1,
		"CREATE_ACCOUNT_FEE": 100_000, "CONSENSUS_LOGIC_OPTIMIZATION": 0, " ALLOW_SAME_TOKEN_NAME": 1,
		burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
	} {
		s.add("properties", []byte(k), n64(n))
	}
	s.add("account", addrA, enc(t, &core.Account{
		Address: addrA, Balance: 2_000_000, AssetV2: map[string]int64{nativeTestAsset: 100},
	}))
	s.add("asset-issue-v2", []byte(nativeTestAsset), enc(t, &core.AssetIssueContract{
		Id: nativeTestAsset, Name: []byte("X"), OwnerAddress: addrA,
	}))
	for store, values := range extra {
		for key, value := range values {
			s.add(store, []byte(key), value)
		}
	}
	points := map[string][]byte{}
	for store, values := range s {
		for key, value := range values {
			points[store+":"+hex.EncodeToString([]byte(key))] = value
		}
	}
	pack := map[string]json.RawMessage{}
	for key, value := range map[string]any{
		"version": 1, "stateTip": anchor, "points": points, "completeAccountAssetPrefixes": map[string]any{},
	} {
		p, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		pack[key] = p
	}
	return writeControlReadSet(t, pack), anchor
}

func TestCheckpointNativeRecipientEvidence(t *testing.T) {
	normal := enc(t, &core.Account{Address: addrB, Balance: 7})
	contract := enc(t, &core.Account{Address: addrB, Balance: 7, Type: core.AccountType_Contract})
	badAddress := enc(t, &core.Account{Address: addrC, Balance: 7})
	v0 := enc(t, &core.SmartContract{ContractAddress: addrB})
	v1 := enc(t, &core.SmartContract{ContractAddress: addrB, Version: 1})
	badContractAddress := enc(t, &core.SmartContract{ContractAddress: addrC})
	invalid := []byte{0xff}
	f0 := map[string][]byte{nativeTestForbid: n64(0)}
	f1 := map[string][]byte{nativeTestForbid: n64(1)}
	f0e0 := map[string][]byte{nativeTestForbid: n64(0), nativeTestCompat: n64(0)}
	f0e1 := map[string][]byte{nativeTestForbid: n64(0), nativeTestCompat: n64(1)}
	to := func(row []byte) map[string][]byte { return map[string][]byte{string(addrB): row} }
	for _, tc := range []struct {
		name, reason, reads  string // reads lists F, E and M in dependency order
		account, flags, meta map[string][]byte
		asset, fault         bool
	}{
		{"ordinary ignores both flags and metadata", "", "", to(normal), nil, nil, false, false},
		{"proved absent account activates", "ALLOW_MULTI_SIGN: unknown checkpoint point", "", to(nil), nil, nil, false, true},
		{"proved absent with creation state", "", "", to(nil), map[string][]byte{"ALLOW_MULTI_SIGN": n64(0)}, nil, false, false},
		{"unknown account does not activate", "unknown checkpoint point account:", "", nil, nil, nil, false, true},
		{"bad account bytes do not activate", "invalid wire-format", "", to(invalid), nil, nil, false, true},
		{"wrong account identity does not activate", "account capsule address mismatch", "", to(badAddress), nil, nil, false, true},
		{"missing F evidence", "required historical property FORBID_TRANSFER_TO_CONTRACT: unknown checkpoint point", "F", to(contract), nil, nil, false, true},
		{"observed absent F", "required historical property FORBID_TRANSFER_TO_CONTRACT: db: key not found", "F",
			to(contract), map[string][]byte{nativeTestForbid: nil}, nil, false, true},
		{"malformed F", "property FORBID_TRANSFER_TO_CONTRACT is not a long", "F",
			to(contract), map[string][]byte{nativeTestForbid: invalid}, nil, false, true},
		{"invalid F value", "invalid FORBID_TRANSFER_TO_CONTRACT 2", "F",
			to(contract), map[string][]byte{nativeTestForbid: n64(2)}, nil, false, false},
		{"F rejects before reading E or metadata", "forbidden by FORBID_TRANSFER_TO_CONTRACT", "F", to(contract), f1, nil, false, false},
		{"historical contract needs no metadata", "", "FE", to(contract), f0e0, nil, false, false},
		{"missing E evidence", "required historical property ALLOW_TVM_COMPATIBLE_EVM: unknown checkpoint point", "FE", to(contract), f0, nil, false, true},
		{"malformed E", "property ALLOW_TVM_COMPATIBLE_EVM is not a long", "FE",
			to(contract), map[string][]byte{nativeTestForbid: n64(0), nativeTestCompat: invalid}, nil, false, true},
		{"TRX contract version zero", "", "FEM", to(contract), f0e1, to(v0), false, false},
		{"TRX contract version one", "version 1 forbidden", "FEM", to(contract), f0e1, to(v1), false, false},
		{"unknown required metadata", "unknown checkpoint point contract:", "FEM", to(contract), f0e1, nil, false, true},
		{"observed absent required metadata", "missing contract metadata", "FEM", to(contract), f0e1, to(nil), false, false},
		{"malformed required metadata", "invalid wire-format", "FEM", to(contract), f0e1, to(invalid), false, true},
		{"wrong metadata identity", "contract capsule address mismatch", "FEM", to(contract), f0e1, to(badContractAddress), false, true},
		{"TRC10 only needs F", "", "F", to(contract), f0, nil, true, false},
		{"TRC10 forbidden", "forbidden by FORBID_TRANSFER_TO_CONTRACT", "F", to(contract), f1, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, anchor := nativeRecipientReadSet(t, nativeStores{"account": tc.account, "properties": tc.flags, "contract": tc.meta})
			snap, err := checkpoint.Open(path, anchor)
			if err != nil {
				t.Fatal(err)
			}
			defer snap.Close()
			src := &checkpointOverlay{Snapshot: snap, read: map[string]bool{}, writes: map[string]db.Mutation{}}
			m := NewManager(db.NewDatabase(src), 0)
			m.checkpointAdmission = true
			pool, err := m.state.Properties.PublicBandwidth()
			if err != nil {
				t.Fatal(err)
			}
			m.db.BuildSession()
			active := true
			defer func() {
				if active {
					m.db.Revoke()
				}
			}()
			ledger, err := openFeeLedger(m.state.Properties, true)
			if err != nil {
				t.Fatal(err)
			}
			tx := transfer(t, addrA, addrB, 100)
			if tc.asset {
				tx = nativeAssetTransfer(t, addrB, 40)
			}
			stage := "fee plan"
			fee, err := m.applyTransactionFee(tx, ledger)
			if err == nil {
				stage = "actuator"
				_, err = actuator.Apply(m.state, tx, actuator.BlockContext{Number: 2, Timestamp: 6000})
			}
			reads := ""
			for _, q := range []struct{ name, key string }{
				{"F", "p/" + nativeTestForbid}, {"E", "p/" + nativeTestCompat}, {"M", "m/" + string(addrB)},
			} {
				if src.read[q.key] {
					reads += q.name
				}
			}
			if reads != tc.reads || src.read["c/"+string(addrB)] || (src.Fault() != nil) != tc.fault {
				t.Fatalf("recipient dependencies=%q, fault=%v, error=%v", reads, src.Fault(), err)
			}
			if tc.reason != "" {
				if err == nil || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("want %q at %s, got %v", tc.reason, stage, err)
				}
				m.db.Revoke()
				active = false
				a, ea := m.state.Accounts.Get(addrA)
				afterPool, ep := m.state.Properties.PublicBandwidth()
				if ea != nil || ep != nil || a.GetBalance() != 2_000_000 || a.GetAssetV2()[nativeTestAsset] != 100 ||
					a.GetFreeNetUsage() != 0 || afterPool != pool || memoFeeStocks(t, m) != [3]int64{20, 40, 60} ||
					len(src.writes) != 0 {
					t.Fatal("rejected sub-step retained tentative fees or wrote to parent")
				}
				t.Logf("strict sub-step rejected at %s, reads=%q sticky=%t: %v", stage, reads, tc.fault, err)
				return
			}
			if err != nil || fee == nil {
				t.Fatalf("strict sub-step unexpectedly rejected at %s: %v", stage, err)
			}
			row, err := checkpointTransaction(0, *fee, nil)
			a, ea := m.state.Accounts.Get(addrA)
			b, eb := m.state.Accounts.Get(addrB)
			wantA, wantB, wantAssetA, wantAssetB, wantFee, wantNet := int64(1_999_900), int64(107), int64(100), int64(0), int64(0), int64(0)
			if tc.asset {
				wantA, wantB, wantAssetA, wantAssetB = 2_000_000, 7, 60, 40
			} else if tc.account[string(addrB)] == nil {
				wantA, wantB, wantFee, wantNet = 899_900, 100, 1_100_000, 100_000
			}
			if err != nil || ea != nil || eb != nil || a.GetBalance() != wantA || b.GetBalance() != wantB ||
				a.GetAssetV2()[nativeTestAsset] != wantAssetA || b.GetAssetV2()[nativeTestAsset] != wantAssetB ||
				row.TotalFee != wantFee || row.NetFee != wantNet || len(src.writes) != 0 {
				t.Fatalf("strict sub-step accounting: observation=%+v accounts=%v/%v error=%v", row, a, b, err)
			}
			if err := src.Verify(); err != nil {
				t.Fatal(err)
			}
			t.Logf("strict sub-step only, reads=%q A/B=%d/%d assets=%d/%d net=%d total=%d",
				reads, wantA, wantB, wantAssetA, wantAssetB, wantNet, wantFee)
		})
	}
}
