package replay

import (
	"encoding/json"
	"fmt"
	"os"
)

// Receipt is the on-chain transaction receipt captured from gettransactioninfobyid — the
// oracle values the differential harness diffs go-tron's execution against. The bandwidth
// fields (fee / net_usage / net_fee) drive the M2.5 bandwidth oracle; the energy fields
// drive the M3.5 energy-receipt oracle for contract (Create/Trigger) transactions.
type Receipt struct {
	Fee                int64  `json:"fee"`
	NetUsage           int64  `json:"netUsage"`
	NetFee             int64  `json:"netFee"`
	EnergyUsage        int64  `json:"energyUsage"`
	EnergyFee          int64  `json:"energyFee"`
	OriginEnergyUsage  int64  `json:"originEnergyUsage"`
	EnergyUsageTotal   int64  `json:"energyUsageTotal"`
	EnergyPenaltyTotal *int64 `json:"energyPenaltyTotal,omitempty"` // nil: not captured, distinct from an explicit zero
	// Result/contractResult/logs are the execution-side fields returned by
	// gettransactioninfobyid. They are optional because older bandwidth-only fixtures do
	// not carry them.
	ResMessageHex   string       `json:"resMessageHex,omitempty"` // raw java-tron TransactionInfo resMessage; never a budget input
	Result          string       `json:"result,omitempty"`
	ContractResult  []string     `json:"contractResult,omitempty"`
	ContractAddress string       `json:"contractAddress,omitempty"`
	Logs            []ReceiptLog `json:"logs,omitempty"`
	// StorageWrites is populated only by an archive/state-delta capture. TronGrid's
	// transaction-info endpoint does not expose it, so an absent map means "unverified",
	// not an empty delta.
	StorageWrites map[string]map[string]string `json:"storageWrites,omitempty"`
}

// BaseEnergy derives the VM cost before the dynamic-energy penalty from two
// receipt fields. A legacy fixture that did not capture the penalty is not an oracle.
func (r Receipt) BaseEnergy() (int64, error) {
	if r.EnergyPenaltyTotal == nil {
		return 0, fmt.Errorf("replay: energy penalty not captured")
	}
	penalty := *r.EnergyPenaltyTotal
	if penalty < 0 || penalty > r.EnergyUsageTotal {
		return 0, fmt.Errorf("replay: invalid energy penalty %d for total %d", penalty, r.EnergyUsageTotal)
	}
	return r.EnergyUsageTotal - penalty, nil
}

// ReceiptLog is the stable JSON form of protocol.TransactionInfo.Log.
type ReceiptLog struct {
	Address string   `json:"address"`
	Topics  []string `json:"topics"`
	Data    string   `json:"data"`
}

// LoadReceipts reads a txID -> Receipt map (receipts.json).
func LoadReceipts(path string) (map[string]Receipt, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]Receipt
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("replay: parse %s: %w", path, err)
	}
	return m, nil
}
