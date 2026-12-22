package node

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"strings"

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
	f, err := replay.LoadScopedContractBlock(path)
	if err != nil {
		return nil, err
	}
	return SignoffContractBlock(f)
}

// SignoffContractBlock runs a contract-block fixture through the real Manager/actuator path.
// Every transaction contributes to the block root. With a nonempty scope only the selected
// transactions execute; preceding transactions are not a substitute for historical state.
func SignoffContractBlock(f *replay.ContractBlockFixture) (*replay.ContractBlockReport, error) {
	if f == nil {
		return nil, fmt.Errorf("node: nil contract block fixture")
	}
	b, err := f.SignedBlock()
	if err != nil {
		return nil, err
	}
	report := &replay.ContractBlockReport{
		BlockNumber:       f.Block.Number,
		BlockID:           f.Block.BlockID,
		BlockTransactions: len(b.Transactions),
	}
	if err := f.Block.Check(b); err != nil {
		return report, err
	}
	report.RootMatched = true
	report.HeaderAdmission, err = f.AuditHeaderAdmission(b)
	if err != nil {
		return report, err
	}
	if f.ParentHeader == nil || f.Block.Number <= 0 || f.ParentHeader.Number != f.Block.Number-1 {
		return report, fmt.Errorf("node: block %d requires its immediate predecessor header", f.Block.Number)
	}
	header, err := f.ParentHeader.CapturedHeader()
	if err != nil {
		return report, err
	}
	root := &core.Block{BlockHeader: header}
	parentID, err := block.ID(root)
	if err != nil {
		return report, err
	}
	if hex.EncodeToString(parentID) != f.ParentHeader.BlockID || !bytes.Equal(parentID, block.ParentHash(b)) {
		return report, fmt.Errorf("node: recomputed parent id %x does not match captured parent %s and child parentHash %s", parentID, f.ParentHeader.BlockID, f.Block.ParentHash)
	}
	checkAnchor := func(name string, number int64, id string) error {
		normalized, err := normalizeID(id)
		if err != nil || number != f.ParentHeader.Number || normalized != f.ParentHeader.BlockID {
			return fmt.Errorf("node: %s anchor (%d, %q) does not match parent (%d, %s)", name, number, id, f.ParentHeader.Number, f.ParentHeader.BlockID)
		}
		return nil
	}
	if f.Scope.CompareEnergy && (f.PreState == nil || f.PreState.BlockID == "" || len(f.PreState.Accounts) == 0 || f.ChainState == nil || len(f.ChainState.Accounts) == 0) {
		return report, fmt.Errorf("node: full energy comparison requires parent-anchored account and resource snapshots")
	}
	if p := f.PreState; p != nil && (p.Number != 0 || p.BlockID != "") {
		if err := checkAnchor("prestate", p.Number, p.BlockID); err != nil {
			return report, err
		}
		report.PreStateAnchorMatched = true
	} else {
		markUnverified(report, "block", "prestate")
	}
	if c := f.ChainState; c != nil {
		if err := checkAnchor("chainstate", c.Number, c.BlockID); err != nil {
			return report, err
		}
	}

	if f.Scope.CompareVMEnergy && f.DynamicEnergy == nil {
		return report, fmt.Errorf("node: VM total/penalty comparison requires a parent-anchored dynamic energy checkpoint")
	}
	if c := f.DynamicEnergy; c != nil {
		if err := checkAnchor("dynamic energy", c.Number, c.BlockID); err != nil {
			return report, err
		}
		if err := c.Validate(); err != nil {
			return report, err
		}
	}

	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	// A mid-chain fixture does not contain the entire account state. Provisioning only fills
	// native transaction prerequisites; VM reads still use the optional historical provider.
	m.EnableReplayProvisioning()
	ps := f.PreState
	if ps == nil {
		ps = &replay.PreState{}
	}
	provider, err := replay.NewMapProvider(ps)
	if err != nil {
		return report, err
	}
	inputs := replay.RecordInputs(provider)
	m.SetStateProvider(inputs)
	if err := m.Start(root); err != nil {
		return report, err
	}
	if f.ChainState != nil {
		if err := m.SeedChainState(f.ChainState); err != nil {
			return report, err
		}
	}
	if c := f.DynamicEnergy; c != nil {
		if err := m.state.Properties.SaveDynamicEnergy(*c.Params); err != nil {
			return report, err
		}
		for key, st := range c.Contracts {
			addr, err := hex.DecodeString(key)
			if err != nil {
				return report, err
			}
			if err := m.state.Contracts.PutEnergyState(addr, st); err != nil {
				return report, err
			}
		}
	}
	selected := make(map[string]bool, len(f.Scope.ContractTxIDs))
	for _, id := range f.Scope.ContractTxIDs {
		normalized, err := normalizeID(id)
		if err != nil {
			return report, fmt.Errorf("node: invalid scoped contract tx id %q: %w", id, err)
		}
		if selected[normalized] {
			return report, fmt.Errorf("node: duplicate scoped contract tx %s", normalized)
		}
		selected[normalized] = true
	}
	if len(selected) > 0 {
		m.SetReplayExecutionFilter(func(tx *core.Transaction) bool {
			return selected[hex.EncodeToString(actuator.TxID(tx))]
		})
	}

	entries, coverage, err := f.ResolvedReceipts()
	if err != nil {
		return report, err
	}
	report.ReceiptOracle = coverage
	// This companion never supplies state to full-checkpoint replay. In a
	// scoped run require the independent bound before treating a first-op
	// fault with missing metering fields as an execution match.
	bound, err := f.HistoricalZeroBudget()
	if err != nil {
		return report, err
	}
	report.BandwidthAudit, _, _, err = f.AuditBandwidth(b)
	if err != nil {
		return report, err
	}
	report.DelegationAudit, err = f.AuditDelegations(b)
	if err != nil {
		return report, err
	}
	oracle := make(map[string]replay.Receipt, len(entries))
	for key, receipt := range entries {
		id, err := normalizeID(key)
		if err != nil {
			return report, fmt.Errorf("node: invalid oracle tx id %q: %w", key, err)
		}
		if _, exists := oracle[id]; exists {
			return report, fmt.Errorf("node: duplicate oracle receipt for %s", id)
		}
		oracle[id] = receipt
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
	report.ParentLinked = true // PushBlock succeeded against the independently hashed parent
	report.StorageReads = inputs.StorageReads()
	if report.PreStateAnchorMatched || f.Scope.RequireKnownStorage {
		for _, read := range report.StorageReads {
			if !read.Provided {
				return report, fmt.Errorf("node: prestate missing required slot %s:%s (see storageReads)", read.Address, read.Slot)
			}
		}
	}

	seen := make(map[string]bool, len(selected))
	for i, tf := range f.Block.Transactions {
		tx := b.Transactions[i]
		id, err := normalizeID(tf.TxID)
		if err != nil {
			return report, fmt.Errorf("node: block %d invalid tx id %q: %w", f.Block.Number, tf.TxID, err)
		}
		computedID := hex.EncodeToString(actuator.TxID(tx))
		if id != computedID {
			return report, fmt.Errorf("node: block %d tx id mismatch: fixture %s computed %s", f.Block.Number, id, computedID)
		}
		if !hasVMContract(tx) {
			continue
		}
		report.ContractTxs++
		if len(selected) > 0 && !selected[id] {
			report.SkippedContractTxIDs = append(report.SkippedContractTxIDs, id)
			continue
		}
		if seen[id] {
			return report, fmt.Errorf("node: repeated contract transaction %s in block", id)
		}
		seen[id] = true
		want, ok := oracle[id]
		if !ok {
			return report, fmt.Errorf("node: missing oracle receipt for contract tx %s", id)
		}
		if f.Scope.CompareEnergy {
			if f.DynamicEnergy != nil && want.EnergyPenaltyTotal == nil {
				return report, fmt.Errorf("node: tx %s missing penalty in active dynamic energy bill", id)
			}
			if f.DynamicEnergy == nil && want.EnergyPenaltyTotal != nil && *want.EnergyPenaltyTotal > 0 {
				return report, fmt.Errorf("node: tx %s billed a dynamic penalty; missing parent dynamic energy checkpoint", id)
			}
		}
		gotList := actual[id]
		if len(gotList) == 0 {
			report.Divergences = append(report.Divergences, replay.ContractDivergence{
				TxID: id, Field: "receipt", Got: "missing", Want: "present",
			})
			continue
		}
		if len(gotList) > 1 {
			return report, fmt.Errorf("node: tx %s has multiple receipts; one oracle cannot sign off all contracts", id)
		}
		before := len(report.Divergences)
		scope := f.Scope
		if bound != nil && bound.TxID == id {
			got := gotList[0]
			message, decodeErr := hex.DecodeString(want.ResMessageHex)
			if decodeErr != nil || want.Result != "OUT_OF_ENERGY" || want.EnergyUsageTotal != 0 || want.EnergyPenaltyTotal != nil || !strings.HasPrefix(string(message), "Not enough energy for 'PUSH1' operation executing: curInvokeEnergyLimit[0],") {
				return report, fmt.Errorf("node: tx %s lacks an independent zero-budget first-op fault", id)
			}
			if got.EnergyLimit != bound.Limit || got.Energy.EnergyUsageTotal != 0 || !got.Reverted || got.FaultPC != 0 || got.FaultOp != 0x60 {
				addDivergence(report, id, "firstFault", fmt.Sprintf("budget=%d used=%d reverted=%t pc=%d op=%02x", got.EnergyLimit, got.Energy.EnergyUsageTotal, got.Reverted, got.FaultPC, got.FaultOp), "budget=0 used=0 reverted=true pc=0 op=60")
			}
			if scope.CompareBaseEnergy {
				// Nothing was measured in the HTTP receipt. Never manufacture zero.
				scope.CompareBaseEnergy = false
				markUnverified(report, id, "baseEnergy")
			}
			report.ZeroBudgetFault = bound
		}
		if err := compareReceipt(report, id, gotList[0], want, scope); err != nil {
			return report, err
		}
		if len(report.Divergences) == before {
			report.Matched++
		}
		report.Checked++
	}
	if len(seen) == 0 {
		return report, fmt.Errorf("node: no in-scope contract transactions in block %d", f.Block.Number)
	}
	if len(selected) > 0 && report.Checked != len(selected) {
		return report, fmt.Errorf("node: checked %d of %d scoped contract transactions in block %d", report.Checked, len(selected), f.Block.Number)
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
	want replay.Receipt, scope replay.ContractBlockScope) error {
	if want.Result == "" {
		return fmt.Errorf("node: tx %s missing oracle result", id)
	} else if got.Result != want.Result {
		addDivergence(report, id, "result", got.Result, want.Result)
	}
	if !scope.CompareReturn {
		markUnverified(report, id, "return")
	} else if len(want.ContractResult) != 1 {
		return fmt.Errorf("node: tx %s requires exactly one oracle return", id)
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
		return fmt.Errorf("node: tx %s missing oracle logs (use an empty list for no logs)", id)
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
			return fmt.Errorf("node: tx %s missing oracle storage writes", id)
		} else if !equalStorage(got.StorageWrites, want.StorageWrites) {
			addDivergence(report, id, "storageWrites", fmt.Sprintf("%v", got.StorageWrites), fmt.Sprintf("%v", want.StorageWrites))
		}
	} else {
		markUnverified(report, id, "storage")
	}
	if scope.CompareBaseEnergy {
		wantBase, err := want.BaseEnergy()
		if err != nil {
			return fmt.Errorf("node: tx %s base energy: %w", id, err)
		}
		report.BaseEnergyChecks = append(report.BaseEnergyChecks, replay.BaseEnergyCheck{
			TxID: id, VM: got.BaseEnergy, ReceiptTotal: want.EnergyUsageTotal, ReceiptPenalty: *want.EnergyPenaltyTotal,
		})
		if got.BaseEnergy != wantBase {
			addDivergence(report, id, "baseEnergy", fmt.Sprint(got.BaseEnergy), fmt.Sprint(wantBase))
		}
	}
	if scope.CompareVMEnergy || (scope.CompareEnergy && want.EnergyPenaltyTotal != nil) {
		if _, err := want.BaseEnergy(); err != nil {
			return fmt.Errorf("node: tx %s: %w", id, err)
		}
		gotTotal, gotPenalty := got.Energy.EnergyUsageTotal, got.Energy.EnergyPenaltyTotal
		report.VMEnergyChecks = append(report.VMEnergyChecks, replay.VMEnergyCheck{TxID: id, Total: gotTotal, Penalty: gotPenalty, ReceiptTotal: want.EnergyUsageTotal, ReceiptPenalty: *want.EnergyPenaltyTotal})
		if gotPenalty != *want.EnergyPenaltyTotal {
			addDivergence(report, id, "energyPenaltyTotal", fmt.Sprint(gotPenalty), fmt.Sprint(*want.EnergyPenaltyTotal))
		}
		if !scope.CompareEnergy && gotTotal != want.EnergyUsageTotal {
			addDivergence(report, id, "energyUsageTotal", fmt.Sprint(gotTotal), fmt.Sprint(want.EnergyUsageTotal))
		}
	}
	if scope.CompareEnergy {
		if want.EnergyUsageTotal == 0 && want.EnergyPenaltyTotal == nil {
			return fmt.Errorf("node: tx %s missing explicit energy evidence", id)
		}
		compareEnergy(report, id, got, want)
	} else {
		markUnverified(report, id, "energy")
	}
	return nil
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
			if expected, exists := other[slot]; !exists || normalizeHex(value) != normalizeHex(expected) {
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
