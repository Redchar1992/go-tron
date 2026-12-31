package actuator

import (
	"errors"
	"math/big"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func checkVMError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func tip944World(t *testing.T, a *core.Account, tip, model, days int64) *vmExecutionState {
	t.Helper()
	st, _ := newState(t, a.Address, a.Balance)
	a.Type = core.AccountType_Contract
	checkVMError(t, st.Accounts.Put(a))
	for k, v := range map[string]int64{"ALLOW_TVM_VOTE_POWER_OPTIMIZATION": tip, "ALLOW_NEW_RESOURCE_MODEL": model, "UNFREEZE_DELAY_DAYS": days, "ALLOW_TVM_FREEZE": 1, "ALLOW_TVM_VOTE": 1, "ALLOW_TVM_SELFDESTRUCT_RESTRICTION": 1, "LATEST_BLOCK_HEADER_TIMESTAMP": 3000} {
		checkVMError(t, st.Properties.PutInt64([]byte(k), v))
	}
	w := voteWorld(st)
	w.ctx.Block.Timestamp = 6789
	return w
}

func TestTIP944FreezeAndVote(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		tip, model, initial, old, want int64
	}{
		{"disabled", 0, 1, 2e6, 0, 0}, {"old model", 1, 0, 2e6, 0, 0}, {"both off", 0, 0, 2e6, 0, 0},
		{"snapshot", 1, 1, 2e6, 0, 2e6}, {"zero becomes invalid", 1, 1, 0, 0, -1},
		{"preserve", 1, 1, 2e6, 4e6, 4e6}, {"already invalid", 1, 1, 2e6, -1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, sr := addr21(41), addr21(42)
			for _, action := range []string{"vote", "freeze", "delegate"} {
				t.Run(action, func(t *testing.T) {
					a := &core.Account{Address: owner, Balance: 3e6, OldTronPower: tc.old, FrozenV2: []*core.Account_FreezeV2{{Amount: tc.initial}}}
					w := tip944World(t, a, tc.tip, tc.model, 0)
					checkVMError(t, w.st.Witnesses.Put(&core.Witness{Address: sr}))
					run := func() {
						var ok bool
						var err error
						switch action {
						case "vote":
							ok, err = w.TVMVoteWitness(owner, []tvm.WitnessVote{{Address: sr, Count: tc.initial / trxPrecision}})
						case "freeze":
							ok, err = w.TVMFreezeBalance(owner, owner, 1e6, 0)
						case "delegate":
							ok, err = w.TVMFreezeBalance(owner, sr, 1e6, 1)
						}
						if err != nil || !ok {
							t.Fatalf("ok=%v err=%v", ok, err)
						}
					}
					snap := w.Snapshot()
					run()
					w.RevertToSnapshot(snap)
					if got, err := w.voteAccount(owner); err != nil || got.OldTronPower != tc.old || tronPower(got) != tc.initial || len(got.Votes) > 0 {
						t.Fatalf("revert leaked %v %v", got, err)
					}
					run()
					checkVMError(t, w.Flush())
					got, err := w.st.Accounts.Get(owner)
					checkVMError(t, err)
					if got.OldTronPower != tc.want {
						t.Fatalf("old power %d want %d", got.OldTronPower, tc.want)
					}
					if action != "vote" && (got.Balance != 2e6 || tronPower(got) != tc.initial+1e6) {
						t.Fatal(got)
					}
					if action == "delegate" {
						checkVMError(t, w.st.Properties.SaveLatestBlockHeaderTimestamp(3000+3*frozenPeriodMs))
						next := voteWorld(w.st)
						if ok, err := next.TVMUnfreezeBalance(owner, sr, 1); !ok || err != nil {
							t.Fatalf("delegated unfreeze %v %v", ok, err)
						}
						checkVMError(t, next.Flush())
						b, err := w.st.Accounts.Get(sr)
						checkVMError(t, err)
						if acquiredDelegatedEnergy(b) != 0 {
							t.Fatal("delegated energy not released")
						}
					}
				})
			}
		})
	}
}

func TestTIP944UnfreezeRewardAndCleanup(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		tip, model, days, old, remaining, wantOld int64
		clear, settled                            bool
	}{
		{"off", 0, 1, 14, 0, 3e6, 0, false, false},
		{"old model", 1, 0, 14, 0, 3e6, 0, false, false},
		{"legacy insufficient", 0, 1, 14, 4e6, 0, 4e6, true, true},
		{"V1 retains valid votes", 1, 1, 0, 0, 3e6, -1, false, true},
		{"V1 clears insufficient", 1, 1, 0, 0, 0, -1, true, true},
		{"V2 clears even valid", 1, 1, 14, 0, 3e6, -1, true, true},
		{"V2 already invalid", 1, 1, 14, -1, 0, -1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, sr := addr21(1), addr21(2)
			a := &core.Account{Address: owner, OldTronPower: tc.old, Frozen: []*core.Account_Frozen{{FrozenBalance: 2e6}}, FrozenV2: []*core.Account_FreezeV2{{Amount: tc.remaining}}, Votes: []*core.Vote{{VoteAddress: sr, VoteCount: 2}}, Allowance: 7}
			w := tip944World(t, a, tc.tip, tc.model, tc.days)
			st := w.st
			checkVMError(t, st.Properties.SaveCurrentCycleNumber(4))
			checkVMError(t, st.Delegation.SetBeginCycle(owner, 2))
			checkVMError(t, st.Delegation.SetWitnessVi(1, sr, state.DecimalOfViReward))
			checkVMError(t, st.Delegation.SetWitnessVi(3, sr, new(big.Int).Mul(big.NewInt(6), state.DecimalOfViReward)))
			checkVMError(t, st.Votes.Put(&core.Votes{Address: owner, OldVotes: []*core.Vote{{VoteAddress: sr, VoteCount: 8}}, NewVotes: a.Votes}))
			if ok, err := w.TVMUnfreezeBalance(owner, owner, 0); err != nil || !ok {
				t.Fatalf("unfreeze %v %v", ok, err)
			}
			checkVMError(t, w.Flush())
			got, err := st.Accounts.Get(owner)
			checkVMError(t, err)
			want := int64(7)
			if tc.settled {
				want = 17
			}
			if got.Allowance != want || got.Balance != 2e6 || got.OldTronPower != tc.wantOld || (len(got.Votes) == 0) != tc.clear {
				t.Fatalf("unexpected owner %v", got)
			}
			history, err := st.Votes.Get(owner)
			checkVMError(t, err)
			if history.OldVotes[0].VoteCount != 8 || (len(history.NewVotes) == 0) != tc.clear {
				t.Fatal(history)
			}
			snap, err := st.Delegation.GetAccountVote(4, owner)
			checkVMError(t, err)
			if (snap != nil) != tc.settled || snap != nil && snap.Counts[0] != 2 {
				t.Fatalf("wrong opening vote snapshot %v", snap)
			}
		})
	}
}

func TestTIP944SelfDestruct(t *testing.T) {
	for _, tc := range []struct {
		name                                        string
		tip, model, net, v2, wantOld, wantRecipient int64
	}{
		{"legacy cancel", 0, 1, 0, 0, 0, 0}, {"old model", 1, 0, 0, 0, 0, 0},
		{"preserve on cancel", 1, 1, 0, 0, 7e6, 0}, {"V1 release", 1, 1, 2e6, 0, -1, 0},
		{"inherit V2", 1, 1, 0, 3e6, -1, 4e6}, {"legacy inherit", 0, 1, 0, 3e6, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, to := addr21(1), addr21(2)
			a := &core.Account{Address: owner, Balance: 30, Allowance: 12, OldTronPower: 7e6, Votes: []*core.Vote{{VoteAddress: to, VoteCount: 1}}, Frozen: []*core.Account_Frozen{{FrozenBalance: tc.net}}, FrozenV2: []*core.Account_FreezeV2{{Amount: tc.v2}}}
			w := tip944World(t, a, tc.tip, tc.model, 14)
			checkVMError(t, w.st.Accounts.Put(&core.Account{Address: to, Frozen: []*core.Account_Frozen{{FrozenBalance: 4e6}}}))
			if _, err := w.TVMSelfDestruct(owner, to); err != nil {
				t.Fatal(err)
			}
			checkVMError(t, w.Flush())
			got, err := w.st.Accounts.Get(owner)
			checkVMError(t, err)
			b, err := w.st.Accounts.Get(to)
			checkVMError(t, err)
			if got.OldTronPower != tc.wantOld || got.Allowance != 0 || got.LatestWithdrawTime != 6000 || len(got.Votes) != 0 || got.Balance != 0 || tronPower(got) != 0 {
				t.Fatal(got)
			}
			if b.OldTronPower != tc.wantRecipient || b.Balance != 42+tc.net || frozenV2Amount(b, 0) != tc.v2 {
				t.Fatal(b)
			}
			h, err := w.st.Votes.Get(owner)
			checkVMError(t, err)
			if len(h.NewVotes) > 0 || len(h.OldVotes) != 1 {
				t.Fatal(h)
			}
		})
	}
}

func TestTIP944Stake2Ordering(t *testing.T) {
	owner, sr := addr21(1), addr21(2)
	for _, tip := range []int64{0, 1} {
		w := tip944World(t, &core.Account{Address: owner, Balance: 6e6, Frozen: []*core.Account_Frozen{{FrozenBalance: 2e6}}}, tip, 1, 14)
		checkVMError(t, w.st.Witnesses.Put(&core.Witness{Address: sr}))
		for _, kind := range []byte{0, 2} {
			if ok, err := w.TVMFreezeBalanceV2(owner, 2e6, kind); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
		if power, err := w.TVMTotalVotes(owner); err != nil || power != 4 {
			t.Fatal(power, err)
		}
		if ok, err := w.TVMVoteWitness(owner, []tvm.WitnessVote{{Address: sr, Count: 4}}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if ok, _, err := w.TVMUnfreezeBalanceV2(owner, 1e6, 0); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if power, err := w.TVMTotalVotes(owner); err != nil || power != 2 {
			t.Fatal(power, err)
		}
		if n, err := w.TVMVotes(owner, nil); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		if _, err := w.TVMSelfDestruct(owner, sr); !errors.Is(err, tvm.ErrSelfDestructLocked) {
			t.Fatal(err)
		}
		checkVMError(t, w.Flush())
		got, err := w.st.Accounts.Get(owner)
		checkVMError(t, err)
		if got.OldTronPower != -1 || len(got.Votes) > 0 || got.Balance != 2e6 || len(got.UnfrozenV2) != 1 {
			t.Fatal(got)
		}
		if _, err := w.st.Accounts.Get(sr); !errors.Is(err, db.ErrNotFound) {
			t.Fatal(err)
		}
	}
}

func TestTIP944SnapshotCleanup(t *testing.T) {
	for _, storedDelay := range []int64{0, 14} {
		for _, freezeV2 := range []bool{true, false} {
			owner, sr := addr21(3), addr21(4)
			a := &core.Account{Address: owner, Frozen: []*core.Account_Frozen{{FrozenBalance: 5e6}}, AccountResource: &core.Account_AccountResource{FrozenBalanceForEnergy: &core.Account_Frozen{FrozenBalance: 2e6}}, Votes: []*core.Vote{{VoteAddress: sr, VoteCount: 1}}, OldTronPower: 7e6}
			w := tip944World(t, a, 1, 1, storedDelay)
			w.config = &tvm.VMConfig{AllowTvmVotePowerOptimization: true, AllowTvmFreezeV2: freezeV2, AllowTvmVote: true}
			if ok, err := w.TVMUnfreezeBalance(owner, owner, 0); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if n, err := w.TVMVotes(owner, nil); err != nil || (n == 0) != freezeV2 {
				t.Fatalf("snapshot %v, delay %d, votes %d err %v", freezeV2, storedDelay, n, err)
			}
			// The total power query still follows the stored delay.
			if n, err := w.TVMTotalVotes(owner); err != nil || (n == 0) != (storedDelay > 0) {
				t.Fatalf("snapshot %v, delay %d, power %d err %v", freezeV2, storedDelay, n, err)
			}
		}
	}
}

func TestTIP944PendingDeletionAndRevert(t *testing.T) {
	owner, sr, hole := addr21(1), addr21(2), addr21(3)
	a := &core.Account{Address: owner, OldTronPower: 3e6, Votes: []*core.Vote{{VoteAddress: sr, VoteCount: 2}}, FrozenV2: []*core.Account_FreezeV2{{Amount: 2e6}}}
	w := tip944World(t, a, 1, 1, 14)
	w.ctx.Block.BlackHoleAddress = hole
	checkVMError(t, w.st.Witnesses.Put(&core.Witness{Address: sr}))
	checkVMError(t, w.st.Accounts.Put(&core.Account{Address: hole, Balance: -100}))
	// Restricted self-beneficiary does nothing.
	if _, err := w.TVMSelfDestruct(owner, owner); err != nil {
		t.Fatal(err)
	}
	if len(w.stakeOps) != 0 || w.load(owner).voting != nil {
		t.Fatal("self-beneficiary modified votes or stake")
	}
	checkVMError(t, w.st.Properties.PutInt64([]byte("ALLOW_TVM_SELFDESTRUCT_RESTRICTION"), 0))
	snap := w.Snapshot()
	if _, err := w.TVMSelfDestruct(owner, owner); err != nil {
		t.Fatal(err)
	}
	if n, err := w.TVMTotalVotes(owner); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if ok, err := w.TVMVoteWitness(owner, []tvm.WitnessVote{{Address: sr, Count: 1}}); err != nil || ok {
		t.Fatal("scheduled source reused legacy power", err)
	}
	w.RevertToSnapshot(snap)
	if n, err := w.TVMTotalVotes(owner); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if n, err := w.TVMVotes(owner, nil); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, err := w.TVMSelfDestruct(owner, owner); err != nil {
		t.Fatal(err)
	}
	checkVMError(t, w.Flush())
	if _, err := w.st.Accounts.Get(owner); !errors.Is(err, db.ErrNotFound) {
		t.Fatal(err)
	}
	b, err := w.st.Accounts.Get(hole)
	checkVMError(t, err)
	if b.OldTronPower != -1 || frozenV2Amount(b, 0) != 2e6 || b.Balance != -100 {
		t.Fatal(b)
	}
	history, err := w.st.Votes.Get(owner)
	checkVMError(t, err)
	if len(history.OldVotes) != 1 || len(history.NewVotes) != 0 {
		t.Fatal(history)
	}
}

func TestTIP944StakeOneBytecode(t *testing.T) {
	payer, owner := addr21(20), addr21(21)
	st, d := newState(t, payer, 2_000_000_000)
	checkVMError(t, st.Accounts.Put(&core.Account{Address: owner, Balance: 5e6, Type: core.AccountType_Contract}))
	for _, prop := range []string{"ALLOW_TVM_FREEZE", "ALLOW_TVM_VOTE_POWER_OPTIMIZATION", "ALLOW_NEW_RESOURCE_MODEL", "ALLOW_TVM_VOTE"} {
		checkVMError(t, st.Properties.PutInt64([]byte(prop), 1))
	}
	checkVMError(t, st.Properties.SaveLatestBlockHeaderTimestamp(3000))
	run := func(op tvm.OpCode, halt byte, want int64) {
		t.Helper()
		code := []byte{byte(tvm.ADDRESS)}
		if op == tvm.FREEZE {
			code = append(code, 0x62, 0x4c, 0x4b, 0x40)
		}
		code = append(code, 0x60, 0, byte(op), 0x60, 0, 0x52, 0x60, 32, 0x60, 0, halt)
		checkVMError(t, st.Contracts.PutCode(owner, code))
		r := applyInSession(t, st, d, triggerTx(t, payer, owner, nil), 100).Receipts[0]
		if r.Reverted != (halt == 0xfd) || len(r.Return) != 32 || new(big.Int).SetBytes(r.Return).Int64() != want {
			t.Fatalf("%x %s %x want %d", op, r.Result, r.Return, want)
		}
	}
	run(tvm.FREEZE, 0xfd, 1)
	checkVMError(t, st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 14))
	run(tvm.FREEZE, 0xf3, 0)
	a, err := st.Accounts.Get(owner)
	checkVMError(t, err)
	if a.Balance != 5e6 || a.OldTronPower != 0 || len(a.Frozen) != 0 {
		t.Fatal(a)
	}
	checkVMError(t, st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 0))
	run(tvm.FREEZE, 0xf3, 1)
	run(tvm.FREEZEEXPIRETIME, 0xf3, 3+3*86400)
	run(tvm.UNFREEZE, 0xf3, 0)
	checkVMError(t, st.Properties.SaveLatestBlockHeaderTimestamp(3000+3*frozenPeriodMs))
	run(tvm.UNFREEZE, 0xfd, 1)
	run(tvm.UNFREEZE, 0xf3, 1)
	a, err = st.Accounts.Get(owner)
	checkVMError(t, err)
	if a.Balance != 5e6 || a.OldTronPower != -1 || len(a.Frozen) != 0 {
		t.Fatal(a)
	}
}

func TestTIP944FailedVoteDoesNotSettle(t *testing.T) {
	owner, sr := addr21(4), addr21(5)
	w := tip944World(t, &core.Account{Address: owner, Frozen: []*core.Account_Frozen{{FrozenBalance: 1e6}}, Votes: []*core.Vote{{VoteAddress: sr, VoteCount: 1}}}, 1, 1, 14)
	checkVMError(t, w.st.Witnesses.Put(&core.Witness{Address: sr}))
	checkVMError(t, w.st.Properties.SaveCurrentCycleNumber(2))
	if ok, err := w.TVMVoteWitness(owner, []tvm.WitnessVote{{Address: sr, Count: 2}}); err != nil || ok {
		t.Fatal(ok, err)
	}
	checkVMError(t, w.Flush())
	a, err := w.st.Accounts.Get(owner)
	checkVMError(t, err)
	if a.OldTronPower != 0 || len(a.Votes) != 1 || a.Votes[0].VoteCount != 1 {
		t.Fatal(a)
	}
	if v, err := w.st.Delegation.GetAccountVote(2, owner); err != nil || v != nil {
		t.Fatal(v, err)
	}
	if v, err := w.st.Votes.Get(owner); !errors.Is(err, db.ErrNotFound) {
		t.Fatal(v, err)
	}
}
