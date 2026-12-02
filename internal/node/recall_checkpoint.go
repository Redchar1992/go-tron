package node

import (
	"encoding/hex"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/state"
)

// Compare independently retained raw slots only AFTER the full Manager block
// session succeeded. A scoped run, failed prefix or advanced later clock does
// not count as a successful historical state comparison.
func compareRecallClocks(r *CheckpointReport, st *state.State) error {
	if r.DelegationAudit == nil {
		return nil
	}
	for _, f := range r.DelegationAudit.Retained {
		who, err := hex.DecodeString(f.Address)
		if err != nil {
			return err
		}
		a, err := st.Accounts.Get(who)
		if err != nil {
			return err
		}
		var actual int64
		switch f.Resource {
		case "ENERGY":
			actual = a.GetAccountResource().GetLatestConsumeTimeForEnergy()
		case "BANDWIDTH":
			actual = a.LatestConsumeTime
		default:
			return fmt.Errorf("unknown corroborated resource %q", f.Resource)
		}
		r.RecallClocksChecked++
		if actual == f.Slot {
			r.RecallClocksMatched++
		} else {
			addDivergence(&r.ContractBlockReport, "block", "postRecallClock:"+f.Address+":"+f.Resource, fmt.Sprint(actual), fmt.Sprint(f.Slot))
		}
	}
	return nil
}
