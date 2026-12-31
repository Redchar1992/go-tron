package node

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/api"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestSampleSolidBalance(t *testing.T) {
	const sun = 1_000_000
	store := db.NewMemKV()
	m := nileChildManagerWithStore(t, store)
	if _, err := m.SampleSolidBalance(); err == nil {
		t.Fatal("no transfer recipient at import")
	}
	putMemoTestProperty(t, m.state.Properties, "TOTAL_SIGN_NUM", 5)
	putMemoTestProperty(t, m.state.Properties, "MAINTENANCE_TIME_INTERVAL", 21_600_000)
	owner := checkpointTestKey(t, driftOwnerKey).Address()
	for _, a := range []*core.Account{{Address: owner, Balance: 1000 * sun}, {Address: addrB, Balance: 500 * sun}} {
		if err := m.state.Accounts.Put(a); err != nil {
			t.Fatal(err)
		}
	}
	transfer := func(amount int64) *core.Block {
		t.Helper()
		b := driftBlock(t, m, core.Transaction_Contract_TransferContract, &core.TransferContract{
			OwnerAddress: owner, ToAddress: addrB, Amount: amount * sun,
		}, core.Transaction_Result_SUCCESS)
		if err := m.PushBlock(b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	putMemoTestProperty(t, m.state.Properties, "FREE_NET_LIMIT", 4900)
	first := transfer(100)
	second := transfer(23)
	putMemoTestProperty(t, m.state.Properties, "FREE_NET_LIMIT", 5100)
	for i := 0; i < 17; i++ {
		if err := m.PushBlock(nileChild(t, m, m.HeadBlock(), 1)); err != nil {
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
		acct, head, err := m.ReadVerifiedNileSolidAccount(addrB)
		if err != nil || acct.GetBalance() != 600*sun || head.Header.GetNumber() != 3 || !bytes.Equal(head.ID[:], localBlockID(t, first)) {
			t.Fatalf("solid account %v, head %v, error %v", acct, head, err)
		}
		resource, h, err := m.ReadVerifiedNileSolidAccountResource(addrB)
		if err != nil || resource.GetFreeNetLimit() != 4900 || h.ID != head.ID {
			t.Fatalf("solid resource %v, error %v", resource, err)
		}
		params, h, err := m.ReadVerifiedNileSolidChainParameters()
		var free int64
		for _, p := range params.GetChainParameter() {
			if p.Key == "getFreeNetLimit" {
				free = p.Value
			}
		}
		if err != nil || free != 4900 || h.ID != head.ID {
			t.Fatalf("solid parameter %d, error %v", free, err)
		}
		row, h, err := m.ReadVerifiedNileSolidTransaction(actuator.TxID(first.Transactions[0]), true)
		if err != nil || row == nil || row.Info.GetBlockNumber() != 3 || row.BlockID != head.ID || h.ID != head.ID {
			t.Fatalf("solid receipt %v, error %v", row, err)
		}
		row, h, err = m.ReadVerifiedNileSolidTransaction(actuator.TxID(second.Transactions[0]), false)
		if err != api.ErrSolidTxIndexIncomplete || row != nil || h.ID != head.ID {
			t.Fatalf("head transaction at solid %v, error %v", row, err)
		}
		got, err := m.SampleSolidBalance()
		if err != nil || got.Height != 3 || !bytes.Equal(got.BlockID[:], localBlockID(t, first)) ||
			!bytes.Equal(got.Account[:], addrB) || got.SUN != 600*sun || bal(t, m, addrB) != 623*sun {
			t.Fatalf("expected 600 at solid, 623 at head: %+v, %v", got, err)
		}
	}
	check()
	ref := m.applied[0]
	m.applied[0].id = localBlockID(t, m.HeadBlock())
	if _, err := m.SampleSolidBalance(); err == nil || !strings.Contains(err.Error(), "session") {
		t.Fatalf("accepted mismatched session: %v", err)
	}
	m.applied[0] = ref
	// The same point must remain queryable after it moves to the base.
	if err := m.flushAppliedPrefixUnsafe(1); err != nil {
		t.Fatal(err)
	}
	check()
	// A bad base marker can be hidden by a perfectly valid head marker.
	if err := store.Put([]byte(localTxIndexTip), localBlockID(t, m.HeadBlock())); err != nil {
		t.Fatal(err)
	}
	if a, _, err := m.ReadVerifiedNileSolidAccount(addrB); err == nil || a != nil {
		t.Fatal("served account with a bad solid index tip")
	}
	if _, err := m.SampleSolidBalance(); err == nil || !strings.Contains(err.Error(), "index tip") {
		t.Fatalf("accepted bad solid index marker: %v", err)
	}
}
