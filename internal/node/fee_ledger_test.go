package node

import (
	"encoding/hex"
	"maps"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// These are synthetic raw stocks, never values from the mainnet parent.
func controlFeeProps(burn, ordinary, fixed int64) map[string]int64 {
	return map[string]int64{
		"ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		"BURN_TRX_AMOUNT": burn, "TOTAL_TRANSACTION_COST": ordinary, "TOTAL_CREATE_ACCOUNT_COST": fixed,
	}
}

func seedFeeControl(s nativeStores, burn, ordinary, fixed int64) {
	for k, v := range controlFeeProps(burn, ordinary, fixed) {
		s.add("properties", []byte(k), n64(v))
	}
}

func checkFeeParentInputs(t *testing.T, fixture string, good nativeStores) {
	t.Helper()
	for _, tc := range []struct {
		key     string
		invalid []byte
	}{
		{"TOTAL_CREATE_ACCOUNT_COST", nil}, {"BURN_TRX_AMOUNT", []byte{0}},
	} {
		t.Run("missing or malformed parent "+tc.key, func(t *testing.T) {
			s := maps.Clone(good)
			s["properties"] = maps.Clone(good["properties"])
			if tc.invalid == nil {
				delete(s["properties"], tc.key)
			} else {
				s.add("properties", []byte(tc.key), tc.invalid)
			}
			path := t.TempDir()
			saveStores(t, path, s)
			r, err := CheckpointReplayFile(fixture, path, "")
			if err == nil || !strings.Contains(err.Error(), tc.key) || r == nil || r.AcceptedTransactions != 0 || len(r.NativeFeeCounters) != 0 {
				t.Fatalf("invalid parent %s: report %+v error %v", tc.key, r, err)
			}
		})
	}
}

func checkFeeControl(t *testing.T, fixture, parent string, good nativeStores) {
	t.Helper()
	for _, key := range []string{"BURN_TRX_AMOUNT", "TOTAL_TRANSACTION_COST", "TOTAL_CREATE_ACCOUNT_COST"} {
		t.Run("wrong child "+key, func(t *testing.T) {
			s := maps.Clone(good)
			s["properties"] = maps.Clone(good["properties"])
			s.add("properties", []byte(key), n64(999999))
			path := t.TempDir()
			saveStores(t, path, s)
			r, err := CheckpointReplayFile(fixture, parent, path)
			if r == nil || err == nil || r.BillsMatched != 2 || r.Matched != 1 || len(r.Divergences) != 1 || r.Divergences[0].Field != "postState:"+hex.EncodeToString([]byte("p/"+key)) {
				t.Fatalf("expected exactly the changed native row, despite matching bills: report %+v error %v", r, err)
			}
		})
	}
}

func putFeeProps(t *testing.T, p *state.PropertyStore, rows map[string]int64) {
	t.Helper()
	for key, v := range rows {
		if err := p.PutInt64([]byte(key), v); err != nil {
			t.Fatal(err)
		}
	}
}
func assertFeeStocks(t *testing.T, p *state.PropertyStore, burn, ordinary, fixed int64) {
	t.Helper()
	for key, want := range map[string]int64{"BURN_TRX_AMOUNT": burn, "TOTAL_TRANSACTION_COST": ordinary, "TOTAL_CREATE_ACCOUNT_COST": fixed} {
		got, ok, err := p.GetInt64([]byte(key))
		if !ok || err != nil || got != want {
			t.Fatalf("%s=%d (set=%t, %v); want %d", key, got, ok, err, want)
		}
	}
}

func TestManagerNativeFeeLedgerCreationAndRevoke(t *testing.T) {
	for _, tc := range []struct {
		name      string
		surcharge int64
		reject    bool
	}{{"fixed only", 0, false}, {"fixed and system", 1000000, false}, {"bad second transaction", 1000000, true}} {
		t.Run(tc.name, func(t *testing.T) {
			m, gid := feeManager(t, 2000000)
			p := m.State().Properties
			rows := controlFeeProps(73, 41, 29)
			rows["CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT"] = tc.surcharge
			putFeeProps(t, p, rows)
			b := mkBlock(t, 1, gid, 1000, timedTransfer(t, addrA, addrC, 100))
			if tc.reject {
				b = mkBlock(t, 1, gid, 1000, timedTransfer(t, addrA, addrC, 100), timedTransfer(t, addrA, addrC, 9000000))
			}
			err := m.PushBlock(b)
			if tc.reject {
				if err == nil {
					t.Fatal("invalid second transfer applied")
				}
				assertFeeStocks(t, p, 73, 41, 29)
				if b := bal(t, m, addrA); b != 2000000 {
					t.Fatalf("rolled-back payer balance %d", b)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertFeeStocks(t, p, 73+100000+tc.surcharge, 41, 29+100000)
		})
	}
}

// A VM fault is not a rejected block: a nonzero energy debit must survive it.
func TestManagerNativeFeeLedgerVMResult(t *testing.T) {
	for _, tc := range []struct {
		result      string
		limit, burn int64
	}{
		{"OUT_OF_ENERGY", 0, 0}, {"OUT_OF_ENERGY", 100, 100}, {"SUCCESS", 300, 300},
	} {
		m, gid := feeManager(t, 2000000)
		p := m.State().Properties
		rows := controlFeeProps(73, 41, 29)
		rows["ENERGY_FEE"], rows["FREE_NET_LIMIT"], rows["PUBLIC_NET_LIMIT"] = 100, 1000, 1000
		putFeeProps(t, p, rows)
		if err := m.State().Accounts.Put(&core.Account{Address: addrC, Type: core.AccountType_Contract}); err != nil {
			t.Fatal(err)
		}
		if err := m.State().Contracts.PutCode(addrC, []byte{0x60, 0, 0}); err != nil {
			t.Fatal(err)
		} // PUSH1; STOP
		param, err := anypb.New(&core.TriggerSmartContract{OwnerAddress: addrA, ContractAddress: addrC})
		if err != nil {
			t.Fatal(err)
		}
		tx := &core.Transaction{RawData: &core.TransactionRaw{Expiration: shortFixtureExpirationMS, FeeLimit: tc.limit, Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TriggerSmartContract, Parameter: param}}}}
		var rs []*actuator.Receipt
		m.SetReceiptSink(func(_ int64, receipts []*actuator.Receipt) { rs = receipts })
		if err = m.PushBlock(mkBlock(t, 1, gid, 1000, tx)); err != nil {
			t.Fatal(err)
		}
		if len(rs) != 1 || rs[0].Result != tc.result || rs[0].Energy.EnergyFee != tc.burn {
			t.Fatalf("limit %d receipts %+v", tc.limit, rs)
		}
		assertFeeStocks(t, p, 73+tc.burn, 41, 29)
		if b := bal(t, m, addrA); b != 2000000-tc.burn {
			t.Fatalf("payer %d for %+v", b, tc)
		}
	}
}

func TestNativeFeeLedgerRequiresRawInputs(t *testing.T) {
	for _, key := range []string{"ALLOW_TRANSACTION_FEE_POOL", "ALLOW_BLACKHOLE_OPTIMIZATION", "BURN_TRX_AMOUNT", "TOTAL_TRANSACTION_COST", "TOTAL_CREATE_ACCOUNT_COST"} {
		t.Run("missing "+key, func(t *testing.T) {
			m, _ := feeManager(t, 100)
			rows := controlFeeProps(73, 41, 29)
			delete(rows, key)
			putFeeProps(t, m.State().Properties, rows)
			if _, err := openFeeLedger(m.State().Properties, true); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("missing %s: %v", key, err)
			}
		})
	}
	for _, pair := range [][2]int64{{0, 0}, {1, 0}, {1, 1}, {-1, 1}, {2, 1}, {0, 2}, {0, -1}} {
		m, _ := feeManager(t, 100)
		putFeeProps(t, m.State().Properties, map[string]int64{"ALLOW_TRANSACTION_FEE_POOL": pair[0], "ALLOW_BLACKHOLE_OPTIMIZATION": pair[1]})
		if _, err := openFeeLedger(m.State().Properties, true); err == nil || !strings.Contains(err.Error(), "unsupported fee disposition") {
			t.Fatalf("policy %v: %v", pair, err)
		}
	}
}

func TestNativeFeeLedgerBoundaries(t *testing.T) {
	for _, tc := range []struct {
		initial, delta, want int64
		bad                  bool
	}{{73, -1, 73, true}, {73, 0, 73, false}, {73, 1, 74, false}, {math.MaxInt64 - 1, 0, math.MaxInt64 - 1, false}, {math.MaxInt64 - 1, 1, math.MaxInt64, false}, {math.MaxInt64 - 1, 2, math.MaxInt64 - 1, true}} {
		m, _ := feeManager(t, 100)
		p := m.State().Properties
		putFeeProps(t, p, controlFeeProps(tc.initial, 41, 29))
		l, err := openFeeLedger(p, true)
		if err != nil {
			t.Fatal(err)
		}
		if err = l.energy(tc.delta); (err != nil) != tc.bad {
			t.Fatalf("energy %+v: %v", tc, err)
		}
		assertFeeStocks(t, p, tc.want, 41, 29)
	}
	m, _ := feeManager(t, 100)
	p := m.State().Properties
	putFeeProps(t, p, controlFeeProps(73, 41, 29))
	l, err := openFeeLedger(p, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []bandwidth.Receipt{{Fee: -1}, {Fee: 1, NetFee: -1}, {Fee: 1, NetFee: 2}} {
		if err = l.wire(r, false); err == nil {
			t.Fatalf("impossible fee accepted: %+v", r)
		}
	}
	if err = l.wire(bandwidth.Receipt{Fee: 1}, true); err != nil {
		t.Fatal(err)
	} // covered activation with a system surcharge
	if err = l.wire(bandwidth.Receipt{Fee: 3, NetFee: 1}, false); err != nil {
		t.Fatal(err)
	} // two SUN are non-bandwidth surcharges
	assertFeeStocks(t, p, 77, 42, 29)
}
