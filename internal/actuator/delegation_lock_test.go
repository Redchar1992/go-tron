package actuator

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func grantWithPeriod(t *testing.T, from, to []byte, period int64) *core.Transaction {
	t.Helper()
	tx := delegateTx(t, from, to, 1_000_000, core.ResourceCode_ENERGY, true)
	c := tx.RawData.Contract[0]
	var op core.DelegateResourceContract
	if err := c.Parameter.UnmarshalTo(&op); err != nil {
		t.Fatal(err)
	}
	op.LockPeriod = period
	if err := c.Parameter.MarshalFrom(&op); err != nil {
		t.Fatal(err)
	}
	return tx
}
func TestNativeDelegateLockWindows(t *testing.T) {
	from, to := addr21(85), addr21(86)
	const now int64 = 1600000000000
	setup := func(t *testing.T, limit int64) *state.State {
		st, _ := newChainState(t, from, 10_000_000, now)
		enableStake2(t, st)
		for k, v := range map[string]int64{"ALLOW_DELEGATE_RESOURCE": 1, "MAX_DELEGATE_LOCK_PERIOD": limit} {
			if err := st.Properties.PutInt64([]byte(k), v); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.Accounts.Put(&core.Account{Address: to}); err != nil {
			t.Fatal(err)
		}
		mustApply(t, st, freezeV2Tx(t, from, 6_000_000, core.ResourceCode_ENERGY))
		return st
	}
	for _, limit := range []int64{defaultDelegateSlots - 1, defaultDelegateSlots, defaultDelegateSlots + 1} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			st := setup(t, limit)
			mustApply(t, st, grantWithPeriod(t, from, to, 2))
			d, err := st.Delegated.GetV2(from, to, true)
			want := defaultDelegateSlots
			if limit > defaultDelegateSlots {
				want = 2
			}
			if err != nil || d.GetExpireTimeForEnergy() != now+3000*want {
				t.Fatalf("forked lock: %+v %v", d, err)
			}
		})
	}
	st := setup(t, 100000)
	mustApply(t, st, grantWithPeriod(t, from, to, 10))
	if _, err := Apply(st, grantWithPeriod(t, from, to, 9), BlockContext{}); err == nil || !strings.Contains(err.Error(), "shorter") {
		t.Fatalf("shortened live lock: %v", err)
	}
	mustApply(t, st, grantWithPeriod(t, from, to, 10))
	mustApply(t, st, grantWithPeriod(t, from, to, 11))
	d, err := st.Delegated.GetV2(from, to, true)
	if err != nil || d.FrozenBalanceForEnergy != 3_000_000 || d.ExpireTimeForEnergy != now+33000 {
		t.Fatalf("relock: %+v %v", d, err)
	}
	recall := unDelegateTx(t, from, to, 3_000_000, core.ResourceCode_ENERGY)
	for _, delta := range []int64{-1, 0, 1} {
		if err := st.Properties.SaveLatestBlockHeaderTimestamp(now + 33000 + delta); err != nil {
			t.Fatal(err)
		}
		_, err := Apply(st, recall, BlockContext{})
		if (delta > 0) != (err == nil) {
			t.Fatalf("expiry %+d: %v", delta, err)
		}
	}
	for _, lock := range []bool{false, true} {
		if _, err := st.Delegated.GetV2(from, to, lock); !errors.Is(err, db.ErrNotFound) {
			t.Fatal("fully recalled row was not deleted")
		}
	}
	if st.DelegatedIndex.HasEdge(3, from, to) || st.DelegatedIndex.HasEdge(4, to, from) {
		t.Fatal("fully recalled edge retained")
	}
	for _, flag := range []int64{0, 2} {
		if err := st.Properties.PutInt64([]byte("ALLOW_DELEGATE_RESOURCE"), flag); err != nil {
			t.Fatal(err)
		}
		if _, err := Apply(st, grantWithPeriod(t, from, to, 5), BlockContext{}); err == nil {
			t.Fatal("grant with disabled delegation")
		}
	}
}
