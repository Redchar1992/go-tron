package replay

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// ReceiptCoverage measures oracle completeness, not VM execution coverage.
type ReceiptCoverage struct {
	Storage      *StorageCoverage `json:"checkpointStorage,omitempty"`
	Transactions int              `json:"transactions"`
	VMResults    int              `json:"vmResults"`
	Outcomes     map[string]int   `json:"outcomes"`
}

type bulkResource struct {
	Result             string `json:"result"`
	NetUsage           int64  `json:"net_usage"`
	NetFee             int64  `json:"net_fee"`
	EnergyFee          int64  `json:"energy_fee"`
	EnergyUsage        int64  `json:"energy_usage"`
	OriginEnergyUsage  int64  `json:"origin_energy_usage"`
	EnergyUsageTotal   *int64 `json:"energy_usage_total"`
	EnergyPenaltyTotal *int64 `json:"energy_penalty_total"`
}

type blockInfo struct {
	ID              string        `json:"id"`
	BlockNumber     int64         `json:"blockNumber"`
	BlockTimeStamp  int64         `json:"blockTimeStamp"`
	Fee             int64         `json:"fee"`
	Overall         string        `json:"result"`
	ResMessageHex   string        `json:"resMessage"`
	Resource        *bulkResource `json:"receipt"`
	ContractResult  []string      `json:"contractResult"`
	ContractAddress string        `json:"contract_address"`
	Logs            []ReceiptLog  `json:"log"`
}

// Check wire-field presence before JSON defaults erase the distinction between
// a pure storage supplement and, e.g., an explicit conflicting zero payer fee.
func validateBulkOverlays(raw []byte) error {
	var wire struct {
		Receipts map[string]map[string]json.RawMessage `json:"receipts"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	for id, fields := range wire.Receipts {
		if _, ok := fields["result"]; ok {
			var result string
			if err := json.Unmarshal(fields["result"], &result); err == nil && result != "" {
				continue
			}
		}
		if _, ok := fields["storageWrites"]; !ok || len(fields) != 1 {
			return fmt.Errorf("replay: inline receipt %s needs a VM result or a storage-only supplement", id)
		}
	}
	return nil
}

// checkBulkReceiptBilling is used only after the row's identity, resource
// receipt, and result are validated. Check fields in a fixed order and leave
// optional energy operands absent when they were not recorded.
func checkBulkReceiptBilling(entry blockInfo, position int) error {
	r := entry.Resource
	var field string
	switch {
	case entry.Fee < 0:
		field = "fee"
	case r.NetUsage < 0:
		field = "net_usage"
	case r.NetFee < 0:
		field = "net_fee"
	case r.EnergyFee < 0:
		field = "energy_fee"
	case r.EnergyUsage < 0:
		field = "energy_usage"
	case r.OriginEnergyUsage < 0:
		field = "origin_energy_usage"
	case r.EnergyUsageTotal != nil && *r.EnergyUsageTotal < 0:
		field = "energy_usage_total"
	case r.EnergyPenaltyTotal != nil && *r.EnergyPenaltyTotal < 0:
		field = "energy_penalty_total"
	default:
		return nil
	}
	return fmt.Errorf("replay: negative receipt %s at block %d transaction %d", field, entry.BlockNumber, position)
}

func cloneArchivedAmount(p *int64) *int64 {
	if p == nil {
		return nil
	}
	value := *p
	return &value
}

func cloneArchivedLogs(logs []ReceiptLog) []ReceiptLog {
	if logs == nil {
		return []ReceiptLog{}
	}
	out := slices.Clone(logs)
	for i := range out {
		out[i].Topics = slices.Clone(out[i].Topics)
	}
	return out
}

func cloneArchivedWrites(writes map[string]map[string]string) map[string]map[string]string {
	out := maps.Clone(writes)
	for contract, slots := range out {
		out[contract] = maps.Clone(slots)
	}
	return out
}

// ResolvedReceipts binds every bulk row to the transaction at the same block
// position. A block's ret is in the Merkle leaf, not a locally executed result.
// Only storageWrites may supplement an oracle (TransactionInfo has no such field).
// Archive-backed results are detached from the fixture and other calls.
func (f *ContractBlockFixture) ResolvedReceipts() (map[string]Receipt, *ReceiptCoverage, error) {
	if f.ReceiptArchiveSHA256 == "" {
		return f.Receipts, nil, nil
	}
	if len(f.blockInfos) == 0 || len(f.blockInfos) != len(f.Block.Transactions) {
		return nil, nil, fmt.Errorf("replay: %d bulk receipts for %d transactions", len(f.blockInfos), len(f.Block.Transactions))
	}
	cov := &ReceiptCoverage{Transactions: len(f.blockInfos), Outcomes: map[string]int{}}
	vm := make(map[string]Receipt)
	seen := make(map[string]bool, len(f.blockInfos))
	for i, entry := range f.blockInfos {
		tf := f.Block.Transactions[i]
		raw, err := hex.DecodeString(tf.RawDataHex)
		if err != nil || entry.ID != fmt.Sprintf("%x", sha256.Sum256(raw)) || entry.ID != tf.TxID || seen[entry.ID] || entry.BlockNumber != f.Block.Number || entry.BlockTimeStamp != f.Block.Timestamp || entry.Resource == nil {
			return nil, nil, fmt.Errorf("replay: invalid receipt identity at block %d transaction %d (%s)", f.Block.Number, i, entry.ID)
		}
		seen[entry.ID] = true
		tx, err := tf.BuildTx()
		if err != nil {
			return nil, nil, err
		}
		isVM := false
		for _, c := range tx.GetRawData().GetContract() {
			if c.GetType() == core.Transaction_Contract_TriggerSmartContract || c.GetType() == core.Transaction_Contract_CreateSmartContract {
				isVM = true
			}
		}
		r := entry.Resource
		if !isVM {
			if r.Result != "" {
				return nil, nil, fmt.Errorf("replay: unexpected VM result for native transaction %d", i)
			}
			if err := checkBulkReceiptBilling(entry, i); err != nil {
				return nil, nil, err
			}
			continue
		}
		if len(tx.GetRawData().GetContract()) != 1 || len(tf.Ret) != 1 || r.Result == "" || r.Result == "DEFAULT" || tf.Ret[0].ContractRet != r.Result {
			return nil, nil, fmt.Errorf("replay: bulk VM result %q does not match the block ret for %s", r.Result, entry.ID)
		}
		// The TransactionInfo result is a different enum. Its default (SUCESS,
		// spelt this way by the protocol) is omitted by java-tron's HTTP writer.
		if (r.Result == "SUCCESS" && entry.Overall != "" && entry.Overall != "SUCESS") || (r.Result != "SUCCESS" && entry.Overall != "FAILED") {
			return nil, nil, fmt.Errorf("replay: contradictory overall/VM result for %s", entry.ID)
		}
		if err := checkBulkReceiptBilling(entry, i); err != nil {
			return nil, nil, err
		}
		out := Receipt{ResMessageHex: entry.ResMessageHex, Fee: entry.Fee, NetUsage: r.NetUsage, NetFee: r.NetFee, EnergyUsage: r.EnergyUsage, EnergyFee: r.EnergyFee,
			OriginEnergyUsage: r.OriginEnergyUsage, EnergyPenaltyTotal: cloneArchivedAmount(r.EnergyPenaltyTotal), Result: r.Result,
			ContractResult: slices.Clone(entry.ContractResult), ContractAddress: entry.ContractAddress, Logs: cloneArchivedLogs(entry.Logs)}
		if r.EnergyUsageTotal != nil {
			out.EnergyUsageTotal = *r.EnergyUsageTotal
		}
		if r.EnergyPenaltyTotal != nil {
			if r.EnergyUsageTotal == nil {
				return nil, nil, fmt.Errorf("replay: penalty without receipt total for %s", entry.ID)
			}
			if _, err := out.BaseEnergy(); err != nil {
				return nil, nil, err
			}
		}
		vm[entry.ID] = out
		cov.VMResults++
		cov.Outcomes[r.Result]++
	}
	// Preserve the original ownership and equality checks before checking
	// committed storage. Do not merge any supplement until they pass.
	for id, extra := range f.Receipts {
		out, ok := vm[id]
		if !ok {
			return nil, nil, fmt.Errorf("replay: inline receipt %s absent from bulk VM set", id)
		}
		extra.StorageWrites = nil
		if !reflect.DeepEqual(extra, Receipt{}) && !reflect.DeepEqual(extra, out) {
			return nil, nil, fmt.Errorf("replay: inline receipt contradicts bulk oracle for %s", id)
		}
	}
	// These receipts were validated in block order. Report the first
	// inconsistent committed write set in that order, not map order.
	for i, entry := range f.blockInfos {
		extra, ok := f.Receipts[entry.ID]
		if !ok {
			continue
		}
		out := vm[entry.ID]
		if out.Result != "SUCCESS" && len(extra.StorageWrites) != 0 {
			return nil, nil, fmt.Errorf("replay: nonempty committed storage contradicts failed VM result %s at block %d transaction %d",
				out.Result, f.Block.Number, i)
		}
		out.StorageWrites = cloneArchivedWrites(extra.StorageWrites)
		vm[entry.ID] = out
	}
	return vm, cov, nil
}
