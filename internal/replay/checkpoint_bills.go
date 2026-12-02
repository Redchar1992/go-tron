package replay

import "fmt"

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
	bills := make([]ArchivedBill, len(f.blockInfos))
	for i, r := range f.blockInfos {
		bills[i] = ArchivedBill{r.ID, r.Fee, r.Resource.NetFee, r.Resource.NetUsage, r.Resource.EnergyUsageTotal}
	}
	return vm, cov, bills, nil
}
