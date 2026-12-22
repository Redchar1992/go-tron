package node

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	nativeTestForbid = "FORBID_TRANSFER_TO_CONTRACT"
	nativeTestCompat = "ALLOW_TVM_COMPATIBLE_EVM"
	nativeTestAsset  = "1002000"
)

func nativeRecipientManager(t *testing.T, forbid, compat int64, kind core.AccountType, v int32, bBalance, bAsset int64) (*Manager, []byte) {
	t.Helper()
	m, parent := feeManager(t, 2_000_000)
	for k, n := range map[string]int64{
		"ALLOW_CREATION_OF_CONTRACTS": 1, "ALLOW_SAME_TOKEN_NAME": 1,
		"ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
		nativeTestForbid: forbid, nativeTestCompat: compat,
	} {
		putMemoTestProperty(t, m.state.Properties, k, n)
	}
	s := m.state
	if err := s.Accounts.Put(&core.Account{
		Address: addrA, Balance: 2_000_000, AssetV2: map[string]int64{nativeTestAsset: 100},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Accounts.Put(&core.Account{
		Address: addrB, Balance: bBalance, Type: kind, AssetV2: map[string]int64{nativeTestAsset: bAsset},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AssetIssues.Put(&core.AssetIssueContract{
		Id: nativeTestAsset, Name: []byte("X"), OwnerAddress: addrA,
	}, true); err != nil {
		t.Fatal(err)
	}
	if v >= 0 {
		if err := s.Contracts.PutMetadata(&core.SmartContract{ContractAddress: addrB, Version: v}); err != nil {
			t.Fatal(err)
		}
	}
	return m, parent
}

func nativeAssetTransfer(t *testing.T, to []byte, n int64) *core.Transaction {
	t.Helper()
	return activationContract(t, core.Transaction_Contract_TransferAssetContract, &core.TransferAssetContract{
		OwnerAddress: addrA, ToAddress: to, AssetName: []byte(nativeTestAsset), Amount: n,
	})
}

func TestManagerNativeRecipientPolicy(t *testing.T) {
	const ordinary, contract = core.AccountType_Normal, core.AccountType_Contract
	for _, tc := range []struct {
		name           string
		asset          bool
		kind           core.AccountType
		forbid, compat int64
		version        int32 // -1: no metadata
		balance        int64
		accept         bool
	}{
		{"TRX ordinary flags on", false, ordinary, 1, 1, -1, 7, true},
		{"TRX historical contract", false, contract, 0, 0, -1, 7, true},
		{"TRX forbidden without metadata", false, contract, 1, 0, -1, 7, false},
		{"TRX forbid takes precedence over version zero", false, contract, 1, 1, 0, 7, false},
		{"TRX compatible mode version zero", false, contract, 0, 1, 0, 7, true},
		{"TRX compatible mode version one", false, contract, 0, 1, 1, 7, false},
		{"TRX compatible mode needs metadata", false, contract, 0, 1, -1, 7, false},
		{"TRC10 ordinary flags on", true, ordinary, 1, 1, -1, 7, true},
		{"TRC10 forbid applies", true, contract, 1, 0, -1, 7, false},
		{"TRC10 version rule does not apply", true, contract, 0, 1, 1, 7, true},
		{"TRX max int64 exactly", false, ordinary, 0, 0, -1, math.MaxInt64 - 100, true},
		{"TRX max int64 plus one", false, ordinary, 0, 0, -1, math.MaxInt64 - 99, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := nativeRecipientManager(t, tc.forbid, tc.compat, tc.kind, tc.version, tc.balance, 0)
			tx := timedTransfer(t, addrA, addrB, 100)
			if tc.asset {
				tx = timedFixture(nativeAssetTransfer(t, addrB, 40))
			}
			wire := enc(t, tx)
			before := memoView(t, m)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if memoView(t, m) != before || len(fees) != 0 || !bytes.Equal(enc(t, tx), wire) {
				t.Fatal("pre-execution changed the original transaction, balances, resources or receipts")
			}
			push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			a, ea := m.state.Accounts.Get(addrA)
			b, eb := m.state.Accounts.Get(addrB)
			if ea != nil || eb != nil {
				t.Fatalf("existing accounts must remain readable: %v / %v", ea, eb)
			}
			aAsset, bAsset := a.GetAssetV2()[nativeTestAsset], b.GetAssetV2()[nativeTestAsset]
			stocks := memoFeeStocks(t, m)
			t.Logf("asset=%t contract=%t F=%d E=%d V=%d B0=%d pre=%t block=%t head=%d A=%d B=%d assetA=%d assetB=%d stocks=%v receipts=%d preErr=%v blockErr=%v",
				tc.asset, tc.kind == contract, tc.forbid, tc.compat, tc.version, tc.balance, pre == nil, push == nil, m.Head().Num,
				a.GetBalance(), b.GetBalance(), aAsset, bAsset, stocks, len(fees), pre, push)
			if (pre == nil) != tc.accept || (push == nil) != tc.accept || !bytes.Equal(enc(t, tx), wire) {
				t.Fatalf("want accept=%t in both paths and unchanged input, got %v / %v", tc.accept, pre, push)
			}
			if !tc.accept {
				if memoView(t, m) != before || len(fees) != 0 {
					t.Fatal("rejected transaction changed the parent or published receipts")
				}
				return
			}
			wantA, wantB, wantAssetA, wantAssetB := int64(1_999_900), tc.balance+100, int64(100), int64(0)
			if tc.asset {
				wantA, wantB, wantAssetA, wantAssetB = 2_000_000, tc.balance, 60, 40
			}
			if m.Head().Num != 1 || a.GetBalance() != wantA || b.GetBalance() != wantB ||
				aAsset != wantAssetA || bAsset != wantAssetB || len(fees) != 1 || fees[0].Fee != 0 ||
				stocks != [3]int64{20, 40, 60} {
				t.Fatalf("accepted transfer accounting differs: A=%d B=%d assets=%d/%d fees=%+v", a.GetBalance(), b.GetBalance(), aAsset, bAsset, fees)
			}
		})
	}
}

func TestManagerNativeRecipientSequentialCreditRollback(t *testing.T) {
	for _, paid := range []bool{false, true} {
		name := "free bandwidth and memo burn"
		if paid {
			name = "paid bandwidth and memo burn"
		}
		t.Run(name, func(t *testing.T) {
			const startingAsset = math.MaxInt64 - 80
			fresh := func() (*Manager, []byte) {
				m, parent := nativeRecipientManager(t, 1, 1, core.AccountType_Normal, -1, 7, startingAsset)
				putMemoTestProperty(t, m.state.Properties, "MEMO_FEE", 17)
				if paid {
					putMemoTestProperty(t, m.state.Properties, "FREE_NET_LIMIT", 0)
					putMemoTestProperty(t, m.state.Properties, "TRANSACTION_FEE", 1)
				}
				return m, parent
			}
			m, parent := fresh()
			first, second := timedFixture(nativeAssetTransfer(t, addrB, 40)), timedFixture(nativeAssetTransfer(t, addrB, 41))
			first.RawData.Data, second.RawData.Data = []byte("one"), []byte("two")
			before := memoView(t, m)
			var fees []bandwidth.Receipt
			deliveries := 0
			m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees, deliveries = rs, deliveries+1 })
			for _, tx := range []*core.Transaction{first, second} {
				if err := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000}); err != nil ||
					memoView(t, m) != before || deliveries != 0 {
					t.Fatalf("each credit alone fits against the parent without persisting fees: %v", err)
				}
			}
			bad := mkBlock(t, 1, parent, 1000, first, second)
			wire := enc(t, bad)
			id, err := block.ID(bad)
			if err != nil {
				t.Fatal(err)
			}
			err = m.PushBlock(bad)
			if err == nil || !strings.Contains(err.Error(), "block 1 tx 1") ||
				!strings.Contains(err.Error(), "recipient asset balance overflow: 9223372036854775767 + 41") ||
				memoView(t, m) != before || len(fees) != 0 || deliveries != 0 ||
				m.khaos.Contains(id) || !bytes.Equal(wire, enc(t, bad)) {
				t.Fatalf("second credit must see first credit and revoke the whole block: %v", err)
			}
			t.Logf("second credit rejected: assets A/B=100/%d A.TRX=2000000 B.TRX=7 stocks=%v head=0 receipts=0: %v",
				startingAsset, before.stocks, err)

			fixed := timedFixture(nativeAssetTransfer(t, addrB, 40))
			fixed.RawData.Data = []byte("two")
			var net int64
			if paid {
				net = int64(proto.Size(first) + proto.Size(fixed) + 2*64)
			}
			good := mkBlock(t, 1, parent, 1000, first, fixed)
			if err := m.PushBlock(good); err != nil {
				t.Fatal(err)
			}
			after := memoView(t, m)
			clean, _ := fresh()
			if err := clean.PushBlock(good); err != nil || memoView(t, clean) != after {
				t.Fatalf("a fresh parent and rolled-back parent disagree: %v", err)
			}
			if err := m.PushBlock(good); err != nil || after != memoView(t, m) || deliveries != 1 {
				t.Fatalf("duplicate recovery charged again: %v", err)
			}
			a, ea := m.state.Accounts.Get(addrA)
			b, eb := m.state.Accounts.Get(addrB)
			if ea != nil || eb != nil || a.GetBalance() != 2_000_000-34-net || b.GetBalance() != 7 ||
				a.GetAssetV2()[nativeTestAsset] != 20 || b.GetAssetV2()[nativeTestAsset] != math.MaxInt64 ||
				len(fees) != 2 || fees[0].MemoFee != 17 || fees[1].MemoFee != 17 ||
				fees[0].NetFee+fees[1].NetFee != net || after.stocks != [3]int64{54 + net, 40 + net, 60} ||
				(paid && after.public != before.public) || (!paid && after.public.Usage <= before.public.Usage) {
				t.Fatalf("corrected credits or stocks differ: A=%v B=%v stocks=%v fees=%+v", a, b, after.stocks, fees)
			}
			t.Logf("corrected once: assets A/B=20/%d A.TRX=%d B.TRX=7 net=%d memo=34 stocks=%v head=1 receipts=2",
				b.GetAssetV2()[nativeTestAsset], a.GetBalance(), net, after.stocks)
		})
	}
}

func TestManagerNativeRecipientCorruptionIsNotActivation(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, reason string
		row                  proto.Message // nil: malformed bytes instead of a capsule
		asset                bool
	}{
		{"bad TRX account", "a/", "read transfer recipient", nil, false},
		{"bad TRC10 account", "a/", "read transfer recipient", nil, true},
		{"wrong account address", "a/", "account address mismatch", &core.Account{Address: addrC}, false},
		{"bad contract metadata", "m/", "read contract metadata", nil, false},
		{"wrong contract metadata address", "m/", "contract metadata address mismatch", &core.SmartContract{ContractAddress: addrC}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := nativeRecipientManager(t, 0, 1, core.AccountType_Contract, 0, 7, 0)
			key := append([]byte(tc.prefix), addrB...)
			input := []byte{0xff}
			if tc.row != nil {
				input = enc(t, tc.row)
			}
			if err := m.db.Put(key, input); err != nil {
				t.Fatal(err)
			}
			owner, err := m.db.Get(append([]byte("a/"), addrA...))
			if err != nil {
				t.Fatal(err)
			}
			tx := timedTransfer(t, addrA, addrB, 100)
			if tc.asset {
				tx = timedFixture(nativeAssetTransfer(t, addrB, 40))
			}
			deliveries := 0
			m.SetFeeReceiptSink(func(_ int64, _ []bandwidth.Receipt) { deliveries++ })
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			after, e1 := m.db.Get(key)
			afterOwner, e2 := m.db.Get(append([]byte("a/"), addrA...))
			if pre == nil || push == nil || !strings.Contains(pre.Error(), tc.reason) || !strings.Contains(push.Error(), tc.reason) ||
				e1 != nil || e2 != nil || !bytes.Equal(after, input) || !bytes.Equal(afterOwner, owner) ||
				deliveries != 0 || m.Head().Num != 0 || memoFeeStocks(t, m) != [3]int64{20, 40, 60} {
				t.Fatalf("corruption must not be treated as absent nor written over: %v / %v", pre, push)
			}
			t.Logf("original row preserved, no new account or receipt: %v", push)
		})
	}
}

func TestManagerNativeRecipientTypeAndVersionSources(t *testing.T) {
	for _, tc := range []struct {
		name           string
		kind           core.AccountType
		forbid, compat int64
		meta           int32
		reject         string
	}{
		{"code cannot substitute for required contract metadata", core.AccountType_Contract, 0, 1, -1, "missing contract metadata"},
		{"code and metadata cannot turn a normal account into a contract", core.AccountType_Normal, 1, 1, 1, ""},
		{"block version cannot activate a disabled historical switch", core.AccountType_Contract, 0, 0, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := nativeRecipientManager(t, tc.forbid, tc.compat, tc.kind, tc.meta, 7, 0)
			if err := m.state.Contracts.PutCode(addrB, []byte{0}); err != nil {
				t.Fatal(err)
			}
			tx := timedTransfer(t, addrA, addrB, 100)
			before := memoView(t, m)
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000, Version: 35})
			if memoView(t, m) != before {
				t.Fatal("pre-execution changed its parent")
			}
			b := mkBlock(t, 1, parent, 1000, tx)
			b.BlockHeader.RawData.Version = 35
			err := m.PushBlock(b)
			if tc.reject != "" {
				if pre == nil || err == nil || !strings.Contains(pre.Error(), tc.reject) ||
					!strings.Contains(err.Error(), tc.reject) || memoView(t, m) != before {
					t.Fatalf("expected %q without edits: %v / %v", tc.reject, pre, err)
				}
			} else if pre != nil || err != nil || bal(t, m, addrB) != 107 {
				t.Fatalf("state policy should allow credit: %v / %v", pre, err)
			}
		})
	}
}
