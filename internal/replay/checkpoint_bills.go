package replay

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// ArchivedBill retains resource-field presence. In particular, failed TVM
// transactions whose HTTP receipt omitted energy_usage_total are not measurements of zero.
type ArchivedBill struct {
	ID                    string
	Fee, NetFee, NetUsage int64
	EnergyTotal           *int64
}

func (f *ContractBlockFixture) CheckpointOracles() (map[string]Receipt, *ReceiptCoverage, []ArchivedBill, error) {
	vm, cov, e := f.ResolvedReceipts()
	if e != nil {
		return nil, nil, nil, e
	}
	if cov == nil || cov.Transactions != len(f.Block.Transactions) {
		return nil, nil, nil, fmt.Errorf("checkpoint replay requires a pinned raw receipt for every transaction")
	}
	if cov.VMResults == 0 {
		return nil, nil, nil, fmt.Errorf("contract checkpoint replay requires at least one VM transaction")
	}
	if f.CheckpointStorageSHA256 != "" {
		cov.Storage, e = f.checkpointStorage(vm)
		if e != nil {
			return nil, nil, nil, e
		}
	}
	if err := f.checkCheckpointEnergySplit(vm); err != nil {
		return nil, nil, nil, err
	}
	bills := make([]ArchivedBill, len(f.blockInfos))
	for i, r := range f.blockInfos {
		bills[i] = ArchivedBill{r.ID, r.Fee, r.Resource.NetFee, r.Resource.NetUsage, cloneArchivedAmount(r.Resource.EnergyUsageTotal)}
	}
	return vm, cov, bills, nil
}

// checkCheckpointEnergySplit is a consistency check for receipts with a
// bound historical price, not a calculation of who had energy available.
func (f *ContractBlockFixture) checkCheckpointEnergySplit(vm map[string]Receipt) error {
	if f.BandwidthEvidenceSHA256 == "" {
		return nil
	}
	h, err := f.boundWireEvidence()
	if err != nil {
		return fmt.Errorf("checkpoint energy split: block %d: %w", f.Block.Number, err)
	}
	policy, err := h.policy(f.ParentHeader)
	if err != nil {
		return fmt.Errorf("checkpoint energy split: block %d: %w", f.Block.Number, err)
	}
	price := policy.EnergyPrice // policy rejects a nonpositive price
	for i, row := range f.blockInfos {
		r := row.Resource
		if _, ok := vm[row.ID]; !ok || r.EnergyUsageTotal == nil {
			continue
		}
		if r.EnergyFee%price != 0 {
			return fmt.Errorf("checkpoint energy split: energy_fee is not divisible by historical energy price at block %d transaction %d", f.Block.Number, i)
		}
		// ResolvedReceipts already rejected negative operands. Subtract
		// only after comparisons and do not count the penalty again.
		remaining := *r.EnergyUsageTotal
		if r.EnergyUsage <= remaining {
			remaining -= r.EnergyUsage
			if r.OriginEnergyUsage <= remaining && r.EnergyFee/price == remaining-r.OriginEnergyUsage {
				continue
			}
		}
		return fmt.Errorf("checkpoint energy split: energy split does not match energy_usage_total at block %d transaction %d", f.Block.Number, i)
	}
	return nil
}

// StorageCoverage describes expected deltas at checkpoint admission. It does
// not count executed transactions or prove historical state. Unknown and
// explicitly empty writes have different meanings in compareReceipt.
type StorageCoverage struct {
	SHA256     string `json:"sha256"`
	WithWrites int    `json:"withWrites"`
	Empty      int    `json:"empty"`
	Unknown    int    `json:"unknown"`
	Words      int    `json:"words"`
}

// TransactionInfo does not commit to local storage annotations. Bind the
// supplemental oracle to *every* VM position in signed block order, not the
// selected diagnostics. The compact JSON array uses sorted map keys and no
// omitempty: changing {} to null would otherwise silently disable a check.
func (f *ContractBlockFixture) checkpointStorage(vm map[string]Receipt) (*StorageCoverage, error) {
	cov, err := f.deriveCheckpointStorage(vm)
	if err != nil {
		return nil, err
	}
	if cov.SHA256 != f.CheckpointStorageSHA256 {
		return nil, fmt.Errorf("checkpoint storage commitment mismatch: have %s, want %s", cov.SHA256, f.CheckpointStorageSHA256)
	}
	return cov, nil
}

func (f *ContractBlockFixture) deriveCheckpointStorage(vm map[string]Receipt) (*StorageCoverage, error) {
	type obligation struct {
		ID     string                       `json:"txID"`
		Writes map[string]map[string]string `json:"writes"`
	}
	checks := make([]obligation, 0, len(vm))
	var cov StorageCoverage
	for _, tx := range f.Block.Transactions {
		receipt, ok := vm[tx.TxID]
		if !ok {
			continue
		}
		writes := receipt.StorageWrites
		checks = append(checks, obligation{tx.TxID, writes})
		switch {
		case writes == nil:
			cov.Unknown++
		case len(writes) == 0:
			cov.Empty++
		default:
			cov.WithWrites++
			for _, slots := range writes {
				if len(slots) == 0 {
					return nil, fmt.Errorf("checkpoint storage commitment: empty contract map at %s", tx.TxID)
				}
				cov.Words += len(slots)
			}
		}
	}
	raw, err := json.Marshal(checks)
	if err != nil {
		return nil, err
	}
	cov.SHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	return &cov, nil
}
