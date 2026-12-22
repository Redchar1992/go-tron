package node

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Native-format, unsigned fee + actuator sub-steps only. The receiver's
// observed absence (null) is distinct from either missing property.
func TestCheckpointNativeCreationEvidence(t *testing.T) {
	const flag, bitmap = "ALLOW_MULTI_SIGN", "ACTIVE_DEFAULT_OPERATIONS"
	ops := bytes.Repeat([]byte{0, 0x81}, 16)
	on := map[string][]byte{flag: n64(1), bitmap: ops}
	existing := enc(t, &core.Account{Address: addrC, CreateTime: 99, Balance: 7})
	direct := directCreation(t, addrC, core.AccountType_AssetIssue)
	trx, asset := transfer(t, addrA, addrC, 100), nativeAssetTransfer(t, addrC, 40)
	for _, tc := range []struct {
		name    string
		tx      *core.Transaction
		props   map[string][]byte
		account []byte
		readOps bool
	}{
		{"direct", direct, on, nil, true},
		{"TRX", trx, on, nil, true},
		{"TRC10", asset, on, nil, true},
		{"off without operations", trx, map[string][]byte{flag: n64(0)}, nil, false},
		{"off with malformed unused operations", direct, map[string][]byte{flag: n64(0), bitmap: {1}}, nil, false},
		{"existing TRX without creation properties", trx, nil, existing, false},
		{"existing TRC10 without creation properties", asset, nil, existing, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, anchor := nativeRecipientReadSet(t, nativeStores{
				"account": {string(addrC): tc.account}, "properties": tc.props,
			})
			var first CheckpointTransaction
			var firstRaw []byte
			for pass := 0; pass < 2; pass++ {
				m, src := openMemoFeeState(t, path, anchor)
				ledger, err := openFeeLedger(m.state.Properties, true)
				if err != nil {
					t.Fatal(err)
				}
				fee, err := m.applyTransactionFee(tc.tx, ledger)
				if err != nil || fee == nil || src.read["p/"+flag] || src.read["p/"+bitmap] {
					t.Fatalf("creation properties must not be needed to charge the fee: %v", err)
				}
				if _, err := actuator.Apply(m.state, tc.tx, actuator.BlockContext{Number: 2, Timestamp: 6000, Version: 37}); err != nil {
					t.Fatal(err)
				}
				creates := tc.account == nil
				if src.read["p/"+flag] != creates || src.read["p/"+bitmap] != tc.readOps ||
					!src.read["p/LATEST_BLOCK_HEADER_TIMESTAMP"] || len(src.writes) != 0 {
					t.Fatalf("wrong historical reads or writes: %v / %v", src.read, src.writes)
				}
				kind := core.AccountType_Normal
				var amount, tokens int64
				switch tc.tx {
				case direct:
					kind = core.AccountType_AssetIssue
				case trx:
					amount = 100
				case asset:
					tokens = 40
				}
				initial, ms, total, net := int64(0), int64(3000), int64(1_100_000), int64(100_000)
				if !creates {
					initial, ms, total, net = 7, 99, 0, 0
				}
				var wantOps []byte
				if tc.readOps {
					wantOps = ops
				}
				c, err := m.state.Accounts.Get(addrC)
				if err != nil {
					t.Fatal(err)
				}
				wantCreated(t, c, addrC, kind, ms, initial+amount, tokens, wantOps)
				raw, err := m.db.Get(append([]byte("a/"), addrC...))
				if err != nil {
					t.Fatal(err)
				}
				row, err := checkpointTransaction(0, *fee, nil)
				if err != nil || row.TotalFee != total || row.NetFee != net || row.ActuatorFee != total-net ||
					bal(t, m, addrA) != 2_000_000-total-amount || memoFeeStocks(t, m) != [3]int64{20 + total, 40, 60 + net} {
					t.Fatalf("strict fee observation: %+v %v", row, err)
				}
				out, err := src.Export(t.TempDir())
				if err != nil || out == path {
					t.Fatalf("new canonical export: %q %v", out, err)
				}
				if pass == 0 {
					first, firstRaw = row, raw
				} else if filepath.Base(out) != filepath.Base(path) || !reflect.DeepEqual(row, first) || !bytes.Equal(raw, firstRaw) {
					t.Fatal("reopened inputs, observation or recipient bytes changed")
				}
				path = out
			}
			t.Logf("strict read-set reopened: flag=%t bitmap=%t net=%d total=%d set=%s raw=%x",
				tc.account == nil, tc.readOps, first.NetFee, first.TotalFee, filepath.Base(path), firstRaw)
		})
	}
}

func TestCheckpointNativeCreationRejectsMissingEvidence(t *testing.T) {
	const flag, bitmap = "ALLOW_MULTI_SIGN", "ACTIVE_DEFAULT_OPERATIONS"
	for _, tc := range []struct {
		name, reason string
		props        map[string][]byte
		readOps      bool
		sticky       bool
	}{
		{"unknown switch", flag + ": unknown checkpoint point", nil, false, true},
		{"absent switch", flag + ": db: key not found", map[string][]byte{flag: nil}, false, true},
		{"short switch", flag + " is not a long", map[string][]byte{flag: {1}}, false, true},
		{"invalid switch", "invalid " + flag + " -1", map[string][]byte{flag: n64(-1)}, false, false},
		{"unknown operations", bitmap + ": unknown checkpoint point", map[string][]byte{flag: n64(1)}, true, true},
		{"absent operations", bitmap + ": db: key not found", map[string][]byte{flag: n64(1), bitmap: nil}, true, true},
		{"short operations", "invalid native " + bitmap, map[string][]byte{flag: n64(1), bitmap: make([]byte, 31)}, true, true},
		{"long operations", "invalid native " + bitmap, map[string][]byte{flag: n64(1), bitmap: make([]byte, 33)}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, anchor := nativeRecipientReadSet(t, nativeStores{
				"account": {string(addrC): nil}, "properties": tc.props,
			})
			m, src := openMemoFeeState(t, path, anchor)
			ledger, err := openFeeLedger(m.state.Properties, true)
			if err != nil {
				t.Fatal(err)
			}
			tx := directCreation(t, addrC, core.AccountType_Normal)
			m.db.BuildSession()
			if _, err := m.applyTransactionFee(tx, ledger); err != nil || bal(t, m, addrA) != 900_000 {
				t.Fatalf("expected tentative fee first: %v", err)
			}
			_, err = actuator.Apply(m.state, tx, actuator.BlockContext{Number: 2, Timestamp: 6000})
			if err == nil || !strings.Contains(err.Error(), tc.reason) || (src.Fault() != nil) != tc.sticky ||
				!src.read["p/"+flag] || src.read["p/"+bitmap] != tc.readOps {
				t.Fatalf("expected %q; got %v (fault=%v)", tc.reason, err, src.Fault())
			}
			if !m.db.Revoke() || bal(t, m, addrA) != 2_000_000 || bal(t, m, addrC) != -1 ||
				memoFeeStocks(t, m) != [3]int64{20, 40, 60} || len(src.writes) != 0 {
				t.Fatal("tentative activation retained after revoke")
			}
			if tc.sticky {
				if _, e := src.Export(t.TempDir()); e == nil {
					t.Fatal("faulted source exported as verified")
				}
			}
			t.Logf("actuator stopped, tentative fees revoked, sticky=%t: %v", tc.sticky, err)
		})
	}
}

func TestCheckpointNativeCreationClockBinding(t *testing.T) {
	for name, value := range map[string][]byte{"absent": nil, "short": {1}, "incoming instead of parent": n64(6000)} {
		t.Run(name, func(t *testing.T) {
			path, anchor := nativeRecipientReadSet(t, nativeStores{"properties": {"latest_block_header_timestamp": value}})
			s, err := checkpoint.Open(path, anchor)
			if s != nil {
				s.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "wrong/missing properties") {
				t.Fatalf("unbound parent clock must fail at snapshot open: %v", err)
			}
		})
	}
}
