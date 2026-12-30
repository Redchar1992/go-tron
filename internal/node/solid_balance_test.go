package node

import (
	"bytes"
	"strings"
	"testing"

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
	first := transfer(100)
	transfer(23)
	for i := 0; i < 17; i++ {
		if err := m.PushBlock(nileChild(t, m, m.HeadBlock(), 1)); err != nil {
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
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
	if _, err := m.SampleSolidBalance(); err == nil || !strings.Contains(err.Error(), "index tip") {
		t.Fatalf("accepted bad solid index marker: %v", err)
	}
}
