package node

import (
	"bytes"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

// The creation branch precedes sponsorship in the native processor. Call only
// for an existing recipient; historical replay with provisioning disables fees.
func (m *Manager) planExistingBandwidth(tx *core.Transaction, size int, payer *core.Account, now int64, p bandwidth.Params) (bandwidth.Charge, *bandwidth.AssetCharge, error) {
	c := tx.RawData.Contract[0]
	if c.GetType() == core.Transaction_Contract_TransferAssetContract {
		var op core.TransferAssetContract
		if err := c.GetParameter().UnmarshalTo(&op); err != nil {
			return bandwidth.Charge{}, nil, err
		}
		v2, err := m.state.Properties.AssetIDsEnabled()
		if err != nil {
			return bandwidth.Charge{}, nil, err
		}
		a, err := bandwidth.PlanAsset(size, payer, op.AssetName, v2, now, p, m.state.AssetIssues.Get, m.state.Accounts.Get)
		if err != nil {
			return bandwidth.Charge{}, nil, err
		}
		if a != nil {
			// A sponsored name transfer writes both issuance capsules. The
			// ID and issuer alone do not distinguish two names of one issuer.
			if a.Mirror != nil && !bytes.Equal(a.Issue.Name, a.Mirror.Name) {
				return bandwidth.Charge{}, nil, fmt.Errorf("bandwidth: V2 mirror %s name mismatch", a.Issue.Id)
			}
			return bandwidth.Charge{Size: size, NetUsed: int64(size)}, a, nil
		}
	}
	b, err := bandwidth.Plan(size, payer, now, p, m.state.Properties.PublicBandwidth)
	return b, nil, err
}

func (m *Manager) feeAccount(p *transactionFeePlan) (*core.Account, error) {
	if p.assetCharge != nil {
		// Native bandwidth settlement precedes any other transaction-wide fee.
		return proto.Clone(p.assetCharge.Payer).(*core.Account), nil
	}
	return m.state.Accounts.Get(p.owner)
}

// Runs in the caller's revocable block or admission session. The final payer
// put remains common so any separate surcharge applies exactly once.
func (m *Manager) applyBandwidthPlan(p *transactionFeePlan, payer *core.Account) error {
	if a := p.assetCharge; a != nil {
		if err := m.state.AssetIssues.Put(a.Issue, a.V2); err != nil {
			return err
		}
		if a.Mirror != nil {
			if err := m.state.AssetIssues.Put(a.Mirror, true); err != nil {
				return err
			}
		}
		if a.Issuer != nil {
			return m.state.Accounts.Put(a.Issuer)
		}
		return nil
	}
	if err := bandwidth.ApplyWithParams(payer, p.charge, p.now, p.params); err != nil {
		return err
	}
	if pool := p.charge.PublicAfter; pool != nil {
		return m.state.Properties.SavePublicBandwidth(*pool)
	}
	return nil
}
