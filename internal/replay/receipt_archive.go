package replay

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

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

// The companion name is derived, not a URL or arbitrary path from a fixture.
// Check the digest of the raw HTTP JSON, not gzip timestamps or headers.
func loadReceiptArchive(path, digest string) ([]blockInfo, error) {
	if len(digest) != 64 {
		return nil, fmt.Errorf("replay: invalid receipt archive SHA-256")
	}
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) + ".receipts.json.gz"
	f, err := dir.Open(name)
	if err != nil {
		return nil, fmt.Errorf("replay: open receipt archive: %w", err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	const limit = 32 << 20
	b, err := io.ReadAll(io.LimitReader(z, limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit || fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
		return nil, fmt.Errorf("replay: oversized receipt archive or SHA-256 mismatch")
	}
	var entries []blockInfo
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("replay: decode receipt archive: %w", err)
	}
	return entries, nil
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

// ResolvedReceipts binds every bulk row to the transaction at the same block
// position. A block's ret is in the Merkle leaf, not a locally executed result.
// Only storageWrites may supplement an oracle (TransactionInfo has no such field).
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
		out := Receipt{ResMessageHex: entry.ResMessageHex, Fee: entry.Fee, NetUsage: r.NetUsage, NetFee: r.NetFee, EnergyUsage: r.EnergyUsage, EnergyFee: r.EnergyFee,
			OriginEnergyUsage: r.OriginEnergyUsage, EnergyPenaltyTotal: r.EnergyPenaltyTotal, Result: r.Result, ContractResult: entry.ContractResult, ContractAddress: entry.ContractAddress, Logs: entry.Logs}
		if out.Logs == nil {
			out.Logs = []ReceiptLog{}
		}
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
	for id, extra := range f.Receipts {
		out, ok := vm[id]
		if !ok {
			return nil, nil, fmt.Errorf("replay: inline receipt %s absent from bulk VM set", id)
		}
		writes := extra.StorageWrites
		extra.StorageWrites = nil
		if !reflect.DeepEqual(extra, Receipt{}) && !reflect.DeepEqual(extra, out) {
			return nil, nil, fmt.Errorf("replay: inline receipt contradicts bulk oracle for %s", id)
		}
		out.StorageWrites = writes
		vm[id] = out
	}
	return vm, cov, nil
}
