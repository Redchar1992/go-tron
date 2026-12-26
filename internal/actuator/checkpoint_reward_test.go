package actuator

import (
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestSettleCheckpointRewardsWithRanking(t *testing.T) {
	const cycle = 42
	for _, tc := range []struct {
		name      string
		optimized bool
		delegated int64
		votes     int64
	}{
		{"legacy ties", false, 1, 2},
		{"optimized ties", true, 1, 2},
		{"no positive votes", true, 1, 0},
		{"direct allowance", false, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.New(db.NewDatabase(db.NewMemKV()))
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(st.Properties.SaveChangeDelegation(tc.delegated))
			must(st.Properties.SaveCurrentCycleNumber(cycle))
			must(st.Properties.PutInt64([]byte("WITNESS_PAY_PER_BLOCK"), 8_000_003))
			must(st.Properties.PutInt64([]byte("WITNESS_127_PAY_PER_BLOCK"), 128_000_007))
			// Three candidates tie for the last slot. Include a zero-vote
			// witness, existing stocks and both brokerage extremes.
			for i := range 130 {
				addr := addr21(byte(i))
				votes := tc.votes
				if i >= 126 {
					votes /= 2
				}
				if i == 129 {
					votes = 0
				}
				must(st.Witnesses.Put(&core.Witness{Address: addr, VoteCount: votes}))
				must(st.Accounts.Put(&core.Account{Address: addr, Allowance: 17}))
				must(st.Delegation.AddReward(cycle, addr, 23))
				must(st.Delegation.SetBrokerageAt(cycle, addr, i%101))
			}
			ranking, err := ComputeStandbyRanking(st, cycle, tc.optimized)
			must(err)
			if tc.votes > 0 && (ranking.Candidates != 130 || len(ranking.Ranked) != 127 || ranking.TotalVotes != 253) {
				t.Fatalf("candidates=%d standby=%d votes=%d", ranking.Candidates, len(ranking.Ranked), ranking.TotalVotes)
			}
			// Compare every result field and the serialized ledger after
			// each payout. The second block reuses the first block's ranking.
			for _, producer := range [][]byte{addr21(37), addr21(100)} {
				st.DB.BuildSession()
				want, err := SettleCheckpointRewards(st, producer, tc.optimized)
				must(err)
				rows, err := st.DB.Scan(nil)
				must(err)
				if !st.DB.Revoke() {
					t.Fatal("missing reference session")
				}

				got, err := SettleCheckpointRewardsWithRanking(st, producer, ranking)
				must(err)
				if *got != *want {
					t.Fatalf("producer %x: cached %+v, uncached %+v", producer, *got, *want)
				}
				after, err := st.DB.Scan(nil)
				must(err)
				if !reflect.DeepEqual(after, rows) {
					t.Fatalf("producer %x: cached payouts changed ledger bytes", producer)
				}
			}
		})
	}
}
