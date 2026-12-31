package node

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestManagerWalletResourcesUseOneHead(t *testing.T) {
	base := &priceKV76{MemKV: db.NewMemKV(), t: t}
	m := NewManager(db.NewDatabase(base), 8)
	base.m = m // priceKV76 also asserts the read lock on every Get
	header := priceLocalHead76(t, m)
	addr := bytes.Repeat([]byte{0x41}, 21)
	if a, h, err := m.LocalAccountResourceAtHead(addr); err != nil || a != nil || h.Header == nil {
		t.Fatalf("absent account: %v %+v %v", a, h, err)
	}
	if err := m.state.Accounts.Put(&core.Account{Address: addr, Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Properties.PutInt64([]byte("TOTAL_NET_WEIGHT"), 1); err != nil {
		t.Fatal(err)
	}
	writes := base.writes
	a, view, err := m.LocalAccountResourceAtHead(addr)
	if err != nil || view.Header == nil || a.GetNetLimit() == 0 || a.GetNetLimit() != a.GetTotalNetLimit() {
		t.Fatalf("resource read: %v %+v %v", a, view, err)
	}
	params, other, err := m.LocalChainParametersAtHead()
	if err != nil || view.ID != other.ID || other.GenesisID != m.vmGenesisID || len(params.GetChainParameter()) == 0 || writes != base.writes {
		t.Fatalf("parameter read: %+v %v writes=%d", other, err, base.writes-writes)
	}
	view.Header.Timestamp++
	if view.Header.Timestamp == header.Timestamp {
		t.Fatal("returned live block header")
	}
	if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(header.Timestamp - 1); err != nil {
		t.Fatal(err)
	}
	if result, _, err := m.LocalAccountResourceAtHead(addr); err == nil || result != nil {
		t.Fatal("served resources from a stale clock")
	}
	if result, _, err := m.LocalChainParametersAtHead(); err == nil || result != nil {
		t.Fatal("served parameters from a stale clock")
	}
}

func TestWalletAccountProjectionAtHeadAndSolid(t *testing.T) {
	m := nileChildManager(t)
	parent := m.HeadBlock()
	epoch := parent.BlockHeader.RawData.Timestamp - 30000*3000
	if err := m.state.Properties.SaveResourceGenesisTimestamp(epoch); err != nil {
		t.Fatal(err)
	}
	row := &core.Account{
		Address: addrB, NetUsage: 100, LatestConsumeTime: 29950, NetWindowSize: 100,
		FreeNetUsage: 28800, LatestConsumeFreeTime: 15600,
		AccountResource: &core.Account_AccountResource{
			EnergyUsage: 80, LatestConsumeTimeForEnergy: 29980,
			EnergyWindowOptimized: true, EnergyWindowSize: 80000,
		},
		FrozenV2: []*core.Account_FreezeV2{
			{Type: core.ResourceCode_ENERGY, Amount: 7}, {Type: core.ResourceCode_BANDWIDTH, Amount: 3},
		},
	}
	if err := m.state.Accounts.Put(row); err != nil {
		t.Fatal(err)
	}
	if err := m.PushBlock(nileChild(t, m, parent, 1)); err != nil {
		t.Fatal(err)
	}
	key := append([]byte("a/"), addrB...)
	before, err := m.db.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	check := func(a *core.Account, r *apiProto.AccountResourceMessage, net, free, energy int64) {
		t.Helper()
		if a.GetLatestConsumeTime() != epoch+29950*3000 || a.GetLatestConsumeFreeTime() != epoch+15600*3000 ||
			a.GetAccountResource().GetLatestConsumeTimeForEnergy() != epoch+29980*3000 {
			t.Fatalf("wrong consume times: %v", a)
		}
		if a.NetUsage != net || a.FreeNetUsage != free || a.AccountResource.EnergyUsage != energy ||
			a.NetUsage != r.GetNetUsed() || a.FreeNetUsage != r.GetFreeNetUsed() || a.AccountResource.EnergyUsage != r.GetEnergyUsed() {
			t.Fatalf("want net/free/energy %d/%d/%d: account %v, resource %v", net, free, energy, a, r)
		}
		if len(a.FrozenV2) != 3 || !proto.Equal(a.FrozenV2[0], row.FrozenV2[1]) || !proto.Equal(a.FrozenV2[1], row.FrozenV2[0]) ||
			a.FrozenV2[2].Type != core.ResourceCode_TRON_POWER || a.FrozenV2[2].Amount != 0 {
			t.Fatalf("wrong frozenV2: %v", a.FrozenV2)
		}
	}
	local, _, id, _, err := m.LocalAccountAtHead(addrB)
	if err != nil {
		t.Fatal(err)
	}
	res, head, err := m.LocalAccountResourceAtHead(addrB)
	if err != nil || head.ID != id {
		t.Fatalf("head resource: %v, %v", head, err)
	}
	// At +1 slot the rounded free bandwidth average is 499965.
	check(local, res, 49, 14398, 59)
	if legacy, err := m.Account(addrB); err != nil || !proto.Equal(legacy, local) {
		t.Fatalf("legacy account: %v, %v", legacy, err)
	}
	solid, anchor, err := m.ReadVerifiedNileSolidAccount(addrB)
	if err != nil {
		t.Fatal(err)
	}
	res, h, err := m.ReadVerifiedNileSolidAccountResource(addrB)
	if err != nil || h.ID != anchor.ID || h.ID == id {
		t.Fatalf("solid resource: %v, %v", h, err)
	}
	check(solid, res, 50, 14400, 60)
	local.AccountResource.EnergyUsage++
	solid.FrozenV2[0].Amount++
	after, err := m.db.Get(key)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("stored account changed: %v", err)
	}
}

func TestWalletAccountPreservesMillisAndUnsetClocks(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 8)
	head := priceLocalHead76(t, m)
	row := &core.Account{Address: addrB, LatestConsumeTime: head.Timestamp - 3000}
	if err := m.state.Accounts.Put(row); err != nil {
		t.Fatal(err)
	}
	if got, _, _, _, err := m.LocalAccountAtHead(addrB); err != nil || !proto.Equal(got, row) {
		t.Fatalf("changed millisecond or unset clocks: %v, %v", got, err)
	}
}
