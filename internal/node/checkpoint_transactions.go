package node

import (
	"encoding/hex"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// CheckpointTransaction is the Go side of a comparison, not an oracle.
// Populate it only from applied receipts; never use signed ret, HTTP values
// or Java observations to manufacture an execution result or a payer.
type CheckpointTransaction struct {
	Index             int                      `json:"index"`
	ID                string                   `json:"txID"`
	State             string                   `json:"state"`
	Owner             string                   `json:"owner"`
	NetPayer          string                   `json:"netPayer"`
	Origin            string                   `json:"origin"`
	Result            string                   `json:"result"`
	ContractAddress   string                   `json:"contractAddress"`
	Return            string                   `json:"return"`
	Logs              []replay.ReceiptLog      `json:"logs"`
	Writes            []actuator.StorageChange `json:"writes"`
	NetUsage          int64                    `json:"netUsage"`
	NetFee            int64                    `json:"netFee"`
	EnergyUsage       int64                    `json:"energyUsage"`
	OriginEnergyUsage int64                    `json:"originEnergyUsage"`
	EnergyTotal       int64                    `json:"energyTotal"`
	EnergyPenalty     int64                    `json:"energyPenalty"`
	EnergyFee         int64                    `json:"energyFee"`
	MultiSignFee      int64                    `json:"multiSignFee"`
	MemoFee           int64                    `json:"memoFee"`
	MemoPayer         string                   `json:"memoPayer,omitempty"`
	ActuatorFee       int64                    `json:"actuatorFee"`
	TotalFee          int64                    `json:"totalFee"`
}

func checkpointTransaction(index int, fee bandwidth.Receipt, vm *actuator.Receipt) (CheckpointTransaction, error) {
	id := hex.EncodeToString(fee.TxID)
	if fee.MemoFee < 0 || fee.MemoFee > fee.Fee || (fee.MemoFee > 0 && len(fee.Owner) == 0) {
		return CheckpointTransaction{}, fmt.Errorf("invalid memo debit at tx %d (%s)", index, id)
	}
	actuatorFee, ok := addNonnegativeFee(fee.AccountCreationFee, fee.ContractFee)
	if !ok {
		return CheckpointTransaction{}, fmt.Errorf("invalid actuator fee at tx %d (%s)", index, id)
	}
	row := CheckpointTransaction{
		Index: index, ID: id, State: "NATIVE",
		Owner: hex.EncodeToString(fee.Owner), NetPayer: hex.EncodeToString(fee.NetPayer),
		NetUsage: fee.NetUsage + fee.FreeNetUsage, NetFee: fee.NetFee,
		MultiSignFee: fee.MultiSignFee, ActuatorFee: actuatorFee,
		MemoFee: fee.MemoFee, TotalFee: fee.Fee,
		Logs: []replay.ReceiptLog{}, Writes: []actuator.StorageChange{},
	}
	if row.MemoFee > 0 {
		row.MemoPayer = row.Owner // actual debit in Manager, not the bandwidth sponsor
	}
	if vm == nil {
		return row, nil
	}
	row.State = "COMMIT"
	if vm.Reverted {
		row.State = "FAULT"
		if vm.Result == "REVERT" {
			row.State = "REVERT"
		}
	}
	row.Origin, row.ContractAddress = hex.EncodeToString(vm.Origin), hex.EncodeToString(vm.ContractAddress)
	row.Result, row.Return = vm.Result, hex.EncodeToString(vm.Return)
	row.EnergyUsage, row.OriginEnergyUsage = vm.Energy.EnergyUsage, vm.Energy.OriginEnergyUsage
	row.EnergyTotal, row.EnergyPenalty = vm.Energy.EnergyUsageTotal, vm.Energy.EnergyPenaltyTotal
	row.EnergyFee = vm.Energy.EnergyFee
	row.TotalFee, ok = addNonnegativeFee(row.TotalFee, row.EnergyFee)
	if !ok {
		return row, fmt.Errorf("invalid total fee with energy at tx %d (%s): %d + %d", index, id, fee.Fee, row.EnergyFee)
	}
	if vm.StorageChanges == nil {
		return row, fmt.Errorf("missing VM storage observation at %d", index)
	}
	row.Writes = vm.StorageChanges
	for _, log := range vm.Logs {
		if log == nil {
			return row, fmt.Errorf("missing VM log at %d", index)
		}
		addr := log.Address
		if len(addr) == 21 && addr[0] == 0x41 {
			addr = addr[1:] // TransactionInfo logs use a 20-byte VM address
		}
		topics := make([]string, len(log.Topics))
		for i, topic := range log.Topics {
			topics[i] = hex.EncodeToString(topic[:])
		}
		row.Logs = append(row.Logs, replay.ReceiptLog{Address: hex.EncodeToString(addr), Topics: topics, Data: hex.EncodeToString(log.Data)})
	}
	return row, nil
}
