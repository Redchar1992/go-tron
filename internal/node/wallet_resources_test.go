package node

import (
	"bytes"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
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
