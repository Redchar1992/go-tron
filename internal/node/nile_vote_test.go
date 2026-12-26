package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

type nileVoteCall struct {
	Height, Timestamp         int64
	Version                   int32
	Index                     int
	BlockID, TxID, RawDataHex string
	Receipt                   struct {
		Result string
		Total  int64 `json:"energy_usage_total"`
		Usage  int64 `json:"energy_usage"`
		Fee    int64 `json:"energy_fee"`
	}
}
type nileVoteFixture struct {
	Owner                        string
	FreezeEnergySUN, WithdrawSUN int64
	Votes                        []struct {
		Witness string
		Count   int64
	}
	Cases []nileVoteCall
}

func readNileVoteFixture(t *testing.T) nileVoteFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/nile-vote-73860602.json")
	if err != nil {
		t.Fatal(err)
	}
	var f nileVoteFixture
	if fmt.Sprintf("%x", sha256.Sum256(data)) != "438f62d4a3a8458855b5b5e27d309692a3c3c7c7511cfc34ae5d5703d4f9fb7d" || json.Unmarshal(data, &f) != nil || len(f.Cases) != 2 || len(f.Votes) != 4 {
		t.Fatal("invalid Nile vote fixture")
	}
	return f
}

// TestNileVoteReplay needs only the first 420 blocks after the cold
// import, up to the first withdrawal. The original payer had no indexed
// movement in this prefix. Use the same fail-fast ledger checks as the
// full stall replay without requiring the later 25,427 blocks.
func TestNileVoteReplay(t *testing.T) {
	f := readNileVoteFixture(t)
	trace := readNilePayer(t)
	end := f.Cases[1]
	if end.Height != 73860613 || trace.Transactions[0].Height <= end.Height {
		t.Fatal("unexpected vote replay interval")
	}
	trace.End = nileBalancePoint{Height: end.Height, BlockID: end.BlockID, BalanceSUN: trace.Start.BalanceSUN}
	trace.LastBlock = ""
	trace.Transactions = nil
	replayNileAccount(t, trace)
}

// Check actual execution sinks during opt-in historical replay. Never
// inject a reference charge, withdrawal amount, vote or execution result.
func (f nileVoteFixture) checkHistoricalCall(t *testing.T, b *core.Block, calls []*actuator.Receipt) {
	t.Helper()
	for _, tc := range f.Cases {
		if block.Number(b) != tc.Height {
			continue
		}
		if hex.EncodeToString(localBlockID(t, b)) != tc.BlockID || len(b.Transactions) <= tc.Index || hex.EncodeToString(actuator.TxID(b.Transactions[tc.Index])) != tc.TxID {
			t.Fatalf("wrong Nile vote anchor #%d", tc.Height)
		}
		count := 0
		for _, call := range calls {
			if hex.EncodeToString(call.TxID) != tc.TxID {
				continue
			}
			count++
			e := call.Energy
			if call.Reverted || call.Result != tc.Receipt.Result || e.EnergyUsageTotal != tc.Receipt.Total || e.EnergyUsage != tc.Receipt.Usage || e.EnergyFee != tc.Receipt.Fee || e.OriginEnergyUsage != 0 || e.EnergyPenaltyTotal != 0 {
				t.Fatalf("#%d tx %d: %s %+v, reference %+v", tc.Height, tc.Index, call.Result, e, tc.Receipt)
			}
		}
		if count != 1 {
			t.Fatalf("#%d tx %d: got %d vote receipts", tc.Height, tc.Index, count)
		}
	}
}

// The two transaction bodies and internal action parameters are from Nile.
// Compact bytecode and initial stake/Vi below are controlled inputs. Only
// the historical replay above compares full transaction energy.
func TestNileVoteAndWithdrawFrames(t *testing.T) {
	f := readNileVoteFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := db.NewDatabase(db.NewMemKV())
	m := NewManager(d, 0)
	if m.nileWarnVMMismatch {
		t.Fatal("expected strict execution")
	}
	st := m.State()
	owner, err := hex.DecodeString(f.Owner)
	must(err)
	logic := bytes.Repeat([]byte{0x23}, 21)
	logic[0] = 0x41
	var srs [][]byte
	for _, v := range f.Votes {
		addr, err := address.FromBase58(v.Witness)
		must(err)
		srs = append(srs, addr.Bytes())
		must(st.Witnesses.Put(&core.Witness{Address: addr.Bytes()}))
	}
	// Only this transaction's new energy stake makes the requested
	// 19,749,833 votes affordable. Three old votes earn 1,146,003 SUN each.
	must(st.Accounts.Put(&core.Account{Address: owner, Type: core.AccountType_Contract, Balance: 4_000_000,
		FrozenV2: []*core.Account_FreezeV2{{Type: core.ResourceCode_ENERGY, Amount: 19_749_830_000_000}},
		Votes:    []*core.Vote{{VoteAddress: srs[0], VoteCount: 3}}}))
	must(st.Accounts.Put(&core.Account{Address: logic, Type: core.AccountType_Contract}))
	for k, v := range map[string]int64{"ALLOW_TVM_VOTE": 1, "ALLOW_ENERGY_ADJUSTMENT": 1, "UNFREEZE_DELAY_DAYS": 14, "ALLOW_NEW_RESOURCE_MODEL": 0, "CURRENT_CYCLE_NUMBER": 2, "TOTAL_ENERGY_WEIGHT": 19_749_830} {
		must(st.Properties.PutInt64([]byte(k), v))
	}
	must(st.Delegation.SetBeginCycle(owner, 1))
	must(st.Delegation.SetWitnessVi(1, srs[0], new(big.Int).Mul(big.NewInt(1_146_003), state.DecimalOfViReward)))
	// A CALL enters the staking proxy. DELEGATECALL must change its
	// account, never the code owner or the initiating external account.
	forward := func(to []byte, op byte) []byte {
		code := []byte{0x60, 32, 0x60, 0, 0x60, 0, 0x60, 0}
		if op == 0xf1 {
			code = append(code, 0x60, 0)
		}
		code = append(code, 0x73)
		code = append(code, to[1:]...)
		return append(code, 0x62, 0x07, 0xa1, 0x20, op, 0x50, 0x60, 32, 0x60, 0, 0xf3)
	}
	must(st.Contracts.PutCode(owner, forward(logic, 0xf4)))
	ret := []byte{0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
	for i, tc := range f.Cases {
		buf, err := hex.DecodeString(tc.RawDataHex)
		must(err)
		raw := new(core.TransactionRaw)
		must(proto.Unmarshal(buf, raw))
		tx := &core.Transaction{RawData: raw, Ret: []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS}}}
		if hex.EncodeToString(actuator.TxID(tx)) != tc.TxID || len(raw.Contract) != 1 || tc.Receipt.Result != "SUCCESS" {
			t.Fatal("wrong tx identity")
		}
		var trigger core.TriggerSmartContract
		must(raw.Contract[0].Parameter.UnmarshalTo(&trigger))
		var code []byte
		want := int64(1)
		if i == 0 {
			must(st.Accounts.Put(&core.Account{Address: trigger.OwnerAddress, Balance: 10_000_000_000}))
			must(st.Accounts.Put(&core.Account{Address: trigger.ContractAddress, Type: core.AccountType_Contract}))
			must(st.Contracts.PutCode(trigger.ContractAddress, forward(owner, 0xf1)))
			a := f.FreezeEnergySUN
			code = []byte{0x62, byte(a >> 16), byte(a >> 8), byte(a), 0x60, 1, 0xda, 0x50}
			// [length,witnesses...] at 0 and [length,amounts...] at 160.
			put := func(offset int, word []byte) {
				code = append(code, byte(0x5f+len(word)))
				code = append(code, word...)
				code = append(code, 0x61, byte(offset>>8), byte(offset), 0x52)
			}
			put(0, []byte{4})
			put(160, []byte{4})
			for j, v := range f.Votes {
				put(32*(j+1), srs[j][1:])
				put(160+32*(j+1), binary.BigEndian.AppendUint64(nil, uint64(v.Count)))
			}
			code = append(code, 0x60, 0, 0x60, 4, 0x60, 160, 0x60, 4, 0xd8)
		} else {
			if !bytes.Equal(trigger.ContractAddress, owner) {
				t.Fatal("unexpected reward recipient")
			}
			code = []byte{0xd9}
			want = f.WithdrawSUN
		}
		must(st.Contracts.PutCode(logic, append(code, ret...)))
		d.BuildSession()
		result, err := m.applyWithVMContext(tx, actuator.BlockContext{Number: tc.Height, Timestamp: tc.Timestamp, Version: tc.Version})
		must(err)
		must(checkNileVMResult(tx, result.Receipts))
		out := result.Receipts[0].Return
		if len(out) != 32 || int64(binary.BigEndian.Uint64(out[24:])) != want {
			t.Fatalf("#%d returned %x, want %d", tc.Height, out, want)
		}
		_, err = d.Commit()
		must(err)
		acct, err := st.Accounts.Get(owner)
		must(err)
		unchanged, err := st.Accounts.Get(logic)
		must(err)
		if len(unchanged.Votes) != 0 || unchanged.Balance != 0 || unchanged.Allowance != 0 {
			t.Fatal("charged the code owner")
		}
		pending, err := st.Votes.Get(owner)
		must(err)
		if len(pending.OldVotes) != 1 || pending.OldVotes[0].VoteCount != 3 || len(pending.NewVotes) != 4 || len(acct.Votes) != 4 {
			t.Fatal("wrong maintenance votes")
		}
		// ByteString buckets in input order are 10, 12, 4, 2.
		for k, j := range []int{3, 2, 0, 1} {
			if !bytes.Equal(acct.Votes[k].VoteAddress, srs[j]) || acct.Votes[k].VoteCount != f.Votes[j].Count || !proto.Equal(acct.Votes[k], pending.NewVotes[k]) {
				t.Fatalf("wrong vote at %d", k)
			}
		}
		balance := int64(4_000_000) - f.FreezeEnergySUN
		if i == 0 {
			if acct.Balance != balance || acct.Allowance != f.WithdrawSUN || acct.GetFrozenV2()[0].Amount != 19_749_830_000_000+f.FreezeEnergySUN {
				t.Fatal("stake or reward mismatch")
			}
		} else if acct.Balance != balance+want || acct.Allowance != 0 || acct.LatestWithdrawTime != tc.Timestamp {
			t.Fatal("withdrawal mismatch")
		}
	}
}

func TestVMGenesisWitnessBinding(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	f := readNileVoteFixture(t)
	cfg := &genesis.Config{Witnesses: []genesis.Witness{{Address: f.Votes[0].Witness}}}
	addr, err := address.FromBase58(f.Votes[0].Witness)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.bindGenesisWitnesses(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Witnesses[0].Address = ""
	if !m.isGenesisWitness(addr.Bytes()) || m.isGenesisWitness(make([]byte, 21)) {
		t.Fatal("wrong genesis exclusions")
	}
	if err := m.bindGenesisWitnesses(cfg); err == nil {
		t.Fatal("accepted invalid guard address")
	}
}
