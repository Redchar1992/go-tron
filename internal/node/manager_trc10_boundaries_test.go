package node

import (
	"bytes"
	"math"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// The original activation controls had a V2 payer but no issuance. Retain
// that rejection before adding the missing state for the positive control.
func requireMissingTRC10Issue(t *testing.T, m *Manager, parent []byte, tx *core.Transaction) {
	t.Helper()
	before := trcState(t, m)
	pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
	push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
	for _, err := range []error{pre, push} {
		if err == nil || !strings.Contains(err.Error(), "TRC10 issue") || !strings.Contains(err.Error(), "key not found") {
			t.Fatalf("missing issue not reported: %v", err)
		}
	}
	if !reflect.DeepEqual(trcState(t, m), before) || !bytes.Equal(m.Head().ID, parent) || m.db.Depth() != 0 {
		t.Fatal("missing issue retained state")
	}
	t.Logf("original incomplete parent: pre=%v block=%v", pre, push)
}

func trcBalance(byID bool, n int64) trcBooks {
	b := trcBooks{nil, trcMap{trcID: n}}
	if !byID {
		b.old = trcMap{"X": n}
	}
	return b
}

func trcRows(t *testing.T, m *Manager) string {
	t.Helper()
	return "A=" + trcRaw(t, m, "a/"+string(addrA)) + " B=" + trcRaw(t, m, "a/"+string(addrB)) +
		" C=" + trcRaw(t, m, "a/"+string(addrC)) + " V1issue=" + trcRaw(t, m, "ai/X") + " V2issue=" + trcRaw(t, m, "ai2/"+trcID)
}

func TestManagerTRC10Boundaries(t *testing.T) {
	ops := bytes.Repeat([]byte{0x62, 0x18}, 16)
	for _, mode := range []string{"name", "id"} {
		id := mode == "id"
		for _, tc := range []struct {
			label           string
			owner, receiver int64
			create          bool
			reason          string
		}{
			{"new", 40, 0, true, ""},
			{"short", 39, 7, false, "insufficient asset"},
			{"exact_max", 40, math.MaxInt64 - 40, false, ""},
			{"overflow", 100, math.MaxInt64 - 39, false, "recipient asset balance overflow"},
			{"negative", 100, -1, false, "negative recipient asset"},
			{"opposite_only", 100, 0, true, "TRC10 issue"},
			{"no_issue", 100, 7, false, "TRC10 issue"},
			{"wrong_key", 100, 0, true, "invalid native capsule"},
			{"malformed", 100, 7, false, "wire-format"},
			{"bad_mode", 100, 0, true, "invalid ALLOW_SAME_TOKEN_NAME"},
			{"no_issuer", 100, 7, false, "invalid native capsule"},
		} {
			t.Run(mode+"/"+tc.label, func(t *testing.T) {
				a, c := trcBalance(id, tc.owner), trcBalance(id, tc.receiver)
				if !id {
					// Intentionally stale mirrors: even a MaxInt64 mirror must
					// not decide sufficiency, overflow or the new balance.
					a.ids[trcID], c.ids[trcID] = 999, math.MaxInt64
				}
				m, parent := trcManager(t, id, a, c, tc.create, false)
				issue := &core.AssetIssueContract{Id: trcID, Name: []byte("X"), OwnerAddress: addrB}
				key := "ai/X"
				if id {
					key = "ai2/" + trcID
				}
				switch tc.label {
				case "opposite_only":
					if err := m.state.AssetIssues.Put(issue, !id); err != nil {
						t.Fatal(err)
					}
				case "no_issue":
				case "wrong_key", "malformed", "no_issuer":
					if id {
						issue.Id = "1002001"
					} else {
						issue.Name = []byte("Y")
					}
					if tc.label == "no_issuer" {
						issue.Id, issue.Name, issue.OwnerAddress = trcID, []byte("X"), nil
					}
					data := enc(t, issue)
					if tc.label == "malformed" {
						data = []byte{0xff}
					}
					if err := m.db.Put([]byte(key), data); err != nil {
						t.Fatal(err)
					}
				default:
					if err := m.state.AssetIssues.Put(issue, id); err != nil {
						t.Fatal(err)
					}
				}
				if tc.label == "bad_mode" {
					putMemoTestProperty(t, m.state.Properties, "ALLOW_SAME_TOKEN_NAME", 2)
				}
				if tc.create {
					putMemoTestProperty(t, m.state.Properties, "ALLOW_MULTI_SIGN", 1)
					if err := m.db.Put([]byte("p/ACTIVE_DEFAULT_OPERATIONS"), ops); err != nil {
						t.Fatal(err)
					}
				}
				tx := timedFixture(trcTx(t, id, 40))
				before, wire, issuer := trcState(t, m), enc(t, tx), trcRaw(t, m, key)
				var fees []bandwidth.Receipt
				m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...) })
				pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
				if !reflect.DeepEqual(before, trcState(t, m)) || len(fees) != 0 || m.db.Depth() != 0 {
					t.Fatal("pre-execution mutated parent")
				}
				push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
				if !bytes.Equal(wire, enc(t, tx)) || issuer != trcRaw(t, m, key) {
					t.Fatal("changed wire or unsponsored issuance")
				}
				if tc.reason != "" {
					if pre == nil || push == nil || !strings.Contains(pre.Error(), tc.reason) || !strings.Contains(push.Error(), tc.reason) ||
						!reflect.DeepEqual(before, trcState(t, m)) || len(fees) != 0 || !bytes.Equal(m.Head().ID, parent) || m.db.Depth() != 0 {
						t.Fatalf("want rejection %q without effects: %v / %v", tc.reason, pre, push)
					}
					t.Logf("rejected=%s/%s head=0 receipts=0 unchanged=true pre=%v block=%v", mode, tc.label, pre, push)
					return
				}
				if pre != nil || push != nil || m.Head().Num != 1 || len(fees) != 1 {
					t.Fatalf("pre=%v push=%v fees=%+v", pre, push, fees)
				}
				checkTrcBooks(t, m, addrA, trcBalance(id, tc.owner-40))
				checkTrcBooks(t, m, addrC, trcBalance(id, tc.receiver+40))
				wantTotal, wantNet, free := int64(0), int64(0), int64(len(wire)+64)
				if tc.create {
					wantTotal, wantNet, free = 1_100_000, 100_000, 0
					got, err := m.state.Accounts.Get(addrC)
					if err != nil {
						t.Fatal(err)
					}
					// The name map was checked independently above.
					got.Asset = nil
					wantCreated(t, got, addrC, core.AccountType_Normal, 777, 0, 40, ops)
				}
				r := fees[0]
				if r.Fee != wantTotal || r.NetFee != wantNet || r.AccountCreationFee != wantTotal-wantNet || r.FreeNetUsage != free ||
					r.NetUsage != 0 || !bytes.Equal(r.NetPayer, addrA) || bal(t, m, addrA) != 2_000_000-wantTotal ||
					activationView(t, m).public.Usage != free || memoFeeStocks(t, m) != [3]int64{20 + wantTotal, 40, 60 + wantNet} {
					t.Fatalf("unexpected resource charge: %+v", r)
				}
				t.Logf("edge=%s/%s head=%d receipts=%d total=%d net=%d free=%d stocks=%v %s", mode, tc.label, m.Head().Num, len(fees), r.Fee, r.NetFee, r.FreeNetUsage, memoFeeStocks(t, m), trcRows(t, m))
			})
		}
	}
}

func TestManagerTRC10Evidence(t *testing.T) {
	for _, tc := range []struct{ label, reason string }{
		{"empty_id", "invalid native capsule"},
		{"noncanonical_id", "invalid native capsule"},
		{"missing_optimization_flag", "missing ALLOW_ASSET_OPTIMIZATION"},
		{"unknown_split", "unverified account-asset prefix"},
		{"unknown_debit", "unverified account-asset prefix"},
		{"invalid_flag", "invalid ALLOW_ASSET_OPTIMIZATION"},
		{"issuance_without_fees", "TRC10 issue"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			id := !strings.HasSuffix(tc.label, "_id")
			m, parent := trcManager(t, id, trcBalance(id, 100), trcBalance(id, 7), false, id && tc.label != "issuance_without_fees")
			switch tc.label {
			case "empty_id", "noncanonical_id":
				issue := &core.AssetIssueContract{Name: []byte("X"), OwnerAddress: addrB}
				if tc.label == "noncanonical_id" {
					issue.Id = "01002000"
				}
				if err := m.db.Put([]byte("ai/X"), enc(t, issue)); err != nil {
					t.Fatal(err)
				}
			case "issuance_without_fees":
				m.DisableFeeAccounting()
			default:
				a := &core.Account{Address: addrC, AssetOptimized: true}
				if tc.label == "unknown_debit" {
					a.Address, a.Balance = addrA, 2_000_000
				}
				if err := m.state.Accounts.Put(a); err != nil {
					t.Fatal(err)
				}
				if tc.label != "missing_optimization_flag" {
					flag := int64(1)
					if tc.label == "invalid_flag" {
						flag = 2
					}
					putMemoTestProperty(t, m.state.Properties, "ALLOW_ASSET_OPTIMIZATION", flag)
				}
			}
			before := trcState(t, m)
			tx := timedFixture(trcTx(t, id, 40))
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			if pre == nil || push == nil || !strings.Contains(pre.Error(), tc.reason) || !strings.Contains(push.Error(), tc.reason) ||
				!reflect.DeepEqual(before, trcState(t, m)) || m.db.Depth() != 0 || !bytes.Equal(m.Head().ID, parent) {
				t.Fatalf("want %q without effects: %v / %v", tc.reason, pre, push)
			}
			t.Logf("head=0 unchanged=true pre=%v block=%v", pre, push)
		})
	}
}

func TestManagerTRC10NoInventedFunds(t *testing.T) {
	for _, mode := range []string{"name", "id"} {
		id := mode == "id"
		t.Run(mode, func(t *testing.T) {
			// Even a fee-free replay may not synthesize a V2[wireKey] balance.
			m, parent := trcManager(t, id, trcBalance(id, 39), trcBalance(id, 7), false, true)
			m.EnableReplayProvisioning()
			before := trcState(t, m)
			err := m.PushBlock(mkBlock(t, 1, parent, 1000, timedFixture(trcTx(t, id, 40))))
			if err == nil || !strings.Contains(err.Error(), "insufficient asset") ||
				!reflect.DeepEqual(before, trcState(t, m)) || m.Head().Num != 0 || m.db.Depth() != 0 {
				t.Fatalf("invented token balance: %v", err)
			}
			if err := m.PushBlock(mkBlock(t, 1, parent, 1000, timedFixture(trcTx(t, id, 39)))); err != nil {
				t.Fatal(err)
			}
			checkTrcBooks(t, m, addrA, trcBalance(id, 0))
			checkTrcBooks(t, m, addrC, trcBalance(id, 46))
		})
	}
}

func TestManagerTRC10NameResolvesActualID(t *testing.T) {
	// No prior mirror; the non-numeric name is not the V2 key and neither
	// capsule's unrelated ID may be used as the destination.
	a := trcBooks{trcMap{"X": 100}, trcMap{trcID: 1}}
	c := trcBooks{nil, trcMap{trcID: 77, "1003456": 800}}
	m, parent := trcManager(t, false, a, c, false, false)
	if err := m.state.AssetIssues.Put(&core.AssetIssueContract{Name: []byte("X"), Id: "1003456", OwnerAddress: addrB}, false); err != nil {
		t.Fatal(err)
	}
	if err := m.PushBlock(mkBlock(t, 1, parent, 1000, timedFixture(trcTx(t, false, 40)))); err != nil {
		t.Fatal(err)
	}
	checkTrcBooks(t, m, addrA, trcBooks{trcMap{"X": 60}, trcMap{trcID: 1, "1003456": 60}})
	checkTrcBooks(t, m, addrC, trcBooks{trcMap{"X": 40}, trcMap{trcID: 77, "1003456": 40}})
	t.Logf("alternate=name %s", trcRows(t, m))
}

func sponsoredTRC10(t *testing.T, id bool) (*Manager, []byte) {
	t.Helper()
	m, _ := trcManager(t, id, trcBalance(id, 100), trcBalance(id, 7), false, false)
	parent := fixtureGenesisTime(t, m, 3000)
	for k, v := range map[string]int64{"TOTAL_NET_WEIGHT": 1, "TOTAL_NET_LIMIT": 100_000, "MEMO_FEE": 17} {
		putMemoTestProperty(t, m.state.Properties, k, v)
	}
	issue := &core.AssetIssueContract{Name: []byte("X"), Id: trcID, OwnerAddress: addrB, FreeAssetNetLimit: 10000, PublicFreeAssetNetLimit: 10000}
	if err := m.state.AssetIssues.Put(issue, true); err != nil {
		t.Fatal(err)
	}
	if !id {
		if err := m.state.AssetIssues.Put(issue, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.state.Accounts.Put(&core.Account{Address: addrB, Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}); err != nil {
		t.Fatal(err)
	}
	return m, parent
}

func TestManagerTRC10SponsoredRollback(t *testing.T) {
	for _, mode := range []string{"name", "id"} {
		t.Run(mode, func(t *testing.T) {
			id := mode == "id"
			m, parent := sponsoredTRC10(t, id)
			tx := func(n int64) *core.Transaction {
				x := timedFixture(trcTx(t, id, n))
				x.RawData.Data = []byte("m")
				return x
			}
			first, overspend, fixed := tx(40), tx(61), tx(60)
			before := trcState(t, m)
			var fees []bandwidth.Receipt
			deliveries := 0
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...); deliveries++ })
			for _, x := range []*core.Transaction{first, overspend, fixed} {
				if err := m.preExecuteTransaction(x, actuator.BlockContext{Number: 1, Timestamp: 6000}); err != nil ||
					!reflect.DeepEqual(before, trcState(t, m)) || deliveries != 0 || m.db.Depth() != 0 {
					t.Fatalf("each must fit the parent without effects: %v", err)
				}
			}
			bad := mkBlock(t, 1, parent, 6000, first, overspend)
			bid, err := block.ID(bad)
			if err != nil {
				t.Fatal(err)
			}
			err = m.PushBlock(bad)
			if err == nil || !strings.Contains(err.Error(), "block 1 tx 1") || !strings.Contains(err.Error(), "60 < 61") ||
				!reflect.DeepEqual(before, trcState(t, m)) || deliveries != 0 || m.khaos.Contains(bid) || !bytes.Equal(m.Head().ID, parent) || m.db.Depth() != 0 {
				t.Fatalf("rollback failed: %v", err)
			}
			t.Logf("rollback=%s head=0 receipts=0 stocks=%v %s firstError=%v", mode, memoFeeStocks(t, m), trcRows(t, m), err)
			good := mkBlock(t, 1, parent, 6000, first, fixed)
			if err := m.PushBlock(good); err != nil {
				t.Fatal(err)
			}
			after := trcState(t, m)
			clean, _ := sponsoredTRC10(t, id)
			if err := clean.PushBlock(good); err != nil || !reflect.DeepEqual(after, trcState(t, clean)) {
				t.Fatalf("fresh replay differs: %v", err)
			}
			if err := m.PushBlock(good); err != nil || !reflect.DeepEqual(after, trcState(t, m)) || deliveries != 1 || len(fees) != 2 || m.Head().Num != 1 || m.db.Depth() != 1 {
				t.Fatalf("duplicate applied: %v, receipts=%+v", err, fees)
			}
			checkTrcBooks(t, m, addrA, trcBalance(id, 0))
			checkTrcBooks(t, m, addrC, trcBalance(id, 107))
			var used int64
			for i, x := range []*core.Transaction{first, fixed} {
				n, r := int64(proto.Size(x)+64), fees[i]
				if r.NetUsage != n || r.FreeNetUsage != 0 || r.NetFee != 0 || r.Fee != 17 || r.MemoFee != 17 ||
					!bytes.Equal(r.Owner, addrA) || !bytes.Equal(r.NetPayer, addrB) || !bytes.Equal(r.TxID, actuator.TxID(x)) {
					t.Fatalf("sponsor and memo payer confused: %+v", r)
				}
				used += n
			}
			a, ea := m.state.Accounts.Get(addrA)
			b, eb := m.state.Accounts.Get(addrB)
			if ea != nil || eb != nil || a.Balance != 1_999_966 || b.NetUsage != used || b.LatestConsumeTime != 1 || a.FreeNetUsage != 0 ||
				a.FreeAssetNetUsageV2[trcID] != used || a.LatestAssetOperationTimeV2[trcID] != 1 ||
				(!id && (a.FreeAssetNetUsage["X"] != used || a.LatestAssetOperationTime["X"] != 1)) ||
				(id && (len(a.FreeAssetNetUsage) != 0 || len(a.LatestAssetOperationTime) != 0)) ||
				activationView(t, m).public.Usage != 0 || memoFeeStocks(t, m) != [3]int64{54, 40, 60} {
				t.Fatalf("expected usage %d: %v %v (%v %v)", used, a, b, ea, eb)
			}
			for _, v2 := range []bool{false, true} {
				if id && !v2 {
					continue
				}
				key := "X"
				if v2 {
					key = trcID
				}
				issue, err := m.state.AssetIssues.Get([]byte(key), v2)
				if err != nil || issue.PublicFreeAssetNetUsage != used || issue.PublicLatestFreeNetTime != 1 {
					t.Fatalf("issue %s: %v, %v", key, issue, err)
				}
			}
			t.Logf("recovered=%s head=%d receipts=%d deliveries=%d net=%d memo=%d stocks=%v %s", mode, m.Head().Num, len(fees), deliveries, used, fees[0].MemoFee+fees[1].MemoFee, memoFeeStocks(t, m), trcRows(t, m))
		})
	}
	t.Run("wrong mirror name", func(t *testing.T) {
		m, parent := sponsoredTRC10(t, false)
		if err := m.state.AssetIssues.Put(&core.AssetIssueContract{Id: trcID, Name: []byte("Y"), OwnerAddress: addrB}, true); err != nil {
			t.Fatal(err)
		}
		before := trcState(t, m)
		err := m.PushBlock(mkBlock(t, 1, parent, 6000, timedFixture(trcTx(t, false, 40))))
		if err == nil || !strings.Contains(err.Error(), "mirror 1002000 name mismatch") || !reflect.DeepEqual(before, trcState(t, m)) || m.db.Depth() != 0 {
			t.Fatalf("foreign sponsor mirror: %v", err)
		}
	})
}
