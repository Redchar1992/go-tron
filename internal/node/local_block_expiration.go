package node

import (
	"errors"
	"fmt"
	"math"

	"github.com/Redchar1992/go-tron/internal/khaos"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	localInclusionSlotMS           int64 = 3000
	localInclusionMaintenanceSlots int64 = 2
)

type localBlockExpiration struct {
	parentMS, latestMS, nextSlotMS int64
}

// localBlockExpirationAt is called against the selected block's parent and
// its revocable state, before any transaction executes. During a fork switch
// or journal replay, the Manager's tentative head may be a different block.
//
// Mirror the expiration part of v37 Manager.validateCommon. The native
// checkpoint also checks the serialized envelope, counts and TAPOS; this
// path doesn't change those checks or reuse the pending-pool policy.
func (m *Manager) localBlockExpirationAt(parent *khaos.KBlock) (localBlockExpiration, error) {
	var p localBlockExpiration
	header := parent.Block.GetBlockHeader().GetRawData()
	if header == nil {
		return p, fmt.Errorf("missing canonical parent header %x", parent.ID)
	}
	p.parentMS = header.GetTimestamp()
	if p.parentMS < 0 || p.parentMS > math.MaxInt64-maxTransactionLifetimeMs {
		return p, fmt.Errorf("invalid parent timestamp %d (parent %x)", p.parentMS, parent.ID)
	}
	p.latestMS = p.parentMS + maxTransactionLifetimeMs

	props := m.state.Properties
	clock, present, err := props.GetInt64([]byte("LATEST_BLOCK_HEADER_TIMESTAMP"))
	if err != nil {
		return p, fmt.Errorf("read parent LATEST_BLOCK_HEADER_TIMESTAMP: %w", err)
	}
	if !present && parent.Num != 0 {
		return p, fmt.Errorf("missing parent LATEST_BLOCK_HEADER_TIMESTAMP for %x", parent.ID)
	}
	if present && clock != p.parentMS {
		return p, fmt.Errorf("parent LATEST_BLOCK_HEADER_TIMESTAMP %d does not match header %d (%x)", clock, p.parentMS, parent.ID)
	}

	// In a complete unconfigured local ledger, absence of this switch has
	// v37's CommitteeConfig default (0). An unreadable property is not absent.
	opt, _, err := props.GetInt64([]byte("CONSENSUS_LOGIC_OPTIMIZATION"))
	if err != nil {
		return p, fmt.Errorf("read parent CONSENSUS_LOGIC_OPTIMIZATION: %w", err)
	}
	switch opt {
	case 0:
		return p, nil
	case 1:
	default:
		return p, fmt.Errorf("invalid parent CONSENSUS_LOGIC_OPTIMIZATION %d", opt)
	}

	flag, present, err := props.GetInt64([]byte("state_flag"))
	if err != nil {
		return p, fmt.Errorf("read parent state_flag: %w", err)
	}
	// Genesis has not processed a maintenance block (v37 initializes 0).
	// Past genesis an optimized parent without this row is not proven to
	// be a normal slot, including ordinary stores created by older builds.
	if !present && parent.Num != 0 {
		return p, fmt.Errorf("missing parent state_flag for optimized parent %x", parent.ID)
	}
	if flag != 0 && flag != 1 {
		return p, fmt.Errorf("invalid parent state_flag %d", flag)
	}
	p.nextSlotMS = p.parentMS + (1+flag*localInclusionMaintenanceSlots)*localInclusionSlotMS
	return p, nil
}

func (p localBlockExpiration) check(tx *core.Transaction) error {
	if tx.GetRawData() == nil {
		return errors.New("transaction expiration requires raw data")
	}
	exp := tx.GetRawData().GetExpiration()
	if p.nextSlotMS != 0 && exp < p.nextSlotMS {
		return fmt.Errorf("transaction expiration %d before next slot %d", exp, p.nextSlotMS)
	}
	if exp <= p.parentMS || exp > p.latestMS {
		return fmt.Errorf("transaction expiration %d outside parent window (%d, %d]", exp, p.parentMS, p.latestMS)
	}
	return nil
}
