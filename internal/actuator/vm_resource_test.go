package actuator

import (
	"encoding/binary"
	"errors"
	"math/big"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// Copy calldata into memory, STATICCALL the resource address and return
// exactly RETURNDATASIZE bytes. A disabled query must not return a zero word.
func resourceQueryProgram(selector byte) []byte {
	return []byte{0x36, 0x60, 0, 0x60, 0, 0x37, 0x60, 32, 0x60, 64, 0x36, 0x60, 0, 0x63, 1, 0, 0, selector, 0x61, 0xff, 0xff, 0xfa, 0x50, 0x3d, 0x60, 64, 0xf3}
}
func TestVMResourcePrecompiles(t *testing.T) {
	payer, contract, sr := addr21(1), addr21(2), addr21(3)
	st, d := newState(t, payer, 1_000_000_000)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	account := &core.Account{
		Address: contract, Type: core.AccountType_Contract, Balance: 10_000_000,
		Allowance: 7, Votes: []*core.Vote{{VoteAddress: sr, VoteCount: 2}},
		FrozenV2:                           []*core.Account_FreezeV2{{Amount: 1_000_000}, {Type: core.ResourceCode_ENERGY, Amount: 2_000_000}, {Type: core.ResourceCode_TRON_POWER, Amount: 9}},
		DelegatedFrozenBalanceForBandwidth: 11, DelegatedFrozenV2BalanceForBandwidth: 13, AcquiredDelegatedFrozenBalanceForBandwidth: 17, AcquiredDelegatedFrozenV2BalanceForBandwidth: 19,
		AccountResource: &core.Account_AccountResource{DelegatedFrozenBalanceForEnergy: 23, DelegatedFrozenV2BalanceForEnergy: 29, AcquiredDelegatedFrozenBalanceForEnergy: 31, AcquiredDelegatedFrozenV2BalanceForEnergy: 37},
	}
	must(st.Accounts.Put(account))
	must(st.Properties.SaveCurrentCycleNumber(4))
	must(st.Delegation.SetBeginCycle(contract, 2))
	must(st.Delegation.SetWitnessVi(1, sr, state.DecimalOfViReward))
	must(st.Delegation.SetWitnessVi(3, sr, new(big.Int).Mul(big.NewInt(6), state.DecimalOfViReward)))
	in := make([]byte, 64)
	copy(in[12:32], contract[1:])
	query := func(code byte, data []byte, want int64) *Receipt {
		t.Helper()
		must(st.Contracts.PutCode(contract, resourceQueryProgram(code)))
		r := applyInSession(t, st, d, triggerTx(t, payer, contract, data), 80).Receipts[0]
		if r.Reverted || want < 0 && len(r.Return) != 0 || want >= 0 && (len(r.Return) != 32 || int64(binary.BigEndian.Uint64(r.Return[24:])) != want) {
			t.Fatalf("query %x returned %x (%s), want %d", code, r.Return, r.Result, want)
		}
		return r
	}
	off := query(0x14, in, -1)
	query(5, nil, -1)
	query(6, in[:32], -1)
	unavailable := query(7, in, -1)
	must(st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 14))
	must(st.Properties.PutInt64([]byte("ALLOW_TVM_VOTE"), 1))
	on := query(0x14, in, 24)
	if on.Energy.EnergyUsageTotal-off.Energy.EnergyUsageTotal != 50 {
		t.Fatal("wrong precompile cost")
	}
	query(0x15, in, 36)
	query(0x13, in, 1_000_036)
	in[63] = 1
	query(0x0d, in, 2_000_000)
	query(0x14, in, 52)
	query(0x15, in, 68)
	query(0x13, in, 2_000_068)
	in[63] = 2
	query(0x0d, in, 9)
	query(0x14, in, 0)
	query(0x14, in[:63], 0)
	query(0x13, make([]byte, 64), 0)
	must(st.Witnesses.Put(&core.Witness{Address: sr, VoteCount: 123}))
	copy(in[44:], sr[1:])
	query(6, in[:32], 0)
	query(6, in[32:], 1)
	if q := query(7, in, 2); q.Energy.EnergyUsageTotal-unavailable.Energy.EnergyUsageTotal != 500 {
		t.Fatal("voteCount cost")
	}
	query(7, in[:63], 0)
	query(8, in[:32], 2)
	query(9, in[:32], 0)
	query(9, in[32:], 123)
	query(0x0a, in[:32], 3)
	query(5, nil, 17) // 7 allowance + 2 votes x (6 - 1)
	query(5, in, 17)
	got, err := st.Accounts.Get(contract)
	if err != nil || got.GetAllowance() != 7 {
		t.Fatal("reward query changed allowance")
	}
}

func TestVMFreezeV2Session(t *testing.T) {
	for _, test := range []struct {
		name            string
		days            int64
		kind            byte
		amount          int64
		revert, success bool
	}{
		{"disabled", 0, 1, 1_500_000, false, false},
		{"energy", 14, 1, 1_500_000, false, true},
		{"bandwidth", 14, 0, 1_500_000, false, true},
		{"small", 14, 0, 999_999, false, false},
		{"insufficient", 14, 1, 4_000_000, false, false},
		{"unsupported resource", 14, 2, 1_500_000, false, false},
		{"reverted", 14, 1, 1_500_000, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			payer, contract := addr21(4), addr21(5)
			st, d := newState(t, payer, 2_000_000_000)
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			must(st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), test.days))
			must(st.Accounts.Put(&core.Account{Address: contract, Type: core.AccountType_Contract, Balance: 3_000_000, AccountResource: &core.Account_AccountResource{DelegatedFrozenV2BalanceForEnergy: 600_000}}))
			end := byte(0xf3)
			if test.revert {
				end = 0xfd
			}
			code := []byte{0x62, byte(test.amount >> 16), byte(test.amount >> 8), byte(test.amount), 0x60, test.kind, 0xda, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, end}
			must(st.Contracts.PutCode(contract, code))
			r := applyInSession(t, st, d, triggerTx(t, payer, contract, nil), 100).Receipts[0]
			if r.Reverted != (test.days == 0 || test.revert) {
				t.Fatalf("unexpected result %s", r.Result)
			}
			if !r.Reverted && (len(r.Return) != 32 || (r.Return[31] == 1) != test.success) {
				t.Fatal("unexpected success bit")
			}
			a, err := st.Accounts.Get(contract)
			must(err)
			en, err := st.Properties.TotalEnergyWeight()
			must(err)
			bw, err := st.Properties.TotalNetWeight()
			must(err)
			var debit, weight int64
			if test.success {
				debit = test.amount
				weight = 1 + int64(test.kind)
			}
			if a.Balance != 3_000_000-debit || frozenV2Amount(a, core.ResourceCode(test.kind)) != debit || en+bw != weight || en != int64(test.kind)*weight {
				t.Fatalf("balance %d energy/net weight %d/%d", a.Balance, en, bw)
			}
		})
	}
}

// The parent ignores CALL's success bit. A chain-disabled operation is
// catchable, but missing support on an active chain must abort the block.
func TestVMDeferredStakeInChildCall(t *testing.T) {
	for _, tc := range []struct {
		name, flag string
		op         tvm.OpCode
	}{
		{"freeze", "ALLOW_TVM_FREEZE", tvm.FREEZE},
		{"unfreezeV2", "UNFREEZE_DELAY_DAYS", tvm.UNFREEZEBALANCEV2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payer, parent, child := addr21(7), addr21(8), addr21(9)
			st, d := newState(t, payer, 2_000_000_000)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, addr := range [][]byte{parent, child} {
				must(st.Accounts.Put(&core.Account{Address: addr, Type: core.AccountType_Contract}))
			}
			code := append([]byte{0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0, 0x73}, child[1:]...)
			must(st.Contracts.PutCode(parent, append(code, 0x62, 3, 0xff, 0xff, 0xf1, 0x50, 0)))
			must(st.Contracts.PutCode(child, []byte{0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0, byte(tc.op), 0}))
			must(st.Properties.PutInt64([]byte(tc.flag), 0))
			r := applyInSession(t, st, d, triggerTx(t, payer, parent, nil), 100).Receipts[0]
			if r.Reverted {
				t.Fatal("parent did not catch disabled opcode")
			}
			must(st.Properties.PutInt64([]byte(tc.flag), 1))
			before, err := st.Accounts.Get(payer)
			must(err)
			d.BuildSession()
			_, err = Apply(st, triggerTx(t, payer, parent, nil), BlockContext{Number: 101, Timestamp: 303000, Version: 35})
			after, readErr := st.Accounts.Get(payer)
			d.Revoke()
			must(readErr)
			if !errors.Is(err, tvm.ErrStakingOpDeferred) || after.Balance != before.Balance {
				t.Fatalf("active unimplemented opcode billed or swallowed: err=%v delta=%d", err, after.Balance-before.Balance)
			}
		})
	}
}
