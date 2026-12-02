package replay

import (
	"encoding/hex"
	"fmt"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

type recallObservation struct {
	Address                                   string
	CreateTime, EnergyLastMS, BandwidthLastMS *int64
}
type recallView struct {
	Source                string
	Before, After, Target BlockFixture
	Accounts              map[string]recallObservation
}
type recallHistory struct {
	SchemaVersion  int
	Target, Parent string
	Views          []recallView
}
type RecallClockField struct {
	Address  string `json:"address"`
	Resource string `json:"resource"`
	Indices  []int  `json:"recallIndices"`
	Slot     int64  `json:"rawSlot"`
}
type DelegationAudit struct {
	Grants           int                `json:"grants"`
	Recalls          int                `json:"recalls"`
	EnergyRecalls    int                `json:"energyRecalls"`
	BandwidthRecalls int                `json:"bandwidthRecalls"`
	Receivers        int                `json:"distinctRecallReceivers"`
	Lanes            int                `json:"distinctReceiverResourceFields"`
	Retained         []RecallClockField `json:"retainedBlockCloseFields"`
	Scope            string             `json:"scope"`
}

// Audit only clocks actually unchanged on two later solid replicas. A later
// usage counter (Wallet decays it on read), principal or advanced clock cannot
// be substituted for a parent input or for a measured block-close output.
func (f *ContractBlockFixture) AuditDelegations(b *core.Block) (*DelegationAudit, error) {
	h := f.delegations
	if h == nil {
		return nil, nil
	}
	if f.Network != "mainnet" || f.ParentHeader == nil || h.SchemaVersion != 1 || h.Parent != f.ParentHeader.BlockID || h.Target != f.Block.BlockID || len(h.Views) != 2 {
		return nil, fmt.Errorf("unbound delegation sources")
	}
	ms := f.ParentHeader.Timestamp
	slot := resource.HeadSlot(ms, 0)
	if slot*resource.BlockProducedIntervalMs != ms {
		return nil, fmt.Errorf("unaligned mainnet clock")
	}
	type lane struct {
		who string
		r   core.ResourceCode
	}
	a := &DelegationAudit{Scope: "Two later solid account views retaining the exact target parent clock constrain only the block-close field. No parent usage, stake, lock or full state is inferred."}
	rec := map[lane][]int{}
	seen := map[string]bool{}
	var order []lane
	var receivers []string
	for i, tx := range b.Transactions {
		if len(tx.GetRawData().GetContract()) != 1 || tx.RawData.Contract[0] == nil {
			return nil, fmt.Errorf("missing single signed contract at %d", i)
		}
		c := tx.RawData.Contract[0]
		switch c.Type {
		case core.Transaction_Contract_DelegateResourceContract:
			a.Grants++
		case core.Transaction_Contract_UnDelegateResourceContract:
			var op core.UnDelegateResourceContract
			if err := c.Parameter.UnmarshalTo(&op); err != nil {
				return nil, err
			}
			if len(op.ReceiverAddress) != 21 || op.ReceiverAddress[0] != 0x41 || op.Balance <= 0 {
				return nil, fmt.Errorf("invalid signed recall %d", i)
			}
			switch op.Resource {
			case core.ResourceCode_ENERGY:
				a.EnergyRecalls++
			case core.ResourceCode_BANDWIDTH:
				a.BandwidthRecalls++
			default:
				return nil, fmt.Errorf("unsupported recalled resource")
			}
			l := lane{hex.EncodeToString(op.ReceiverAddress), op.Resource}
			if rec[l] == nil {
				order = append(order, l)
			}
			if !seen[l.who] {
				receivers = append(receivers, l.who)
				seen[l.who] = true
			}
			rec[l] = append(rec[l], i)
			a.Recalls++
		}
	}
	a.Receivers, a.Lanes = len(receivers), len(order)
	if a.Recalls == 0 || len(h.Views[0].Accounts) != a.Receivers {
		return nil, fmt.Errorf("incomplete recall cohort")
	}
	sources := []string{"http://13.228.119.63:8091/walletsolidity", "http://18.139.193.235:8091/walletsolidity"}
	for i, v := range h.Views {
		if v.Source != sources[i] || v.Target.BlockID != h.Target || v.Before.Number <= f.Block.Number || v.Before.Timestamp <= f.Block.Timestamp || v.After.Number < v.Before.Number || v.After.Timestamp < v.Before.Timestamp || (v.After.Number == v.Before.Number && v.After.BlockID != v.Before.BlockID) {
			return nil, fmt.Errorf("invalid delegation view %d", i)
		}
		for _, hdr := range []BlockFixture{v.Target, v.Before, v.After} {
			if e := checkEvidenceHeader(hdr); e != nil {
				return nil, e
			}
		}
		for who, row := range v.Accounts {
			if !seen[who] || row.Address != who || row.CreateTime == nil || *row.CreateTime <= 0 || *row.CreateTime > v.After.Timestamp || row.EnergyLastMS == nil || row.BandwidthLastMS == nil {
				return nil, fmt.Errorf("unknown or incomplete native account %s", who)
			}
			for _, x := range []int64{*row.EnergyLastMS, *row.BandwidthLastMS} {
				if x < 0 || x > v.After.Timestamp || x%resource.BlockProducedIntervalMs != 0 {
					return nil, fmt.Errorf("invalid Wallet time for %s", who)
				}
			}
			if i == 1 && *h.Views[0].Accounts[who].CreateTime != *row.CreateTime {
				return nil, fmt.Errorf("later account identity changed for %s", who)
			}
		}
	}
	last := func(r recallObservation, c core.ResourceCode) int64 {
		if c == core.ResourceCode_ENERGY {
			return *r.EnergyLastMS
		}
		return *r.BandwidthLastMS
	}
	// Every primary candidate, and the first two non-candidates in signed order,
	// must have a second source. Dropping an inconvenient observation is not allowed.
	expected := map[string]bool{}
	for _, l := range order {
		r := h.Views[0].Accounts[l.who]
		if *r.CreateTime < ms && last(r, l.r) == ms {
			expected[l.who] = true
		}
	}
	controls := 0
	for _, who := range receivers {
		if !expected[who] && controls < 2 {
			expected[who] = true
			controls++
		}
	}
	if len(expected) != len(h.Views[1].Accounts) {
		return nil, fmt.Errorf("incomplete corroborating cohort")
	}
	for who := range expected {
		if _, ok := h.Views[1].Accounts[who]; !ok {
			return nil, fmt.Errorf("missing second source for %s", who)
		}
	}
	for _, l := range order {
		exact := true
		for _, v := range h.Views {
			r, ok := v.Accounts[l.who]
			if !ok || *r.CreateTime >= ms {
				exact = false
				continue
			}
			clock := last(r, l.r)
			if clock < ms {
				return nil, fmt.Errorf("native %s recall clock for %s predates the signed recall", l.r, l.who)
			}
			exact = exact && clock == ms
		}
		if exact {
			a.Retained = append(a.Retained, RecallClockField{l.who, l.r.String(), rec[l], slot})
		}
	}
	return a, nil
}
