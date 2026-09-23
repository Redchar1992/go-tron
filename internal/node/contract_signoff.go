package node

import (
	"bytes"
	"encoding/hex"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// SignoffContractBlockFile loads and replays one captured mainnet contract block. It is the
// first verifiable M3.5 milestone: block bytes/roots are checked before execution, selected
// VM receipt fields are compared to the on-chain transaction-info oracle, and deferred fields
// are reported explicitly instead of being treated as a pass.
func SignoffContractBlockFile(path string) (*replay.ContractBlockReport, error) {
	f, err := replay.LoadContractBlock(path)
	if err != nil {
		return nil, err
	}
	return SignoffContractBlock(f)
}

// SignoffContractBlock runs a contract-block fixture through the real Manager/actuator path.
// The fixture's complete transaction list is always replayed; Scope.ContractTxIDs narrows the
// receipt assertions to transactions for which historical state was captured.
func SignoffContractBlock(f *replay.ContractBlockFixture) (*replay.ContractBlockReport, error) {
	if f == nil {
		return nil, fmt.Errorf("node: nil contract block fixture")
	}
	b, err := f.Block.Build()
	if err != nil {
		return nil, err
	}
	report := &replay.ContractBlockReport{
		BlockNumber: f.Block.Number,
		BlockID:     f.Block.BlockID,
	}
	if err := f.Block.Check(b); err != nil {
		return report, err
	}
	report.RootMatched = true
	if f.PreState != nil && f.PreState.Number != 0 && f.PreState.Number != f.Block.Number-1 {
		return report, fmt.Errorf("node: prestate height %d does not match block parent %d", f.PreState.Number, f.Block.Number-1)
	}
	if f.ChainState != nil && f.ChainState.Number != 0 && f.ChainState.Number != f.Block.Number-1 {
		return report, fmt.Errorf("node: chainstate height %d does not match block parent %d", f.ChainState.Number, f.Block.Number-1)
	}

	parent, err := hex.DecodeString(f.Block.ParentHash)
	if err != nil || len(parent) != block.HashLen {
		return report, fmt.Errorf("node: block %d invalid parent hash %q", f.Block.Number, f.Block.ParentHash)
	}
	// A synthetic snapshot carries the target block's predecessor timestamp, while StartAt
	// uses the captured parent id as its trusted identity.  No unverified parent header bytes
	// are invented and the first PushBlock still validates the target block in full.
	root := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number:         f.Block.Number - 1,
		Timestamp:      f.Block.Timestamp - 3_000,
		WitnessAddress: mustDecodeHex(f.Block.WitnessAddress),
		Version:        f.Block.Version,
	}}}

	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	// A mid-chain fixture does not contain the entire account state. Provisioning only fills
	// native transaction prerequisites; VM reads still use the optional historical provider.
	m.EnableReplayProvisioning()
	if f.PreState != nil {
		provider, err := replay.NewMapProvider(f.PreState)
		if err != nil {
			return report, err
		}
		m.SetStateProvider(provider)
	}
	if err := m.StartAt(root, parent); err != nil {
		return report, err
	}
	if f.ChainState != nil {
		if err := m.SeedChainState(f.ChainState); err != nil {
			return report, err
		}
	}
	selected := make(map[string]bool, len(f.Scope.ContractTxIDs))
	for _, id := range f.Scope.ContractTxIDs {
		normalized, err := normalizeID(id)
		if err != nil {
			return report, fmt.Errorf("node: invalid scoped contract tx id %q: %w", id, err)
		}
		selected[normalized] = true
	}
	if len(selected) > 0 {
		m.SetReplayExecutionFilter(func(tx *core.Transaction) bool {
			return selected[hex.EncodeToString(actuator.TxID(tx))]
		})
	}

	actual := make(map[string][]*actuator.Receipt)
	m.SetReceiptSink(func(_ int64, receipts []*actuator.Receipt) {
		for _, receipt := range receipts {
			if receipt == nil {
				continue
			}
			id := hex.EncodeToString(receipt.TxID)
			actual[id] = append(actual[id], receipt)
		}
	})
	if err := m.PushBlock(b); err != nil {
		return report, fmt.Errorf("node: replay contract block %d: %w", f.Block.Number, err)
	}
	report.ParentLinked = bytes.Equal(block.ParentHash(b), parent)

	for _, tf := range f.Block.Transactions {
		tx, err := tf.BuildTx()
		if err != nil {
			return report, err
		}
		if !hasVMContract(tx) {
			continue
		}
		report.ContractTxs++
		id, err := normalizeID(tf.TxID)
		if err != nil {
			return report, fmt.Errorf("node: block %d invalid tx id %q: %w", f.Block.Number, tf.TxID, err)
		}
		computedID := hex.EncodeToString(actuator.TxID(tx))
		if id != computedID {
			return report, fmt.Errorf("node: block %d tx id mismatch: fixture %s computed %s", f.Block.Number, id, computedID)
		}
		if len(selected) > 0 && !selected[id] {
			continue
		}
		want, ok := receiptForID(f.Receipts, id)
		if !ok {
			report.Unverified++
			report.UnverifiedFields = appendUnique(report.UnverifiedFields, id+":receipt")
			continue
		}
		gotList := actual[id]
		if len(gotList) == 0 {
			report.Divergences = append(report.Divergences, replay.ContractDivergence{
				TxID: id, Field: "receipt", Got: "missing", Want: "present",
			})
			continue
		}
		// A TRON transaction normally has one contract. Compare the first VM receipt for
		// the common case; additional receipts are currently represented as unverified so
		// a multi-contract transaction cannot be silently accepted.
		if len(gotList) > 1 {
			report.Unverified++
			report.UnverifiedFields = appendUnique(report.UnverifiedFields, id+":multiple-contracts")
		}
		before := len(report.Divergences)
		compareReceipt(report, id, gotList[0], want, f.Scope)
		if len(report.Divergences) == before {
			report.Matched++
		}
		report.Checked++
	}
	if len(selected) > 0 && report.Checked == 0 {
		return report, fmt.Errorf("node: scoped contract txs were not found in block %d", f.Block.Number)
	}
	return report, nil
}

func normalizeID(id string) (string, error) {
	id = replayIDHex(id)
	if len(id) != 64 {
		return "", fmt.Errorf("want 32-byte hex, got %d characters", len(id))
	}
	b, err := hex.DecodeString(id)
	if err != nil {
		return "", err
	}
	return replay.HexBytes(b), nil
}

func replayIDHex(id string) string {
	if len(id) >= 2 && (id[:2] == "0x" || id[:2] == "0X") {
		return id[2:]
	}
	return id
}

func mustDecodeHex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}

func receiptForID(receipts map[string]replay.Receipt, id string) (replay.Receipt, bool) {
	for key, receipt := range receipts {
		normalized, err := normalizeID(key)
		if err == nil && normalized == id {
			return receipt, true
		}
	}
	return replay.Receipt{}, false
}

func hasVMContract(tx *core.Transaction) bool {
	for _, c := range tx.GetRawData().GetContract() {
		if c.GetType() == core.Transaction_Contract_CreateSmartContract ||
			c.GetType() == core.Transaction_Contract_TriggerSmartContract {
			return true
		}
	}
	return false
}

func compareReceipt(report *replay.ContractBlockReport, id string, got *actuator.Receipt,
	want replay.Receipt, scope replay.ContractBlockScope) {
	if want.Result == "" {
		markUnverified(report, id, "result")
	} else if got.Result != want.Result {
		addDivergence(report, id, "result", got.Result, want.Result)
	}
	if !scope.CompareReturn {
		markUnverified(report, id, "return")
	} else if len(want.ContractResult) == 0 {
		markUnverified(report, id, "return")
	} else {
		gotReturn := normalizeHex(hex.EncodeToString(got.Return))
		wantReturn := normalizeHex(want.ContractResult[0])
		if gotReturn != wantReturn {
			addDivergence(report, id, "return", gotReturn, wantReturn)
		}
	}
	if want.ContractAddress != "" {
		gotAddress := hex.EncodeToString(got.ContractAddress)
		if normalizeAddress(gotAddress) != normalizeAddress(want.ContractAddress) {
			addDivergence(report, id, "contractAddress", normalizeAddress(gotAddress), normalizeAddress(want.ContractAddress))
		}
	}
	if !scope.CompareLogs {
		markUnverified(report, id, "logs")
	} else if want.Logs == nil {
		markUnverified(report, id, "logs")
	} else {
		gotLogs := make([]replay.ReceiptLog, 0, len(got.Logs))
		for _, log := range got.Logs {
			if log == nil {
				continue
			}
			topics := make([]string, len(log.Topics))
			for i, topic := range log.Topics {
				topics[i] = hex.EncodeToString(topic[:])
			}
			gotLogs = append(gotLogs, replay.ReceiptLog{
				Address: hex.EncodeToString(log.Address), Topics: topics,
				Data: hex.EncodeToString(log.Data),
			})
		}
		if !equalLogs(gotLogs, want.Logs) {
			addDivergence(report, id, "logs", fmt.Sprintf("%v", gotLogs), fmt.Sprintf("%v", want.Logs))
		}
	}
	if scope.CompareStorage {
		if want.StorageWrites == nil {
			report.Unverified++
			report.UnverifiedFields = appendUnique(report.UnverifiedFields, id+":storage")
		} else if !equalStorage(got.StorageWrites, want.StorageWrites) {
			addDivergence(report, id, "storageWrites", fmt.Sprintf("%v", got.StorageWrites), fmt.Sprintf("%v", want.StorageWrites))
		}
	} else {
		markUnverified(report, id, "storage")
	}
	if scope.CompareEnergy {
		if want.EnergyUsageTotal == 0 {
			report.Unverified++
			report.UnverifiedFields = appendUnique(report.UnverifiedFields, id+":energy")
		} else {
			compareEnergy(report, id, got, want)
		}
	} else {
		markUnverified(report, id, "energy")
	}
}

func compareEnergy(report *replay.ContractBlockReport, id string, got *actuator.Receipt, want replay.Receipt) {
	fields := []struct {
		name string
		got  int64
		want int64
	}{
		{"energyUsage", got.Energy.EnergyUsage, want.EnergyUsage},
		{"energyFee", got.Energy.EnergyFee, want.EnergyFee},
		{"originEnergyUsage", got.Energy.OriginEnergyUsage, want.OriginEnergyUsage},
		{"energyUsageTotal", got.Energy.EnergyUsageTotal, want.EnergyUsageTotal},
	}
	for _, field := range fields {
		if field.got != field.want {
			addDivergence(report, id, field.name, fmt.Sprintf("%d", field.got), fmt.Sprintf("%d", field.want))
		}
	}
}

func addDivergence(report *replay.ContractBlockReport, id, field, got, want string) {
	report.Divergences = append(report.Divergences, replay.ContractDivergence{TxID: id, Field: field, Got: got, Want: want})
}

func markUnverified(report *replay.ContractBlockReport, id, field string) {
	report.Unverified++
	report.UnverifiedFields = appendUnique(report.UnverifiedFields, id+":"+field)
}

func equalLogs(a, b []replay.ReceiptLog) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if normalizeAddress(a[i].Address) != normalizeAddress(b[i].Address) || normalizeHex(a[i].Data) != normalizeHex(b[i].Data) || len(a[i].Topics) != len(b[i].Topics) {
			return false
		}
		for j := range a[i].Topics {
			if normalizeHex(a[i].Topics[j]) != normalizeHex(b[i].Topics[j]) {
				return false
			}
		}
	}
	return true
}

// normalizeAddress accepts both TRON's 21-byte 0x41 form and the JSON-RPC 20-byte EVM
// form used by TransactionInfo.Log. They denote the same contract address on mainnet.
func normalizeAddress(value string) string {
	value = normalizeHex(value)
	if len(value) == 40 {
		return "41" + value
	}
	return value
}

func equalStorage(a, b map[string]map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for addr, slots := range a {
		other, ok := b[addr]
		if !ok || len(slots) != len(other) {
			return false
		}
		for slot, value := range slots {
			if normalizeHex(value) != normalizeHex(other[slot]) {
				return false
			}
		}
	}
	return true
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func normalizeHex(value string) string {
	if len(value) >= 2 && (value[:2] == "0x" || value[:2] == "0X") {
		value = value[2:]
	}
	return value
}
