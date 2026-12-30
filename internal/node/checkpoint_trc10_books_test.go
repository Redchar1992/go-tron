package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Portable synthetic rows only. No unsupplied point means zero: in particular
// an absent account, a missing token ID and an omitted range are distinct.
func trc10ReadSet(t *testing.T, id bool, scenario string) (string, checkpoint.Anchor) {
	t.Helper()
	parent := mkBlock(t, 1, make([]byte, 32), 3000)
	hash, err := block.ID(parent)
	if err != nil {
		t.Fatal(err)
	}
	anchor := checkpoint.Anchor{Number: 1, ID: hex.EncodeToString(hash), Timestamp: 3000}
	s := nativeStores{}
	storeAnchor(t, s, parent)
	const mode = " ALLOW_SAME_TOKEN_NAME" // first byte is part of the native key
	for k, n := range map[string]int64{
		"ALLOW_HARDEN_RESOURCE_CALCULATION": 0,
		"ALLOW_CREATION_OF_CONTRACTS":       1, "FREE_NET_LIMIT": 5000, "TOTAL_NET_WEIGHT": 1, "TOTAL_NET_LIMIT": 100_000,
		"TRANSACTION_FEE": 10, "UNFREEZE_DELAY_DAYS": 0, "PUBLIC_NET_LIMIT": 5000, "PUBLIC_NET_USAGE": 0,
		"PUBLIC_NET_TIME": 0, "ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		"CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT": 1_000_000, "CREATE_NEW_ACCOUNT_BANDWIDTH_RATE": 1,
		"CREATE_ACCOUNT_FEE": 100_000, "CONSENSUS_LOGIC_OPTIMIZATION": 0,
		burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
	} {
		s.add("properties", []byte(k), n64(n))
	}
	prop := s["properties"]
	prop[mode] = n64(0)
	table, key := "asset-issue", "X"
	a := &core.Account{Address: addrA, Balance: 2_000_000, Asset: trcMap{"X": 100}, AssetV2: trcMap{trcID: 88}}
	c := &core.Account{Address: addrC, Asset: trcMap{"X": 7}, AssetV2: trcMap{trcID: 51}}
	if id {
		prop[mode] = n64(1)
		table, key = "asset-issue-v2", trcID
		a.Asset, a.AssetV2 = nil, trcMap{trcID: 100}
		c.Asset, c.AssetV2 = nil, trcMap{trcID: 7}
	}
	issue := &core.AssetIssueContract{OwnerAddress: addrB, Name: []byte("X"), Id: trcID}
	if scenario == "sponsor" || scenario == "missing_mirror" {
		issue.FreeAssetNetLimit, issue.PublicFreeAssetNetLimit = 5000, 5000
		s.add("account", addrB, enc(t, &core.Account{Address: addrB, Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}))
		if !id && scenario == "sponsor" {
			s.add("asset-issue-v2", []byte(trcID), enc(t, issue))
		}
	}
	s.add(table, []byte(key), enc(t, issue))
	ranges := map[string][]map[string][]byte{}
	prefix := func(addr []byte) string { return hex.EncodeToString(addr) }
	row := func(addr []byte, n int64) map[string][]byte {
		return map[string][]byte{"key": append(bytes.Clone(addr), trcID...), "value": n64(n)}
	}
	if strings.HasPrefix(scenario, "split_") {
		prop["ALLOW_ASSET_OPTIMIZATION"] = n64(1)
		a.AssetOptimized, c.AssetOptimized = true, true
		a.AssetV2, c.AssetV2 = nil, nil
		ranges[prefix(addrA)] = []map[string][]byte{row(addrA, 100)}
		ranges[prefix(addrC)] = []map[string][]byte{row(addrC, 7)}
	}
	switch scenario {
	case "mode_unknown":
		delete(prop, mode)
		prop["ALLOW_SAME_TOKEN_NAME"] = n64(1) // must not use this alias
	case "mode_absent":
		prop[mode] = nil
	case "mode_short":
		prop[mode] = []byte{0}
	case "issue_absent", "new_absent":
		s[table][key] = nil
	case "issue_unknown", "new_unknown":
		delete(s[table], key)
	case "bad_wire":
		s[table][key] = []byte{0xff}
	case "foreign":
		if id {
			issue.Id = "1002001"
		} else {
			issue.Name = []byte("Y")
		}
		s[table][key] = enc(t, issue)
	case "split_disabled":
		prop["ALLOW_ASSET_OPTIMIZATION"] = n64(0)
		a.AssetV2 = trcMap{trcID: 100}
		clear(ranges)
	case "split_inline":
		a.AssetV2 = trcMap{trcID: 100}
		c.AssetV2 = trcMap{trcID: 7}
		ranges[prefix(addrA)][0] = row(addrA, 1)
		ranges[prefix(addrC)][0] = row(addrC, 51)
	case "split_empty":
		ranges[prefix(addrC)] = []map[string][]byte{}
	case "split_flag_missing":
		delete(prop, "ALLOW_ASSET_OPTIMIZATION")
	case "split_flag_short":
		prop["ALLOW_ASSET_OPTIMIZATION"] = []byte{1}
	case "split_omitted":
		delete(ranges, prefix(addrC))
	case "split_null":
		ranges[prefix(addrC)] = nil
	case "split_foreign":
		ranges[prefix(addrC)][0] = row(addrA, 7)
	case "split_duplicate":
		ranges[prefix(addrC)] = append(ranges[prefix(addrC)], row(addrC, 8))
	case "split_bad_width":
		ranges[prefix(addrC)][0]["value"] = []byte{7}
	}
	s.add("account", addrA, enc(t, a))
	if strings.HasPrefix(scenario, "new") {
		s.add("account", addrC, nil)
		prop["ALLOW_MULTI_SIGN"] = n64(0)
	} else {
		s.add("account", addrC, enc(t, c))
	}
	points := map[string][]byte{}
	for store, rows := range s {
		for k, v := range rows {
			points[store+":"+hex.EncodeToString([]byte(k))] = v
		}
	}
	pack := map[string]json.RawMessage{}
	for k, v := range map[string]any{"version": 1, "stateTip": anchor, "points": points, "completeAccountAssetPrefixes": ranges} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		pack[k] = b
	}
	return writeControlReadSet(t, pack), anchor
}

// Unsigned fee/actuator/observation steps over a native-format read set;
// never stand these in for signed Manager.PushBlock admission or a child oracle.
func TestCheckpointTRC10Books(t *testing.T) {
	for _, mode := range []string{"name", "id"} {
		id := mode == "id"
		for _, tc := range []struct {
			label, reason string
			fault         bool
		}{
			{"inline", "", false}, {"new", "", false}, {"sponsor", "", false},
			{"mode_unknown", "unknown checkpoint point properties:", true},
			{"mode_absent", "key not found", true},
			{"mode_short", "ALLOW_SAME_TOKEN_NAME is not a long", true},
			{"issue_unknown", "unknown checkpoint point asset-issue", true},
			{"issue_absent", "key not found", false},
			{"bad_wire", "wire-format", true},
			{"foreign", "invalid native capsule", true},
			{"new_unknown", "unknown checkpoint point asset-issue", true},
			{"new_absent", "key not found", false},
			{"missing_mirror", "load V2 mirror", true},
			{"split_import", "", false}, {"split_empty", "", false}, {"split_inline", "", false}, {"split_disabled", "", false},
			{"split_flag_missing", "ALLOW_ASSET_OPTIMIZATION: unknown checkpoint point", true},
			{"split_flag_short", "ALLOW_ASSET_OPTIMIZATION is not a long", true},
			{"split_omitted", "unknown account-asset prefix", true},
			{"split_null", "unknown account-asset prefix", true},
			{"split_bad_width", "invalid or unordered native account-asset", true},
			{"split_foreign", "invalid or unordered native account-asset", true},
			{"split_duplicate", "invalid or unordered native account-asset", true},
		} {
			if (!id && strings.HasPrefix(tc.label, "split_")) || (id && tc.label == "missing_mirror") {
				continue
			}
			t.Run(mode+"/"+tc.label, func(t *testing.T) {
				tx := trcTx(t, id, 40)
				path, anchor := trc10ReadSet(t, id, tc.label)
				var first CheckpointTransaction
				var firstRaw string
				for pass := 0; pass < 2; pass++ {
					m, src := openMemoFeeState(t, path, anchor)
					m.db.BuildSession()
					ledger, err := openFeeLedger(m.state.Properties, true)
					if err != nil {
						t.Fatal(err)
					}
					fee, err := m.applyTransactionFee(tx, ledger)
					phase := "fee"
					creates := strings.HasPrefix(tc.label, "new")
					if creates && (err != nil || src.read["p/ALLOW_SAME_TOKEN_NAME"] || src.read["ai/X"] || src.read["ai2/"+trcID]) {
						t.Fatalf("activation bandwidth must not use sponsor evidence: %v %v", err, src.read)
					}
					if err == nil {
						phase = "apply"
						_, err = actuator.Apply(m.state, tx, actuator.BlockContext{Number: 2, Timestamp: 6000, Version: 37})
					}
					if len(src.writes) != 0 || (src.Fault() != nil) != tc.fault {
						t.Fatalf("unexpected base writes or source fault: %v / %v (step %v)", src.writes, src.Fault(), err)
					}
					if tc.reason != "" {
						if err == nil || !strings.Contains(err.Error(), tc.reason) {
							t.Fatalf("want %q, got %v", tc.reason, err)
						}
						if !m.db.Revoke() || m.db.Depth() != 1 || memoFeeStocks(t, m) != [3]int64{20, 40, 60} {
							t.Fatal("fees survived rejection")
						}
						if tc.fault {
							if _, exportErr := src.Export(t.TempDir()); exportErr == nil {
								t.Fatal("corrupt or unknown rows were exportable")
							}
						}
						t.Logf("strictReject=%s/%s phase=%s fault=%t err=%v", mode, tc.label, phase, tc.fault, err)
						return
					}
					if err != nil || fee == nil || !src.read["p/ALLOW_SAME_TOKEN_NAME"] || src.read["ai/X"] == id ||
						src.read["ai2/"+trcID] != (id || tc.label == "sponsor") || src.read["p/ALLOW_MULTI_SIGN"] != creates {
						t.Fatalf("unexpected execution or reads: %v %v", err, src.read)
					}
					row, err := checkpointTransaction(0, *fee, nil)
					total, net, usage, credit := int64(0), int64(0), int64(len(enc(t, tx))+64), int64(47)
					if creates {
						total, net, usage, credit = 1_100_000, 100_000, 0, 40
					}
					if tc.label == "split_empty" || tc.label == "split_disabled" {
						credit = 40
					}
					payer := addrA
					if tc.label == "sponsor" {
						payer = addrB
					}
					if err != nil || row.TotalFee != total || row.NetFee != net || row.NetUsage != usage || row.NetPayer != hex.EncodeToString(payer) ||
						row.Owner != hex.EncodeToString(addrA) || row.State != "NATIVE" || bal(t, m, addrA) != 2_000_000-total ||
						memoFeeStocks(t, m) != [3]int64{20 + total, 40, 60 + net} {
						t.Fatalf("strict fee observation: %+v %v", row, err)
					}
					checkTrcBooks(t, m, addrA, trcBalance(id, 60))
					checkTrcBooks(t, m, addrC, trcBalance(id, credit))
					raw := trcRaw(t, m, "a/"+string(addrA)) + " C=" + trcRaw(t, m, "a/"+string(addrC))
					if tc.label == "sponsor" {
						raw += " B=" + trcRaw(t, m, "a/"+string(addrB))
					}
					if !id {
						raw += " V1issue=" + trcRaw(t, m, "ai/X")
					}
					if id || tc.label == "sponsor" {
						raw += " V2issue=" + trcRaw(t, m, "ai2/"+trcID)
					}
					if !m.db.Revoke() {
						t.Fatal("no temporary session")
					}
					out, err := src.Export(t.TempDir())
					if err != nil || out == path {
						t.Fatalf("export: %q %v", out, err)
					}
					if pass == 0 {
						first, firstRaw = row, raw
					} else if filepath.Base(path) != filepath.Base(out) || !reflect.DeepEqual(row, first) || raw != firstRaw {
						t.Fatal("reopened read set changed evidence")
					}
					path = out
				}
				t.Logf("strict=%s/%s passes=2 total=%d net=%d usage=%d set=%s A=%s", mode, tc.label, first.TotalFee, first.NetFee, first.NetUsage, filepath.Base(path), firstRaw)
			})
		}
	}
}
