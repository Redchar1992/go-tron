package block

import (
	"fmt"
	"math"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

const (
	maxTxWire          = 512_000
	maxExpirationDelta = 86_400_000
)

// InclusionPolicy is for signed transactions in a block, not pending pool admission.
// Both clocks refer to the canonical parent; a late child does not move the cutoffs.
type InclusionPolicy struct {
	ParentMS                    int64
	Optimized, AfterMaintenance bool
}

func (p InclusionPolicy) CheckCounts(tx *core.Transaction) error {
	if n := len(tx.GetRawData().GetContract()); n != 1 {
		return fmt.Errorf("transaction requires exactly one contract, got %d", n)
	}
	if p.Optimized && len(tx.GetRet()) > 1 {
		return fmt.Errorf("transaction result count exceeds contract count")
	}
	return nil
}

// CheckCommon mirrors java-tron Manager.validateCommon after the signed counts
// check and TAPOS, before duplicate detection, signature checks or fee collection.
func (p InclusionPolicy) CheckCommon(tx *core.Transaction) error {
	if p.ParentMS < 0 || p.ParentMS > math.MaxInt64-maxExpirationDelta {
		return fmt.Errorf("invalid parent timestamp: %d", p.ParentMS)
	}
	// Bound work before copying. Both independent size limits must pass.
	if tx == nil {
		return fmt.Errorf("missing transaction")
	}
	if n := proto.Size(tx); n > maxTxWire {
		return fmt.Errorf("transaction size %d exceeds %d", n, maxTxWire)
	}
	if p.Optimized {
		noRet := proto.CloneOf(tx)
		noRet.Ret = nil
		// Two 64-byte result reserves, distinct from the bandwidth charge.
		if n := proto.Size(noRet) + 128; n > maxTxWire {
			return fmt.Errorf("reserved transaction size %d exceeds %d", n, maxTxWire)
		}
	}
	exp := tx.GetRawData().GetExpiration()
	if p.Optimized {
		slot := p.ParentMS + 3000
		if p.AfterMaintenance {
			slot += 6000
		}
		if exp < slot {
			return fmt.Errorf("transaction expiration %d before next slot %d", exp, slot)
		}
	}
	if exp <= p.ParentMS || exp > p.ParentMS+maxExpirationDelta {
		return fmt.Errorf("transaction expiration %d outside parent window (%d, %d]", exp, p.ParentMS, p.ParentMS+maxExpirationDelta)
	}
	return nil
}
