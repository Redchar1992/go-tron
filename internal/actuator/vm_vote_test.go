package actuator

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func voteWorld(st *state.State) *vmExecutionState {
	return &vmExecutionState{chainIDState: &chainIDState{vmStateDB: newVMStateDB(st, nil)}, ctx: &Context{State: st}}
}

func TestVMVoteSettlementAndRecast(t *testing.T) {
	owner, old, sr := addr21(5), addr21(6), addr21(7)
	st, d := newState(t, owner, 1000)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.Properties.PutInt64([]byte("ALLOW_TVM_VOTE"), 1))
	must(st.Properties.SaveCurrentCycleNumber(4))
	must(st.Witnesses.Put(&core.Witness{Address: sr, VoteCount: 21}))
	must(st.Witnesses.Put(&core.Witness{Address: old, VoteCount: 23}))
	must(st.Accounts.Put(&core.Account{Address: owner, Type: core.AccountType_Contract, Balance: 1000, Allowance: 7,
		Votes:    []*core.Vote{{VoteAddress: old, VoteCount: 2}},
		FrozenV2: []*core.Account_FreezeV2{{Amount: 5_000_000}}}))
	must(st.Delegation.SetBeginCycle(owner, 1))
	must(st.Delegation.SetEndCycle(owner, 2))
	must(st.Delegation.SetAccountVote(1, owner, &state.AccountVote{Addresses: [][]byte{old}, Counts: []int64{5}}))
	for cycle, vi := range map[int64]int64{0: 1, 1: 3, 3: 8} {
		must(st.Delegation.SetWitnessVi(cycle, old, new(big.Int).Mul(big.NewInt(vi), state.DecimalOfViReward)))
	}
	d.BuildSession()
	w := voteWorld(st)
	cast := func(v ...tvm.WitnessVote) {
		t.Helper()
		ok, err := w.TVMVoteWitness(owner, v)
		if err != nil || !ok {
			t.Fatalf("vote rejected: %v", err)
		}
	}
	cast(tvm.WitnessVote{Address: sr, Count: 2}, tvm.WitnessVote{Address: old, Count: 0}, tvm.WitnessVote{Address: sr, Count: 3})
	// 7 allowance + 5*(3-1) from the snapshot + 2*(8-3) from the
	// previous list. The new five votes cannot earn any of those rewards.
	if n, e := w.TVMRewardBalance(owner); e != nil || n != 27 {
		t.Fatalf("reward %d %v", n, e)
	}
	if n, e := w.TVMVotes(owner, sr); e != nil || n != 5 {
		t.Fatal("missing merged votes")
	}
	if n, e := w.TVMVotes(owner, old); e != nil || n != 0 {
		t.Fatal("zero vote not removed")
	}
	if n, ok, e := w.TVMWitnessVotes(sr); e != nil || !ok || n != 21 {
		t.Fatal("tallied before maintenance")
	}
	afterFirst := w.Snapshot()
	cast()
	if n, e := w.TVMVotes(owner, nil); e != nil || n != 0 {
		t.Fatal("failed to clear votes")
	}
	if n, e := w.TVMWithdrawReward(owner, 45000); e != nil || n != 27 {
		t.Fatalf("withdraw %d %v", n, e)
	}
	if n, e := w.TVMWithdrawReward(owner, 46000); e != nil || n != 0 {
		t.Fatal("duplicate reward")
	}
	if n, e := w.TVMRewardBalance(owner); e != nil || n != 0 || w.GetBalance(owner).Uint64() != 1027 {
		t.Fatal("pending reward or balance stale")
	}
	w.RevertToSnapshot(afterFirst)
	if n, e := w.TVMRewardBalance(owner); e != nil || n != 27 || w.GetBalance(owner).Uint64() != 1000 {
		t.Fatal("withdrawal survived revert")
	}
	if n, e := w.TVMVotes(owner, nil); e != nil || n != 5 {
		t.Fatal("revert lost earlier votes")
	}
	must(w.Flush())
	begin, err := st.Delegation.GetBeginCycle(owner)
	must(err)
	end, err := st.Delegation.GetEndCycle(owner)
	must(err)
	snap, err := st.Delegation.GetAccountVote(4, owner)
	must(err)
	if begin != 4 || end != 5 || snap == nil || len(snap.Counts) != 1 || snap.Counts[0] != 2 || !bytes.Equal(snap.Addresses[0], old) {
		t.Fatal("wrong opening snapshot")
	}
	prev, err := st.Votes.Get(owner)
	must(err)
	if len(prev.NewVotes) != 1 || prev.NewVotes[0].VoteCount != 5 || len(prev.OldVotes) != 1 || prev.OldVotes[0].VoteCount != 2 {
		t.Fatal("wrong merged vote record")
	}
	// A second transaction in the same cycle keeps the original tally
	// and its reward snapshot, even after two more calls.
	w = voteWorld(st)
	cast(tvm.WitnessVote{Address: sr, Count: 4})
	cast(tvm.WitnessVote{Address: sr, Count: 1})
	must(w.Flush())
	curr, err := st.Votes.Get(owner)
	must(err)
	account, err := st.Accounts.Get(owner)
	must(err)
	snap, err = st.Delegation.GetAccountVote(4, owner)
	must(err)
	if len(curr.OldVotes) != 1 || curr.OldVotes[0].VoteCount != 2 || len(account.Votes) != 1 || account.Votes[0].VoteCount != 1 || account.Allowance != 27 || snap.Counts[0] != 2 {
		t.Fatal("recast changed reward history")
	}
	d.Revoke()
	if _, err = st.Votes.Get(owner); !errors.Is(err, db.ErrNotFound) {
		t.Fatal("pending votes escaped block rollback")
	}
	if n, e := st.Delegation.GetBeginCycle(owner); e != nil || n != 1 {
		t.Fatal("cycle escaped block rollback")
	}
	if snap, e := st.Delegation.GetAccountVote(4, owner); e != nil || snap != nil {
		t.Fatal("snapshot escaped block rollback")
	}
}

func TestVMVoteRejectsWithoutSettlement(t *testing.T) {
	owner, sr := addr21(8), addr21(9)
	st, _ := newState(t, owner, 100)
	for _, err := range []error{
		st.Accounts.Put(&core.Account{Address: owner, Balance: 100, Allowance: 3, FrozenV2: []*core.Account_FreezeV2{{Amount: 2_999_999}}}),
		st.Witnesses.Put(&core.Witness{Address: sr}),
		st.Properties.SaveCurrentCycleNumber(4),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, votes := range map[string][]tvm.WitnessVote{
		"overdraw":        {{Address: sr, Count: 3}},
		"missing witness": {{Address: addr21(12), Count: 0}},
		"negative":        {{Address: sr, Count: -1}},
		"overflow":        {{Address: sr, Count: math.MaxInt64}},
		"aggregate":       {{Address: sr, Count: 1}, {Address: sr, Count: 2}},
		"too many":        make([]tvm.WitnessVote, 31),
	} {
		t.Run(name, func(t *testing.T) {
			w := voteWorld(st)
			if ok, err := w.TVMVoteWitness(owner, votes); ok || err != nil {
				t.Fatalf("vote result %t err=%v", ok, err)
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if n, err := st.Delegation.GetBeginCycle(owner); err != nil || n != 0 {
				t.Fatal("advanced on invalid vote")
			}
			if present, err := st.Votes.Has(owner); err != nil || present {
				t.Fatal("invalid vote was stored")
			}
		})
	}
}

func TestVMWithdrawRewardBoundaries(t *testing.T) {
	owner := addr21(50)
	for _, tc := range []struct {
		name               string
		balance, allowance int64
		guard, missingList bool
		want, begin        int64
	}{
		{"genesis", 3, 7, true, false, 0, 0},
		{"registered missing config", 3, 7, false, true, 0, 0},
		{"not a genesis witness", 3, 7, false, false, 7, 6},
		{"overflow", math.MaxInt64 - 3, 7, false, false, 0, 0},
		{"zero", 3, 0, false, false, 0, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := newState(t, owner, tc.balance)
			checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_TVM_VOTE"), 1))
			if err := st.Accounts.Put(&core.Account{Address: owner, Balance: tc.balance, Allowance: tc.allowance, LatestWithdrawTime: 11}); err != nil {
				t.Fatal(err)
			}
			if err := st.Witnesses.Put(&core.Witness{Address: owner}); err != nil {
				t.Fatal(err)
			}
			if err := st.Properties.SaveCurrentCycleNumber(5); err != nil {
				t.Fatal(err)
			}
			w := voteWorld(st)
			if !tc.missingList {
				w.ctx.Block.IsGenesisWitness = func(a []byte) bool { return tc.guard && bytes.Equal(owner, a) }
			}
			got, err := w.TVMWithdrawReward(owner, 77000)
			if got != tc.want || (err != nil) != tc.missingList || (w.inputErr != nil) != tc.missingList {
				t.Fatalf("payout %d error %v", got, err)
			}
			if err = w.Flush(); err != nil {
				t.Fatal(err)
			}
			acct, err := st.Accounts.Get(owner)
			if err != nil {
				t.Fatal(err)
			}
			when := int64(11)
			if tc.want > 0 {
				when = 77000
			}
			if acct.Balance != tc.balance+tc.want || acct.Allowance != tc.allowance-tc.want || acct.LatestWithdrawTime != when {
				t.Fatal("bad payout")
			}
			if begin, e := st.Delegation.GetBeginCycle(owner); e != nil || begin != tc.begin {
				t.Fatalf("begin is %d err=%v", begin, e)
			}
		})
	}
}

func TestVMVoteChildRevertAndConstantCall(t *testing.T) {
	payer, parent, child, sr := addr21(1), addr21(2), addr21(3), addr21(4)
	st, d := newState(t, payer, 2_000_000_000)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.Properties.PutInt64([]byte("ALLOW_TVM_VOTE"), 1))
	must(st.Properties.SaveCurrentCycleNumber(3))
	must(st.Accounts.Put(&core.Account{Address: parent, Type: core.AccountType_Contract}))
	must(st.Accounts.Put(&core.Account{Address: child, Type: core.AccountType_Contract, Allowance: 91, Votes: []*core.Vote{{VoteAddress: sr, VoteCount: 2}}}))
	// Clear all votes, withdraw, return payout. The constant call must
	// execute these instructions and discard the entire working state.
	childCode := []byte{0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0, 0xd8, 0x50, 0xd9, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
	must(st.Contracts.PutCode(child, childCode))
	res, reverted, err := ConstantCall(st, BlockContext{Version: 41, Timestamp: 111999}, payer, child, nil, 0)
	must(err)
	if reverted || len(res) != 32 || binary.BigEndian.Uint64(res[24:]) != 91 {
		t.Fatalf("constant result %x reverted %t", res, reverted)
	}
	check := func() {
		t.Helper()
		a, e := st.Accounts.Get(child)
		must(e)
		if a.Allowance != 91 || len(a.Votes) != 1 || a.Balance != 0 || a.LatestWithdrawTime != 0 {
			t.Fatal("contract state leaked")
		}
		if present, e := st.Votes.Has(child); e != nil || present {
			t.Fatal("vote row leaked")
		}
		if begin, e := st.Delegation.GetBeginCycle(child); e != nil || begin != 0 {
			t.Fatal("reward cursor leaked")
		}
	}
	check()
	childCode[len(childCode)-1] = 0xfd
	must(st.Contracts.PutCode(child, childCode))
	code := append([]byte{0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0, 0x73}, child[1:]...)
	must(st.Contracts.PutCode(parent, append(code, 0x62, 3, 0xff, 0xff, 0xf1, 0x50, 0)))
	r := applyInSession(t, st, d, triggerTx(t, payer, parent, nil), 123).Receipts[0]
	if r.Reverted || r.Energy.EnergyUsageTotal < 50000 || r.Energy.EnergyUsageTotal > 51000 {
		t.Fatalf("expected caught REVERT: %+v", r.Energy)
	}
	check()
	// A bad native cursor is not a zero reward and cannot be caught.
	must(st.DB.Put(append([]byte("dg/bc/"), child...), []byte{1}))
	before, err := st.Accounts.Get(payer)
	must(err)
	d.BuildSession()
	_, err = Apply(st, triggerTx(t, payer, parent, nil), BlockContext{Number: 124, Timestamp: 372000, Version: 41})
	after, readErr := st.Accounts.Get(payer)
	d.Revoke()
	must(readErr)
	if err == nil || before.Balance != after.Balance {
		t.Fatal("corrupt cursor billed as a VM result")
	}
}

func TestVMVotePowerMigration(t *testing.T) {
	owner, sr := addr21(11), addr21(12)
	st, _ := newState(t, owner, 0)
	for k, v := range map[string]int64{"UNFREEZE_DELAY_DAYS": 14, "ALLOW_NEW_RESOURCE_MODEL": 1, "ALLOW_TVM_VOTE": 1} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Witnesses.Put(&core.Witness{Address: sr}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ old, want int64 }{{-1, 3}, {0, 7}, {5_000_000, 8}} {
		a := &core.Account{Address: owner, OldTronPower: tc.old, TronPower: &core.Account_Frozen{FrozenBalance: 1_000_000},
			FrozenV2: []*core.Account_FreezeV2{{Amount: 4_000_000}, {Type: core.ResourceCode_TRON_POWER, Amount: 2_000_000}}}
		if err := st.Accounts.Put(a); err != nil {
			t.Fatal(err)
		}
		w := voteWorld(st)
		if n, err := w.TVMTotalVotes(owner); err != nil || n != tc.want {
			t.Fatalf("old power %d: got %d %v", tc.old, n, err)
		}
		for _, n := range []int64{tc.want + 1, tc.want} {
			ok, err := w.TVMVoteWitness(owner, []tvm.WitnessVote{{Address: sr, Count: n}})
			if err != nil || ok != (n == tc.want) {
				t.Fatalf("cast %d with old power %d: accepted=%t %v", n, tc.old, ok, err)
			}
		}
	}
}
