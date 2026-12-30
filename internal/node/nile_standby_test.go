package node

import (
	"bytes"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Keep the imported parent and its 27-slot schedule, but authorize a test
// signer for synthetic children, including two competing branches.
func nileChildManager(t *testing.T) *Manager {
	t.Helper()
	return nileChildManagerWithStore(t, db.NewMemKV())
}

func nileChildManagerWithStore(t *testing.T, store db.KV) *Manager {
	t.Helper()
	cfg := nileLedgerFixture(t, store, signedNileBlocks(t))
	m := openNileLedger(t, cfg, store).manager
	putMemoTestProperty(t, m.state.Properties, "ALLOW_MULTI_SIGN", 1)
	signer := checkpointTestKey(t, 12).Address()
	err := m.state.Witnesses.Each(func(w *core.Witness) error {
		return m.state.Accounts.Put(&core.Account{
			Address: w.Address,
			WitnessPermission: &core.Permission{Id: 1, Type: core.Permission_Witness, Threshold: 1,
				Keys: []*core.Key{{Address: signer, Weight: 1}}},
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func nileChild(t *testing.T, m *Manager, parent *core.Block, slots int64, txs ...*core.Transaction) *core.Block {
	t.Helper()
	schedule, err := m.db.Get([]byte(activeScheduleKey))
	if err != nil {
		t.Fatal(err)
	}
	flag, err := m.state.Properties.RequireInt64("state_flag")
	if err != nil {
		t.Fatal(err)
	}
	if flag == 1 {
		slots += 2 // skip the two post-maintenance slots
	}
	prev := parent.BlockHeader.RawData
	ts := prev.Timestamp + 3000*slots
	producer, err := consensus.MainnetScheduledWitness(schedule, prev.Timestamp, ts, true, flag == 1)
	if err != nil {
		t.Fatal(err)
	}
	b := mkBlock(t, prev.Number+1, localBlockID(t, parent), ts, txs...)
	b.BlockHeader.RawData.WitnessAddress = producer
	digest, err := block.HeaderRawHash(b.BlockHeader.RawData)
	if err != nil {
		t.Fatal(err)
	}
	b.BlockHeader.WitnessSignature, err = checkpointTestKey(t, 12).Sign(digest)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func nileRewardManager(t *testing.T) *Manager {
	t.Helper()
	m := nileChildManager(t)
	p := m.state.Properties
	putMemoTestProperty(t, p, "CHANGE_DELEGATION", 1)
	putMemoTestProperty(t, p, "CURRENT_CYCLE_NUMBER", 5)
	putMemoTestProperty(t, p, "WITNESS_PAY_PER_BLOCK", 8_000_000)
	putMemoTestProperty(t, p, "WITNESS_127_PAY_PER_BLOCK", 54_000_000)
	return m
}

func TestNileStandbyCacheMaintenance(t *testing.T) {
	m := nileRewardManager(t)
	first := nileChild(t, m, m.HeadBlock(), 1)
	if err := m.PushBlock(first); err != nil {
		t.Fatal(err)
	}
	original := m.nileStandbyCache
	if original == nil || original.Cycle != 5 || original.TotalVotes != 27 {
		t.Fatalf("initial ranking: %+v", original)
	}
	if err := m.PushBlock(nileChild(t, m, first, 1)); err != nil {
		t.Fatal(err)
	}
	if m.nileStandbyCache != original {
		t.Fatal("ranking was not reused within the cycle")
	}

	candidate := first.BlockHeader.RawData.WitnessAddress
	if err := m.state.Votes.Put(&core.Votes{Address: addrA, NewVotes: []*core.Vote{{VoteAddress: candidate, VoteCount: 27}}}); err != nil {
		t.Fatal(err)
	}
	if err := m.RunMaintenance(); err != nil {
		t.Fatal(err)
	}
	if m.nileStandbyCache != nil {
		t.Fatal("maintenance retained pre-tally ranking")
	}
	next := nileChild(t, m, m.HeadBlock(), 1)
	if err := m.PushBlock(next); err != nil {
		t.Fatal(err)
	}
	current := m.nileStandbyCache
	if current == nil || current == original || current.Cycle != 6 || current.TotalVotes != 54 ||
		len(current.Ranked) != 27 || !bytes.Equal(current.Ranked[0].Address, candidate) {
		t.Fatalf("post-tally ranking: %+v", current)
	}
	checkNileTallyReward(t, m, candidate, next)
}

func checkNileTallyReward(t *testing.T, m *Manager, candidate []byte, next *core.Block) {
	t.Helper()
	// 28 of 54 votes, with 20% brokerage. The producer is paid separately.
	want := int64(22_400_000)
	if bytes.Equal(candidate, next.BlockHeader.RawData.WitnessAddress) {
		want += 6_400_000
	}
	if got, err := m.state.Delegation.GetReward(6, candidate); err != nil || got != want {
		t.Fatalf("post-maintenance reward = %d, %v; want %d", got, err, want)
	}
}

func TestNileStandbyCacheRejectedFork(t *testing.T) {
	m, side := nileRewardManager(t), nileRewardManager(t)
	parent := m.HeadBlock()
	for _, ledger := range []*Manager{m, side} {
		if err := ledger.state.Properties.SaveNextMaintenanceTime(parent.BlockHeader.RawData.Timestamp + 6000); err != nil {
			t.Fatal(err)
		}
	}
	push := func(ledger *Manager, b *core.Block) {
		t.Helper()
		if err := ledger.PushBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	// Both branches enter cycle 6, but only the original branch has
	// another 27 votes pending in its revocable #3 state.
	first := nileChild(t, m, parent, 1)
	push(m, first)
	candidate := first.BlockHeader.RawData.WitnessAddress
	castVote(t, m, addrA, 27, &core.VoteWitnessContract_Vote{VoteAddress: candidate, VoteCount: 27})
	tip := nileChild(t, m, first, 1)
	push(m, tip)

	// The side branch crosses maintenance at #3 and caches the other
	// ranking at #4. Its invalid #5 must undo both effects.
	fork := nileChild(t, side, parent, 2)
	push(side, fork)
	push(m, fork)
	child := nileChild(t, side, fork, 1)
	push(side, child)
	push(m, child)
	bad := nileChild(t, side, child, 1)
	bad.BlockHeader.WitnessSignature = nil
	if err := m.PushBlock(bad); !errors.Is(err, consensus.ErrSignatureMissing) {
		t.Fatalf("expected bad fork tip to be rejected, got %v", err)
	}
	if !bytes.Equal(m.Head().ID, localBlockID(t, tip)) {
		t.Fatal("failed fork changed the canonical tip")
	}

	next := nileChild(t, m, tip, 1)
	push(m, next)
	checkNileTallyReward(t, m, candidate, next)
}

func TestNileStandbyCacheSwitchFork(t *testing.T) {
	m := nileRewardManager(t)
	parent := m.HeadBlock()
	old := nileChild(t, m, parent, 1)
	alt := nileChild(t, m, parent, 2)
	if err := m.PushBlock(old); err != nil {
		t.Fatal(err)
	}
	original := m.nileStandbyCache
	if err := m.PushBlock(alt); err != nil {
		t.Fatal(err)
	}
	if original == nil || m.nileStandbyCache != original {
		t.Fatal("equal-height side block changed the ranking")
	}
	tip := nileChild(t, m, alt, 1)
	if err := m.PushBlock(tip); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.Head().ID, localBlockID(t, tip)) {
		t.Fatal("longer branch not selected")
	}
	// The cycle and optimization flag have not changed. A cycle check alone
	// would incorrectly reuse the old branch's ranking during re-execution.
	next := m.nileStandbyCache
	if next == nil || next == original || next.Cycle != original.Cycle || next.Optimized != original.Optimized {
		t.Fatalf("fork failed to rebuild same-cycle ranking: %+v", next)
	}
	for _, tc := range []struct {
		b    *core.Block
		want int64
	}{
		{old, 3_200_000}, // two standby shares, orphaned producer pay revoked
		{alt, 9_600_000},
		{tip, 9_600_000},
	} {
		if got, err := m.state.Delegation.GetReward(5, tc.b.BlockHeader.RawData.WitnessAddress); err != nil || got != tc.want {
			t.Errorf("reward for slot %d = %d, %v; want %d", tc.b.BlockHeader.RawData.Timestamp, got, err, tc.want)
		}
	}
}
