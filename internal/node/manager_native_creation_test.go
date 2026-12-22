package node

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func creationManager(t *testing.T, multi int64, ops []byte) (*Manager, []byte) {
	t.Helper()
	m, _ := nativeRecipientManager(t, 1, 1, core.AccountType_Normal, -1, 7, 0)
	parent := fixtureGenesisTime(t, m, 777)
	for k, v := range map[string]int64{
		"ALLOW_MULTI_SIGN":                          multi,
		"CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT": 1_000_000, "CREATE_ACCOUNT_FEE": 100_000,
	} {
		putMemoTestProperty(t, m.state.Properties, k, v)
	}
	if ops != nil {
		if err := m.db.Put([]byte("p/ACTIVE_DEFAULT_OPERATIONS"), ops); err != nil {
			t.Fatal(err)
		}
	}
	return m, parent
}

func directCreation(t *testing.T, addr []byte, kind core.AccountType) *core.Transaction {
	t.Helper()
	return activationContract(t, core.Transaction_Contract_AccountCreateContract, &core.AccountCreateContract{
		OwnerAddress: addrA, AccountAddress: addr, Type: kind,
	})
}

// Check the complete stored capsule, not permissionByID's implicit owner fallback.
func wantCreated(t *testing.T, got *core.Account, addr []byte, kind core.AccountType, ms, balance, tokens int64, ops []byte) {
	t.Helper()
	want := &core.Account{Address: addr, Type: kind, CreateTime: ms, Balance: balance}
	if tokens != 0 {
		want.AssetV2 = map[string]int64{nativeTestAsset: tokens}
	}
	if ops != nil {
		want.OwnerPermission = &core.Permission{
			Type: core.Permission_Owner, Id: 0, PermissionName: "owner", Threshold: 1,
			Keys: []*core.Key{{Address: addr, Weight: 1}},
		}
		want.ActivePermission = []*core.Permission{{
			Type: core.Permission_Active, Id: 2, PermissionName: "active", Threshold: 1,
			Operations: ops, Keys: []*core.Key{{Address: addr, Weight: 1}},
		}}
	}
	if !proto.Equal(got, want) {
		t.Fatalf("recipient capsule: got %v; want %v", got, want)
	}
}

func TestManagerNativeCreationFields(t *testing.T) {
	ops := bytes.Repeat([]byte{0x62, 0x18}, 16)
	for _, tc := range []struct {
		name, path string
		multi      int64
		exists     bool
	}{
		{"direct on", "direct", 1, false}, {"TRX on", "trx", 1, false}, {"TRC10 on", "trc10", 1, false},
		{"direct off", "direct", 0, false}, {"TRX off", "trx", 0, false}, {"TRC10 off", "trc10", 0, false},
		{"TRX existing", "trx", 1, true}, {"TRC10 existing", "trc10", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := creationManager(t, tc.multi, ops)
			if tc.exists {
				if err := m.state.Accounts.Put(&core.Account{Address: addrC, Balance: 7}); err != nil {
					t.Fatal(err)
				}
			}
			var tx *core.Transaction
			var trx, tokens int64
			switch tc.path {
			case "direct":
				tx = timedFixture(directCreation(t, addrC, core.AccountType_Normal))
			case "trx":
				trx = 100
				tx = timedTransfer(t, addrA, addrC, trx)
			case "trc10":
				tokens = 40
				tx = timedFixture(nativeAssetTransfer(t, addrC, tokens))
			}
			before, wire := activationView(t, m), enc(t, tx)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = append(fees, rs...) })
			if err := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000}); err != nil ||
				activationView(t, m) != before || len(fees) != 0 || !bytes.Equal(wire, enc(t, tx)) {
				t.Fatalf("pre-execution must accept without effects: %v", err)
			}
			if err := m.PushBlock(mkBlock(t, 1, parent, 1000, tx)); err != nil {
				t.Fatal(err)
			}
			view := activationView(t, m)
			a, ea := m.state.Accounts.Get(addrA)
			c, ec := m.state.Accounts.Get(addrC)
			now, et := m.state.Properties.LatestBlockHeaderTimestamp()
			if ea != nil || ec != nil || et != nil || now != 1000 || m.Head().Num != 1 ||
				len(fees) != 1 || !bytes.Equal(wire, enc(t, tx)) {
				t.Fatalf("head/accounts/receipt: time=%d fees=%+v errors=%v/%v/%v", now, fees, ea, ec, et)
			}
			f := fees[0]
			t.Logf("path=%s flag=%d exists=%t head=%d time=%d create=%d last=%d owner=%t active=%d A=%d C=%d assets=%d/%d stocks=%v receipts=%d net=%d system=%d total=%d free=%d raw=%x",
				tc.path, tc.multi, tc.exists, m.Head().Num, now, c.CreateTime, c.LatestOprationTime, c.OwnerPermission != nil, len(c.ActivePermission),
				a.Balance, c.Balance, a.AssetV2[nativeTestAsset], c.AssetV2[nativeTestAsset], view.stocks, len(fees),
				f.NetFee, f.AccountCreationFee, f.Fee, f.FreeNetUsage, view.recipient)
			net, system, free := int64(100_000), int64(1_000_000), int64(0)
			ms, initial := int64(777), int64(0)
			if tc.exists {
				net, system, free = 0, 0, int64(len(wire)+64)
				ms, initial = 0, 7
			}
			if f.NetFee != net || f.AccountCreationFee != system || f.Fee != net+system ||
				f.Size != len(wire)+64 || f.NetUsage != 0 || f.FreeNetUsage != free ||
				a.FreeNetUsage != free || a.NetUsage != 0 || view.public.Usage != before.public.Usage+free ||
				a.Balance != 2_000_000-net-system-trx || a.AssetV2[nativeTestAsset] != 100-tokens ||
				view.stocks != [3]int64{20 + net + system, 40, 60 + net} {
				t.Fatalf("unexpected resource/fee accounting: payer=%v receipt=%+v pool=%v", a, f, view.public)
			}
			var wantOps []byte
			if tc.multi == 1 && !tc.exists {
				wantOps = ops
			}
			wantCreated(t, c, addrC, core.AccountType_Normal, ms, initial+trx, tokens, wantOps)
		})
	}
}

func TestManagerNativeCreationBadProperties(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		raw       []byte
	}{
		{"missing operations", "ACTIVE_DEFAULT_OPERATIONS", nil},
		{"empty operations", "ACTIVE_DEFAULT_OPERATIONS", []byte{}},
		{"short operations", "ACTIVE_DEFAULT_OPERATIONS", make([]byte, 31)},
		{"long operations", "ACTIVE_DEFAULT_OPERATIONS", make([]byte, 33)},
		{"short switch", "ALLOW_MULTI_SIGN", []byte{1}},
		{"invalid switch", "ALLOW_MULTI_SIGN", n64(2)},
		{"negative clock", "LATEST_BLOCK_HEADER_TIMESTAMP", n64(-1)},
		{"short clock", "LATEST_BLOCK_HEADER_TIMESTAMP", []byte{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := creationManager(t, 1, nil)
			if tc.raw != nil {
				if err := m.db.Put([]byte("p/"+tc.key), tc.raw); err != nil {
					t.Fatal(err)
				}
			}
			before := activationView(t, m)
			deliveries := 0
			m.SetFeeReceiptSink(func(int64, []bandwidth.Receipt) { deliveries++ })
			tx := timedFixture(nativeAssetTransfer(t, addrC, 40))
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if pre == nil || !strings.Contains(pre.Error(), tc.key) || activationView(t, m) != before {
				t.Fatalf("pre-execution: %v", pre)
			}
			err := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			if err == nil || !strings.Contains(err.Error(), "block 1 tx 0") || !strings.Contains(err.Error(), tc.key) ||
				activationView(t, m) != before || deliveries != 0 {
				t.Fatalf("bad creation inputs must reject without effects: %v", err)
			}
			t.Logf("pre=%v block=%v; unchanged parent, receipts=0", pre, err)
		})
	}
}

func TestManagerNativeCreationPreservesCustomPermissions(t *testing.T) {
	// A malformed default would stop a new creation, not a credit to this existing account.
	m, parent := creationManager(t, 1, []byte{1})
	c := &core.Account{Address: addrC, CreateTime: 31, LatestOprationTime: 72, Balance: 7,
		OwnerPermission: &core.Permission{PermissionName: "vault", Threshold: 2, Keys: []*core.Key{{Address: addrB, Weight: 2}}},
		ActivePermission: []*core.Permission{{Type: core.Permission_Active, Id: 2, PermissionName: "custom",
			Threshold: 3, Keys: []*core.Key{{Address: addrA, Weight: 3}}, Operations: bytes.Repeat([]byte{0x11}, 32)}},
	}
	if err := m.state.Accounts.Put(c); err != nil {
		t.Fatal(err)
	}
	if err := m.PushBlock(mkBlock(t, 1, parent, 1000, timedTransfer(t, addrA, addrC, 100), timedFixture(nativeAssetTransfer(t, addrC, 40)))); err != nil {
		t.Fatal(err)
	}
	c.Balance, c.AssetV2 = 107, map[string]int64{nativeTestAsset: 40}
	if got, err := m.state.Accounts.Get(addrC); err != nil || !proto.Equal(got, c) ||
		memoFeeStocks(t, m) != [3]int64{20, 40, 60} {
		t.Fatalf("existing fields changed beyond the two credits: %v %v", got, err)
	}
}

func TestManagerNativeCreationRollbackAndRetry(t *testing.T) {
	ops := bytes.Repeat([]byte{0x80, 0}, 16)
	m, parent := creationManager(t, 1, ops)
	first := timedTransfer(t, addrA, addrC, 100)
	bad := mkBlock(t, 1, parent, 1000, first, timedFixture(nativeAssetTransfer(t, addrC, 101)))
	id, err := block.ID(bad)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(m *Manager) []db.KVPair {
		t.Helper()
		rows, err := m.db.Scan(nil) // tiny MemKV only
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := snapshot(m)
	var fees []bandwidth.Receipt
	deliveries := 0
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees, deliveries = rs, deliveries+1 })
	err = m.PushBlock(bad)
	if err == nil || !strings.Contains(err.Error(), "block 1 tx 1") || !strings.Contains(err.Error(), "insufficient asset") ||
		!reflect.DeepEqual(snapshot(m), before) || !bytes.Equal(m.Head().ID, parent) || m.khaos.Contains(id) ||
		m.db.Depth() != 0 || deliveries != 0 {
		t.Fatalf("second transfer must revoke the entire activation: %v", err)
	}
	t.Logf("rolled back: %v; parent rows identical, head=0 C=absent stocks=%v receipts=0", err, memoFeeStocks(t, m))
	second := timedFixture(nativeAssetTransfer(t, addrC, 40))
	good := mkBlock(t, 1, parent, 1000, first, second)
	if err := m.PushBlock(good); err != nil {
		t.Fatal(err)
	}
	after := snapshot(m)
	fresh, _ := creationManager(t, 1, ops)
	if err := fresh.PushBlock(good); err != nil || !reflect.DeepEqual(snapshot(fresh), after) {
		t.Fatalf("retry and fresh parent differ: %v", err)
	}
	if err := m.PushBlock(good); err != nil || !reflect.DeepEqual(snapshot(m), after) || deliveries != 1 {
		t.Fatalf("duplicate block charged again: %v", err)
	}
	view := activationView(t, m)
	free := int64(proto.Size(second) + 64)
	a, ea := m.state.Accounts.Get(addrA)
	c, ec := m.state.Accounts.Get(addrC)
	if ea != nil || ec != nil || m.Head().Num != 1 || a.Balance != 899_900 || a.AssetV2[nativeTestAsset] != 60 ||
		a.FreeNetUsage != free || view.public.Usage != free || view.stocks != [3]int64{1_100_020, 40, 100_060} ||
		len(fees) != 2 || fees[0].Fee != 1_100_000 || fees[0].NetFee != 100_000 || fees[1].Fee != 0 ||
		fees[1].AccountCreationFee != 0 || fees[1].FreeNetUsage != free {
		t.Fatalf("retry accounting: payer=%v target=%v fees=%+v stocks=%v", a, c, fees, view.stocks)
	}
	wantCreated(t, c, addrC, core.AccountType_Normal, 777, 100, 40, ops)
	t.Logf("retry: head=1 A=%d C=%d assets=60/40 stocks=%v fees=%d/%d free=%d deliveries=%d raw=%x",
		a.Balance, c.Balance, view.stocks, fees[0].Fee, fees[1].Fee, free, deliveries, view.recipient)
}

// Reconstruct the stores and head over the committed in-memory KV, not a live node or disk DB.
func TestManagerNativeCreationCommitAndReload(t *testing.T) {
	kv := db.NewMemKV()
	m := NewManager(db.NewDatabase(kv), 0)
	if err := m.Start(mkBlock(t, 0, make([]byte, 32), 777)); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Accounts.Put(&core.Account{Address: addrA, Balance: 4_000_000}); err != nil {
		t.Fatal(err)
	}
	putMemoTestProperty(t, m.state.Properties, "ALLOW_MULTI_SIGN", 1)
	first, next := make([]byte, 32), bytes.Repeat([]byte{0xff}, 32)
	for i, ops := range [][]byte{first, next} {
		if err := m.db.Put([]byte("p/ACTIVE_DEFAULT_OPERATIONS"), ops); err != nil {
			t.Fatal(err)
		}
		n := int64(i + 1)
		tx := timedFixture(directCreation(t, addrC, core.AccountType_AssetIssue))
		if i == 1 {
			tx = timedTransfer(t, addrA, addrB, 100)
		}
		b := mkBlock(t, n, m.Head().ID, n*1000, tx)
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
		if err := m.CommitAppliedWithHead(b); err != nil {
			t.Fatal(err)
		}
		head, err := loadChainHead(kv)
		if err != nil || !proto.Equal(head, b) || m.db.Depth() != 0 {
			t.Fatalf("bad committed head: %v", err)
		}
		m = NewManager(db.NewDatabase(kv), 0)
		if err := m.khaos.Start(head); err != nil {
			t.Fatal(err)
		}
		now, err := m.state.Properties.LatestBlockHeaderTimestamp()
		if err != nil || now != n*1000 {
			t.Fatalf("bad reloaded clock %d: %v", now, err)
		}
		read := func(addr []byte) *core.Account {
			t.Helper()
			a, err := m.state.Accounts.Get(addr)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := kv.Get(append([]byte("a/"), addr...))
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("reopened head=%d clock=%d raw=%x", m.Head().Num, now, raw)
			return a
		}
		wantCreated(t, read(addrC), addrC, core.AccountType_AssetIssue, 777, 0, 0, first)
		if i == 1 {
			wantCreated(t, read(addrB), addrB, core.AccountType_Normal, 1000, 100, 0, next)
		}
	}
}
