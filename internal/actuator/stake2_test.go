package actuator

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// enableStake2 opens Stake2.0: UNFREEZE_DELAY_DAYS = 14.
func enableStake2(t *testing.T, st *state.State) {
	t.Helper()
	if err := st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 14); err != nil {
		t.Fatal(err)
	}
}

func freezeV2Tx(t *testing.T, owner []byte, amount int64, res core.ResourceCode) *core.Transaction {
	t.Helper()
	p, err := anypb.New(&core.FreezeBalanceV2Contract{OwnerAddress: owner, FrozenBalance: amount, Resource: res})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_FreezeBalanceV2Contract, Parameter: p,
	}}}}
}

func unfreezeV2Tx(t *testing.T, owner []byte, amount int64, res core.ResourceCode) *core.Transaction {
	t.Helper()
	p, err := anypb.New(&core.UnfreezeBalanceV2Contract{OwnerAddress: owner, UnfreezeBalance: amount, Resource: res})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_UnfreezeBalanceV2Contract, Parameter: p,
	}}}}
}

func withdrawTx(t *testing.T, owner []byte) *core.Transaction {
	t.Helper()
	p, err := anypb.New(&core.WithdrawExpireUnfreezeContract{OwnerAddress: owner})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_WithdrawExpireUnfreezeContract, Parameter: p,
	}}}}
}

func TestFreezeV2RejectedPreStake2(t *testing.T) {
	owner := addr21(0x31)
	st, _ := newChainState(t, owner, 10_000_000, 1_600_000_000_000) // UNFREEZE_DELAY_DAYS = 0
	if _, err := Apply(st, freezeV2Tx(t, owner, 5_000_000, core.ResourceCode_ENERGY), BlockContext{}); err == nil ||
		!strings.Contains(err.Error(), "not support FreezeV2") {
		t.Fatalf("pre-Stake2.0 FreezeV2 must be rejected, got %v", err)
	}
}

func TestFreezeV2Energy(t *testing.T) {
	owner := addr21(0x32)
	st, _ := newChainState(t, owner, 10_000_000, 1_600_000_000_000)
	enableStake2(t, st)

	mustApply(t, st, freezeV2Tx(t, owner, 3_000_000, core.ResourceCode_ENERGY))
	acct, _ := st.Accounts.Get(owner)
	if frozenV2Amount(acct, core.ResourceCode_ENERGY) != 3_000_000 {
		t.Fatalf("frozenV2 energy = %d, want 3_000_000", frozenV2Amount(acct, core.ResourceCode_ENERGY))
	}
	if acct.GetBalance() != 7_000_000 {
		t.Fatalf("balance = %d, want 7_000_000", acct.GetBalance())
	}
	if w, _ := st.Properties.TotalEnergyWeight(); w != 3 {
		t.Fatalf("TOTAL_ENERGY_WEIGHT = %d, want 3", w)
	}
	// A second freeze accumulates into the same entry.
	mustApply(t, st, freezeV2Tx(t, owner, 2_000_000, core.ResourceCode_ENERGY))
	acct, _ = st.Accounts.Get(owner)
	if frozenV2Amount(acct, core.ResourceCode_ENERGY) != 5_000_000 {
		t.Fatalf("frozenV2 after 2nd freeze = %d, want 5_000_000", frozenV2Amount(acct, core.ResourceCode_ENERGY))
	}
	if w, _ := st.Properties.TotalEnergyWeight(); w != 5 {
		t.Fatalf("TOTAL_ENERGY_WEIGHT = %d, want 5", w)
	}
}

func TestUnfreezeV2AndWithdrawLifecycle(t *testing.T) {
	owner := addr21(0x33)
	const t0 = int64(1_600_000_000_000)
	st, _ := newChainState(t, owner, 10_000_000, t0)
	enableStake2(t, st)
	mustApply(t, st, freezeV2Tx(t, owner, 5_000_000, core.ResourceCode_ENERGY))

	// Unfreeze 4 TRX: moves it into an UnfrozenV2 entry maturing in 14 days; weight drops.
	mustApply(t, st, unfreezeV2Tx(t, owner, 4_000_000, core.ResourceCode_ENERGY))
	acct, _ := st.Accounts.Get(owner)
	if frozenV2Amount(acct, core.ResourceCode_ENERGY) != 1_000_000 {
		t.Fatalf("frozenV2 after unfreeze = %d, want 1_000_000", frozenV2Amount(acct, core.ResourceCode_ENERGY))
	}
	if len(acct.GetUnfrozenV2()) != 1 || acct.GetUnfrozenV2()[0].GetUnfreezeAmount() != 4_000_000 {
		t.Fatalf("unfrozenV2 = %+v", acct.GetUnfrozenV2())
	}
	if acct.GetUnfrozenV2()[0].GetUnfreezeExpireTime() != t0+14*dayMs {
		t.Fatalf("unfreeze expire = %d, want t0+14d", acct.GetUnfrozenV2()[0].GetUnfreezeExpireTime())
	}
	if w, _ := st.Properties.TotalEnergyWeight(); w != 1 {
		t.Fatalf("TOTAL_ENERGY_WEIGHT after unfreeze = %d, want 1", w)
	}
	if acct.GetBalance() != 5_000_000 {
		t.Fatalf("balance during unfreezing must be unchanged, got %d", acct.GetBalance())
	}

	// Withdraw before maturity: nothing.
	mustApply(t, st, withdrawTx(t, owner))
	acct, _ = st.Accounts.Get(owner)
	if acct.GetBalance() != 5_000_000 || len(acct.GetUnfrozenV2()) != 1 {
		t.Fatalf("premature withdraw changed state: bal %d unfrozen %d", acct.GetBalance(), len(acct.GetUnfrozenV2()))
	}

	// After maturity: the 4 TRX returns to spendable balance.
	if err := st.Properties.SaveLatestBlockHeaderTimestamp(t0 + 14*dayMs); err != nil {
		t.Fatal(err)
	}
	mustApply(t, st, withdrawTx(t, owner))
	acct, _ = st.Accounts.Get(owner)
	if acct.GetBalance() != 9_000_000 || len(acct.GetUnfrozenV2()) != 0 {
		t.Fatalf("after mature withdraw: bal %d (want 9_000_000) unfrozen %d (want 0)",
			acct.GetBalance(), len(acct.GetUnfrozenV2()))
	}
}

func TestUnfreezeV2Validation(t *testing.T) {
	owner := addr21(0x34)
	st, _ := newChainState(t, owner, 10_000_000, 1_600_000_000_000)
	enableStake2(t, st)
	mustApply(t, st, freezeV2Tx(t, owner, 3_000_000, core.ResourceCode_ENERGY))

	// unfreeze more than frozen -> error.
	if _, err := Apply(st, unfreezeV2Tx(t, owner, 4_000_000, core.ResourceCode_ENERGY), BlockContext{}); err == nil ||
		!strings.Contains(err.Error(), "invalid unfreeze_balance") {
		t.Fatalf("over-unfreeze: err = %v", err)
	}
	// unfreeze a resource with no stake -> error.
	if _, err := Apply(st, unfreezeV2Tx(t, owner, 1_000_000, core.ResourceCode_BANDWIDTH), BlockContext{}); err == nil ||
		!strings.Contains(err.Error(), "no frozenBalance") {
		t.Fatalf("no-stake unfreeze: err = %v", err)
	}
}

// TestFreezeV2PowersVM: on a Stake2.0 chain, FreezeBalanceV2(ENERGY) makes the caller's
// contract call stake-covered (the V2-fractional derivation running on real state).
func TestFreezeV2PowersVM(t *testing.T) {
	owner := addr21(0x35)
	st, d := newChainState(t, owner, 2_000_000_000, 1_600_000_000_000)
	enableStake2(t, st)

	runtime := []byte{0x60, 0x2a, 0x60, 0x00, 0x55, 0x00}
	res := applyInSession(t, st, d, createTx(t, owner, deployer(runtime)), 1)
	contractAddr := res.Receipts[0].ContractAddress

	// Pre-freeze: all burned.
	res = applyInSession(t, st, d, triggerTx(t, owner, contractAddr, nil), 2)
	if res.Receipts[0].Energy.EnergyFee <= 0 {
		t.Fatalf("pre-freeze want burn, got %+v", res.Receipts[0].Energy)
	}

	// FreezeV2 1000 TRX of energy.
	d.BuildSession()
	if _, err := Apply(st, freezeV2Tx(t, owner, 1_000_000_000, core.ResourceCode_ENERGY),
		BlockContext{Number: 3, Timestamp: 9000, Version: 35}); err != nil {
		t.Fatalf("freezeV2: %v", err)
	}
	if _, err := d.Commit(); err != nil {
		t.Fatal(err)
	}
	if w, _ := st.Properties.TotalEnergyWeight(); w != 1000 {
		t.Fatalf("TOTAL_ENERGY_WEIGHT = %d, want 1000", w)
	}

	// Post-freeze: stake-covered.
	res = applyInSession(t, st, d, triggerTx(t, owner, contractAddr, nil), 4)
	if post := res.Receipts[0].Energy; post.EnergyUsage <= 0 || post.EnergyFee != 0 {
		t.Fatalf("post-freezeV2 want stake-covered, got %+v", post)
	}
}

func cancelAllUnfreezeV2Tx(t *testing.T, owner []byte) *core.Transaction {
	t.Helper()
	p, err := anypb.New(&core.CancelAllUnfreezeV2Contract{OwnerAddress: owner})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{
		RawData: &core.TransactionRaw{
			Contract: []*core.Transaction_Contract{{
				Type:      core.Transaction_Contract_CancelAllUnfreezeV2Contract,
				Parameter: p,
			}},
		},
	}
}

func TestCancelAllUnfreezeV2(t *testing.T) {
	owner := addr21(0x39)
	st, _ := newChainState(t, owner, 5_000_000, 10_000)
	enableStake2(t, st)

	if err := st.Accounts.Put(&core.Account{
		Address: owner,
		Balance: 5_000_000,
		FrozenV2: []*core.Account_FreezeV2{
			{Type: core.ResourceCode_BANDWIDTH, Amount: 2_000_000},
			{Type: core.ResourceCode_ENERGY, Amount: 3_000_000},
		},
		UnfrozenV2: []*core.Account_UnFreezeV2{
			{Type: core.ResourceCode_BANDWIDTH, UnfreezeAmount: 4_000_000, UnfreezeExpireTime: 5_000},  // matured -> withdraw to balance
			{Type: core.ResourceCode_BANDWIDTH, UnfreezeAmount: 6_000_000, UnfreezeExpireTime: 20_000}, // active -> cancel & re-freeze
			{Type: core.ResourceCode_ENERGY, UnfreezeAmount: 7_000_000, UnfreezeExpireTime: 25_000},    // active -> cancel & re-freeze
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Properties.PutInt64([]byte("TOTAL_NET_WEIGHT"), 2)
	_ = st.Properties.PutInt64([]byte("TOTAL_ENERGY_WEIGHT"), 3)

	tx := cancelAllUnfreezeV2Tx(t, owner)
	gotOwner, err := TransactionOwner(tx)
	if err != nil || string(gotOwner) != string(owner) {
		t.Fatalf("TransactionOwner = %x, err=%v", gotOwner, err)
	}

	// Proposal gate off -> must reject.
	if _, err := Apply(st, tx, BlockContext{Number: 1, Timestamp: 10_000}); err == nil {
		t.Fatal("expected CancelAllUnfreezeV2 rejected when ALLOW_CANCEL_ALL_UNFREEZE_V2=0")
	}

	// Enable ALLOW_CANCEL_ALL_UNFREEZE_V2=1 -> matured withdrawn, active re-frozen & weights restored.
	_ = st.Properties.PutInt64([]byte("ALLOW_CANCEL_ALL_UNFREEZE_V2"), 1)
	res, err := Apply(st, tx, BlockContext{Number: 1, Timestamp: 10_000})
	if err != nil || res.Unhandled != 0 {
		t.Fatalf("CancelAllUnfreezeV2 apply: res=%+v err=%v", res, err)
	}
	acc, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(acc.UnfrozenV2) != 0 {
		t.Fatalf("expected UnfrozenV2 cleared, got %d", len(acc.UnfrozenV2))
	}
	if acc.Balance != 9_000_000 {
		t.Fatalf("Balance = %d, want 9000000 (5M + 4M matured)", acc.Balance)
	}
	if got := frozenV2Amount(acc, core.ResourceCode_BANDWIDTH); got != 8_000_000 {
		t.Fatalf("FrozenV2(BANDWIDTH) = %d, want 8000000", got)
	}
	if got := frozenV2Amount(acc, core.ResourceCode_ENERGY); got != 10_000_000 {
		t.Fatalf("FrozenV2(ENERGY) = %d, want 10000000", got)
	}
	if w, _ := st.Properties.TotalNetWeight(); w != 8 {
		t.Fatalf("TOTAL_NET_WEIGHT = %d, want 8", w)
	}
	if w, _ := st.Properties.TotalEnergyWeight(); w != 10 {
		t.Fatalf("TOTAL_ENERGY_WEIGHT = %d, want 10", w)
	}

	// Second call with empty UnfrozenV2 must reject.
	if _, err := Apply(st, tx, BlockContext{Number: 2, Timestamp: 13_000}); err == nil {
		t.Fatal("expected empty UnfrozenV2 CancelAllUnfreezeV2 to fail")
	}
}

func TestUnfreezeV2UpdateVotes(t *testing.T) {
	owner := addr21(0x41)
	sr1, sr2 := addr21(0x42), addr21(0x43)
	st, _ := newChainState(t, owner, 200_000_000, 1_600_000_000_000)
	enableStake2(t, st)
	if err := st.Witnesses.Put(&core.Witness{Address: sr1}); err != nil {
		t.Fatal(err)
	}
	if err := st.Witnesses.Put(&core.Witness{Address: sr2}); err != nil {
		t.Fatal(err)
	}
	// Stake 100 TRX and cast 60 votes to sr1, 20 votes to sr2 (80 total votes, 20 spare TP).
	mustApply(t, st, freezeV2Tx(t, owner, 100_000_000, core.ResourceCode_ENERGY))
	acct, err := st.Accounts.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	acct.Votes = []*core.Vote{
		{VoteAddress: sr1, VoteCount: 60},
		{VoteAddress: sr2, VoteCount: 20},
	}
	if err := st.Accounts.Put(acct); err != nil {
		t.Fatal(err)
	}

	// 1. Unfreeze 20 TRX -> remaining TP = 80 TRX == totalVote (80): votes stay untouched!
	mustApply(t, st, unfreezeV2Tx(t, owner, 20_000_000, core.ResourceCode_ENERGY))
	acct, _ = st.Accounts.Get(owner)
	if len(acct.Votes) != 2 || acct.Votes[0].VoteCount != 60 || acct.Votes[1].VoteCount != 20 {
		t.Fatalf("votes changed when TP still sufficient: %+v", acct.Votes)
	}
	if has, _ := st.Votes.Has(owner); has {
		t.Fatal("VotesStore unexpectedly populated when TP still sufficient")
	}

	// 2. Unfreeze 40 TRX -> remaining TP = 40 TRX < 80 votes: proportionally scaled by 0.5 -> (30, 10)
	//    and VotesStore records OldVotes=(60,20) NewVotes=(30,10).
	mustApply(t, st, unfreezeV2Tx(t, owner, 40_000_000, core.ResourceCode_ENERGY))
	acct, _ = st.Accounts.Get(owner)
	if len(acct.Votes) != 2 || acct.Votes[0].VoteCount != 30 || acct.Votes[1].VoteCount != 10 {
		t.Fatalf("scaled votes = %+v, want (30, 10)", acct.Votes)
	}
	vs, err := st.Votes.Get(owner)
	if err != nil {
		t.Fatalf("VotesStore missing after proportional unfreeze: %v", err)
	}
	if len(vs.OldVotes) != 2 || vs.OldVotes[0].VoteCount != 60 || vs.OldVotes[1].VoteCount != 20 {
		t.Fatalf("OldVotes = %+v, want (60, 20)", vs.OldVotes)
	}
	if len(vs.NewVotes) != 2 || vs.NewVotes[0].VoteCount != 30 || vs.NewVotes[1].VoteCount != 10 {
		t.Fatalf("NewVotes = %+v, want (30, 10)", vs.NewVotes)
	}

	// 3. Re-voting in same cycle preserves OldVotes=(60,20) so maintenance applies exact delta!
	mustApply(t, st, voteTx(t, owner, vote(sr1, 40)))
	vs, err = st.Votes.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs.OldVotes) != 2 || vs.OldVotes[0].VoteCount != 60 || vs.OldVotes[1].VoteCount != 20 {
		t.Fatalf("OldVotes overwritten on re-vote: %+v", vs.OldVotes)
	}
	if len(vs.NewVotes) != 1 || vs.NewVotes[0].VoteCount != 40 {
		t.Fatalf("NewVotes after re-vote = %+v, want (sr1:40)", vs.NewVotes)
	}
}

func TestNativeStakeAndVoteNewResourceModel(t *testing.T) {
	owner, sr := addr21(53), addr21(54)
	st := stakedVoter(t, owner, 2, sr)
	enableStake2(t, st)
	tp := core.ResourceCode_TRON_POWER
	if _, err := Apply(st, freezeV2Tx(t, owner, 1e6, tp), BlockContext{}); err == nil {
		t.Fatal("TRON_POWER enabled before proposal")
	}
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_NEW_RESOURCE_MODEL"), 1))
	mustApply(t, st, freezeV2Tx(t, owner, 1e6, tp))
	check := func(old, weight int64) {
		t.Helper()
		a, err := st.Accounts.Get(owner)
		checkVMError(t, err)
		n, _, err := st.Properties.GetInt64([]byte("TOTAL_TRON_POWER_WEIGHT"))
		if err != nil || a.OldTronPower != old || n != weight {
			t.Fatal(a, n, err)
		}
	}
	check(2e6, 1)
	mustApply(t, st, voteTx(t, owner, vote(sr, 3)))
	mustApply(t, st, unfreezeV2Tx(t, owner, 1e6, tp))
	check(-1, 0)
	if _, err := Apply(st, voteTx(t, owner, vote(sr, 1)), BlockContext{}); err == nil {
		t.Fatal("used invalidated power")
	}
	st = stakedVoter(t, owner, 2, sr)
	enableStake2(t, st)
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_NEW_RESOURCE_MODEL"), 1))
	mustApply(t, st, voteTx(t, owner, vote(sr, 2)))
	check(2e6, 0)
}
