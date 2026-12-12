package vmoracle

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

type rewardResult struct {
	Allowances   map[string]int64  `json:"allowances"`
	RewardWrites map[string]int64  `json:"rewardWrites"`
	Witnesses    map[string]string `json:"witnesses"`
	Ring         string            `json:"ring"`
	Index        int64             `json:"index"`
	Solid        int64             `json:"solid"`
}

type rewardTrace struct {
	*db.MemKV
	writes map[string]int64
}

func (s rewardTrace) Apply(writes []db.Mutation) error {
	for _, m := range writes {
		if k, ok := bytes.CutPrefix(m.Key, []byte("dg/r/")); ok {
			if len(k) != 29 || len(m.Value) != 8 || m.Delete {
				return fmt.Errorf("malformed reward mutation")
			}
			s.writes[fmt.Sprintf("%d-%x-reward", binary.BigEndian.Uint64(k[:8]), k[8:])] = int64(binary.BigEndian.Uint64(m.Value))
		}
	}
	return s.MemKV.Apply(writes)
}

func runRewardControl(t *testing.T, in RewardInput, h *core.BlockHeaderRaw) (rewardResult, *actuator.CheckpointRewards, *consensus.CheckpointStats) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	out := rewardResult{RewardWrites: map[string]int64{}, Allowances: map[string]int64{}, Witnesses: map[string]string{}}
	st := state.New(db.NewDatabase(rewardTrace{db.NewMemKV(), out.RewardWrites}))
	active, err := hex.DecodeString(in.Active)
	check(err)
	var delegated int64
	if in.Delegated {
		delegated = 1
	}
	for k, v := range map[string]int64{"CHANGE_DELEGATION": delegated, "WITNESS_PAY_PER_BLOCK": in.ProducerSun, "WITNESS_127_PAY_PER_BLOCK": in.StandbySun, "CURRENT_CYCLE_NUMBER": in.Cycle, "BLOCK_FILLED_SLOTS_INDEX": in.Index, "LATEST_SOLIDIFIED_BLOCK_NUM": in.Solid} {
		check(st.Properties.PutInt64([]byte(k), v))
	}
	check(st.DB.Put([]byte("p/BLOCK_FILLED_SLOTS"), []byte(in.Ring)))
	for _, row := range in.Rows {
		raw, err := hex.DecodeString(row.Witness)
		check(err)
		w := new(core.Witness)
		check(proto.Unmarshal(raw, w))
		check(st.Witnesses.Put(w))
		check(st.Accounts.Put(&core.Account{Address: w.Address, Allowance: row.Allowance}))
		if row.Brokerage != nil {
			check(st.Delegation.SetBrokerageAt(in.Cycle, w.Address, *row.Brokerage))
		}
		check(st.Delegation.AddReward(in.Cycle, w.Address, row.Pool))
	}
	st.DB.BuildSession()
	r, err := actuator.SettleCheckpointRewards(st, h.WitnessAddress, in.Optimized)
	check(err)
	stats, err := consensus.RecordCheckpointSlots(st, active, h, in.ParentMS, in.Optimized, false)
	check(err)
	stats.SolidHeight, err = consensus.AdvanceCheckpointSolid(st, active, h.Number)
	check(err)
	check(st.DB.CommitAllAtomic(nil))
	out.Solid, err = st.Properties.RequireInt64("LATEST_SOLIDIFIED_BLOCK_NUM")
	check(err)
	out.Index, err = st.Properties.RequireInt64("BLOCK_FILLED_SLOTS_INDEX")
	check(err)
	ring, err := st.DB.Get([]byte("p/BLOCK_FILLED_SLOTS"))
	check(err)
	out.Ring = string(ring)
	check(st.Witnesses.Each(func(w *core.Witness) error {
		a, err := st.Accounts.Get(w.Address)
		if err != nil {
			return err
		}
		wire, err := proto.Marshal(w)
		if err != nil {
			return err
		}
		id := hex.EncodeToString(w.Address)
		out.Witnesses[id] = hex.EncodeToString(wire)
		out.Allowances[id] = a.Allowance
		return nil
	}))
	return out, r, stats
}

func TestMainnetContractBlockRewardControls(t *testing.T) { checkRewardControls(t, nil) }

func checkRewardControls(t *testing.T, java *OracleClient) {
	f, err := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.SignedBlock()
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.AuditHeaderAdmission(b)
	if err != nil || a == nil || a.Rotation == nil || a.Rotation.HeldOut < 27 {
		t.Fatalf("missing linked witness rotation: %v", err)
	}
	_, p, _, err := f.AuditBandwidth(b)
	if err != nil || p.WitnessPayPerBlock != 8_000_000 || p.Witness127PayPerBlock != 128_000_000 || p.ChangeDelegation != 1 || p.ConsensusLogicOptimization != 1 || p.AllowTransactionFeePool != 0 {
		t.Fatalf("wrong proposal policy: %+v (%v)", p, err)
	}
	wire := func(m proto.Message) string {
		raw, e := proto.Marshal(m)
		if e != nil {
			t.Fatal(e)
		}
		return hex.EncodeToString(raw)
	}
	h := b.BlockHeader.RawData
	active, err := hex.DecodeString(a.Rotation.RawHex)
	if err != nil || len(active) != 27*21 {
		t.Fatal("invalid inferred rotation")
	}
	report := map[string]any{}
	for _, mode := range []string{"target-policy", "legacy-gap", "zero-votes", "direct", "tiny-budget", "split-126", "split-127"} {
		t.Run(mode, func(t *testing.T) {
			in := RewardInput{
				Block: wire(b), Active: a.Rotation.RawHex, ParentMS: f.ParentHeader.Timestamp,
				Solid: h.Number - 19, Cycle: 42, Optimized: mode != "legacy-gap", Delegated: mode != "direct",
				ProducerSun: p.WitnessPayPerBlock, StandbySun: p.Witness127PayPerBlock,
				Ring: strings.Repeat("10", 64), Index: 127,
			}
			candidates := 128
			if mode == "split-126" || mode == "split-127" {
				candidates = 127
				if mode == "split-126" {
					candidates--
				}
				in.ProducerSun = 3
				in.StandbySun = int64(candidates) * 3
			}
			if mode == "legacy-gap" {
				in.ParentMS = h.Timestamp - 134*3000
			}
			if mode == "tiny-budget" {
				in.StandbySun = 3
			}
			// The 27 parent heights follow from the last gap-free rotation.
			// Candidate votes, commission, opening stocks and the extra candidates
			// straddling 0x7f/0x80 are deliberately synthetic.
			for i := 0; i < candidates; i++ {
				addr := make([]byte, 21)
				addr[0] = 0x41
				addr[20] = byte(67 + i - 27)
				w := &core.Witness{Address: addr, VoteCount: 1, TotalMissed: int64(i), TotalProduced: 41}
				if i < 27 {
					w.Address = active[21*i : 21*(i+1)]
					w.VoteCount = int64(100 + i)
					ago := (a.Rotation.TargetIndex + 26 - i) % 27
					w.LatestBlockNum = h.Number - 1 - int64(ago)
					w.LatestSlotNum = in.ParentMS/3000 - int64(ago)
				}
				if mode == "zero-votes" {
					w.VoteCount = 0
				}
				if candidates < 128 {
					w.VoteCount = 1
				}
				row := RewardCandidate{Witness: wire(w), Allowance: int64(37 + i), Pool: int64(i + 1)}
				if candidates < 128 {
					pct := 25
					row.Brokerage = &pct
				} else if i%4 != 0 {
					pct := []int{0, 0, 17, 100}[i%4]
					row.Brokerage = &pct
				}
				in.Rows = append(in.Rows, row)
			}
			got, r, stats := runRewardControl(t, in, h)
			if len(got.Witnesses) != candidates || len(got.Allowances) != candidates || got.Solid != 86_495_190 || stats.AbsoluteSlot != 596_719_317 || r.AllowanceSun+r.VoterSun != in.ProducerSun+r.StandbyPaidSun {
				t.Fatalf("wrong settlement: %+v %+v", r, stats)
			}
			switch mode {
			case "split-126", "split-127":
				// Producer gets 3 twice: trunc(3 * .25) twice is zero, not trunc(6 * .25).
				if r.AllowanceSun != 0 || r.Standby != candidates || r.VoterSun != 3+in.StandbySun || len(got.RewardWrites) != candidates {
					t.Fatalf("merged producer and standby shares: %+v", r)
				}
			case "legacy-gap":
				if _, ok := got.RewardWrites[fmt.Sprintf("42-41%040x-reward", 128)]; ok || r.AllowanceSun != 42_445_810 || r.VoterSun != 93_554_171 {
					t.Fatal("legacy signed byte tie break or split changed")
				}
				if stats.MissedSlots != 133 || got.Index != 5 || got.Ring != strings.Repeat("0", 4)+"1"+strings.Repeat("0", 123) {
					t.Fatalf("bad gap settlement %+v", stats)
				}
			case "direct", "zero-votes":
				want := 0
				if in.Delegated {
					want = 1
				}
				if len(got.RewardWrites) != want || r.Standby != 0 || r.StandbyPaidSun != 0 {
					t.Fatalf("unexpected standby: %+v", r)
				}
			case "tiny-budget":
				if r.StandbyPaidSun != 0 || len(got.RewardWrites) != 127 {
					t.Fatalf("zero shares were not written: %+v", r)
				}
			case "target-policy":
				if r.StandbyPaidSun != 127_999_981 || r.AllowanceSun != 42_413_312 || r.VoterSun != 93_586_669 {
					t.Fatal("v37 payout or per-share rounding changed")
				}
				if r.Standby != 127 || r.Votes != 3151 || r.Candidates != 128 || len(got.RewardWrites) != 127 || got.Index != 0 || got.Ring != in.Ring[:127]+"1" || stats.MissedSlots != 0 {
					t.Fatalf("bad target settlement: %+v %+v", r, stats)
				}
				if _, ok := got.RewardWrites[fmt.Sprintf("42-41%040x-reward", 67)]; ok {
					t.Fatal("included losing tie at rank 128")
				}
			}
			if java != nil {
				var native rewardResult
				if err := java.roundTrip(Request{Method: "rewards", Rewards: &in}, &native); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(got.Allowances, native.Allowances) || !maps.Equal(got.RewardWrites, native.RewardWrites) || !maps.Equal(got.Witnesses, native.Witnesses) || got.Ring != native.Ring || got.Index != native.Index || got.Solid != native.Solid {
					t.Fatalf("native match: allowances=%t reward keys+stocks=%t witnesses=%t ring=%t index=%d/%d solid=%d/%d", maps.Equal(got.Allowances, native.Allowances), maps.Equal(got.RewardWrites, native.RewardWrites), maps.Equal(got.Witnesses, native.Witnesses), got.Ring == native.Ring, got.Index, native.Index, got.Solid, native.Solid)
				}
				in.Block = "" // identified once by canonical hash
				report[mode] = map[string]any{"control": in, "native": native, "matched": true, "goDelta": r, "statistics": stats}
			}
			t.Logf("witnesses=%d reward writes=%d standby paid=%d missed=%d solid=%d original JVM=%t", len(got.Witnesses), len(got.RewardWrites), r.StandbyPaidSun, stats.MissedSlots, stats.SolidHeight, java != nil)
		})
	}
	if path := os.Getenv("GOTRON_REWARD_REPORT"); java != nil && path != "" && !t.Failed() {
		if err = writeMeteringReport(path, map[string]any{"revision": historicalV37Revision, "blockID": f.Block.BlockID, "scope": "Signed target and inferred rotation. Controlled candidate votes, policy variants, ring, stocks and accounts. No historical state or transactions credited.", "cases": report}); err != nil {
			t.Fatal(err)
		}
	}
}
