package node

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	gotcrypto "github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Parent of mainnet #86495208, not the child header and not block height.
const wireParentMS int64 = 1_790_157_948_000
const wireParentSlot int64 = 596_719_316

func wireManager(t *testing.T) (*Manager, []byte) {
	t.Helper()
	m, gen := feeManager(t, 2_000_000)
	parent := mkBlock(t, 1, gen, wireParentMS)
	if err := m.PushBlock(parent); err != nil {
		t.Fatal(err)
	}
	id, err := block.ID(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	return m, id
}

func TestManagerBandwidthKeepsRecentRawStake(t *testing.T) {
	m, parent := wireManager(t)
	st := m.State()
	for k, v := range map[string]int64{"FREE_NET_LIMIT": 0, "TOTAL_NET_LIMIT": 600, "TOTAL_NET_WEIGHT": 1, "UNFREEZE_DELAY_DAYS": 14, "ALLOW_CANCEL_ALL_UNFREEZE_V2": 1} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	a := &core.Account{Address: addrA, Balance: 2_000_000, Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}, NetUsage: 600, LatestConsumeTime: wireParentSlot, NetWindowSize: 10_777, NetWindowOptimized: true}
	if err := st.Accounts.Put(a); err != nil {
		t.Fatal(err)
	}
	tx := transfer(t, addrA, addrB, 10)
	tx.RawData.Expiration = wireParentMS + shortFixtureExpirationMS
	n, err := bandwidth.Size(tx)
	if err != nil {
		t.Fatal(err)
	}
	var fees []bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = rs })
	if err := m.PushBlock(mkBlock(t, 2, parent, wireParentMS+3000, tx)); err != nil {
		t.Fatal(err)
	}
	got, err := st.Accounts.Get(addrA)
	if err != nil {
		t.Fatal(err)
	}
	if len(fees) != 1 || fees[0].NetFee != int64(n)*10 || got.NetUsage != 600 || got.LatestConsumeTime != wireParentSlot || got.NetWindowSize != 10_777 || got.LatestOprationTime != wireParentMS {
		t.Fatalf("same-slot stake must remain exhausted: fees=%+v usage=%d slot=%d window=%d operationMs=%d", fees, got.NetUsage, got.LatestConsumeTime, got.NetWindowSize, got.LatestOprationTime)
	}
}

func TestManagerSharesAndRevokesPublicBandwidth(t *testing.T) {
	m, parent := wireManager(t)
	st := m.State()
	s, err := gotcrypto.NewBlockSignerHex("0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	first := transfer(t, s.Address(), addrB, 1)
	first.RawData.Expiration = wireParentMS + shortFixtureExpirationMS
	sig, err := s.Sign(actuator.TxID(first))
	if err != nil {
		t.Fatal(err)
	}
	first.Signature = [][]byte{sig}
	next := transfer(t, addrA, addrB, 2)
	next.RawData.Expiration = wireParentMS + shortFixtureExpirationMS
	size, err := bandwidth.Size(first)
	if err != nil {
		t.Fatal(err)
	}
	size2, err := bandwidth.Size(next)
	if err != nil {
		t.Fatal(err)
	}
	old := wireParentSlot - 14_400
	if err := st.Accounts.Put(&core.Account{Address: s.Address(), Balance: 10_000, FreeNetUsage: 80, LatestConsumeFreeTime: old}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]int64{"FREE_NET_LIMIT": 600, "PUBLIC_NET_LIMIT": 75 + int64(size), "PUBLIC_NET_USAGE": 150, "PUBLIC_NET_TIME": old} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	check := func(public, publicSlot, free, freeSlot int64) {
		t.Helper()
		for k, want := range map[string]int64{"PUBLIC_NET_USAGE": public, "PUBLIC_NET_TIME": publicSlot} {
			got, ok, err := st.Properties.GetInt64([]byte(k))
			if err != nil || !ok || got != want {
				t.Fatalf("%s=%d want %d (present %t, %v)", k, got, want, ok, err)
			}
		}
		a, err := st.Accounts.Get(s.Address())
		if err != nil || a.FreeNetUsage != free || a.LatestConsumeFreeTime != freeSlot {
			t.Fatalf("wrong payer free usage/slot: %+v, %v", a, err)
		}
	}
	if _, err := m.PushTransaction(first); err != nil {
		t.Fatal(err)
	}
	check(150, old, 80, old) // mempool admission cannot spend the global pool
	zero := transfer(t, addrA, addrB, 0)
	zero.RawData.Expiration = wireParentMS + shortFixtureExpirationMS
	if err := m.PushBlock(mkBlock(t, 2, parent, wireParentMS+3000, first, zero)); err == nil {
		t.Fatal("accepted invalid second transfer")
	}
	check(150, old, 80, old) // block rollback must restore both the account and the shared quota
	var fees []bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = rs })
	if err := m.PushBlock(mkBlock(t, 2, parent, wireParentMS+3000, first, next)); err != nil {
		t.Fatal(err)
	}
	if len(fees) != 2 || fees[0].FreeNetUsage != int64(size) || fees[1].NetFee != 10*int64(size2) {
		t.Fatalf("second payer cannot reuse global quota: %+v", fees)
	}
	check(75+int64(size), wireParentSlot, 40+int64(size), wireParentSlot)
}
