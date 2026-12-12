package vmoracle

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/node"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

type sweepMeasurement struct {
	Index int          `json:"index"`
	TxID  string       `json:"txID"`
	Paid  meterReading `json:"vmMeter"`
	To    string       `json:"recipientWord"`
}

func TestMainnetContractBlockSweepExecution(t *testing.T) { checkSweeps(t, nil, "") }

// Model the observed grant by itself. The density and residual usage are
// scenario parameters, never serialized as a historical resource snapshot.
func (b sweepBatch) world(t *testing.T, factor, rate int64) World {
	t.Helper()
	f := b.fixture
	w, _, err := signedContractBlockWorld(f, b.calls[0].tx.TxID)
	if err != nil || f.ChainState != nil || f.DynamicEnergy != nil {
		t.Fatal("not a scoped input", err)
	}
	for k, v := range b.words {
		if _, present := w.Accounts[historicalUSDT].Storage[k]; present {
			t.Fatal("overlapping modeled storage")
		}
		w.Accounts[historicalUSDT].Storage[k] = v
	}
	meterWorld(&w, historicalUSDT, factor)
	w.Block.ResourceParentTimestamp = &f.ParentHeader.Timestamp
	w.DynamicProps = DynamicProps{TotalEnergyWeight: 20_000_000_000, TotalEnergyCurrentLimit: rate * 10_000_000_000, SupportUnfreezeDelay: true, EnergyFee: 100}
	for _, c := range b.calls {
		if _, present := w.Accounts[c.tx.Owner]; present {
			t.Fatal("unexpected native resources for payer")
		}
		w.Accounts[c.tx.Owner] = Account{AcquiredDelegatedV2Energy: sweepPrincipal}
	}
	return w
}

// No receipt or chain energy argument. In particular, read the recipient
// from this world's preceding write, not the expected poststate.
func sweepExecution(t *testing.T, w World, tx Tx) Execution {
	t.Helper()
	who, err := hex.DecodeString(tx.Owner)
	if err != nil {
		t.Fatal(err)
	}
	a, err := address.FromBytes(who)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	got, err := executeObserved(w, tx, func(depth, pc int, op tvm.OpCode, _ uint64) {
		if depth != 0 || !pureApprovalOp(op) {
			t.Fatalf("external or budget-sensitive opcode %x at %d", byte(op), pc)
		}
	}, func(addr []byte, key [32]byte) {
		k := hex.EncodeToString(key[:])
		_, ok := w.Accounts[tx.Contract].Storage[k]
		if hex.EncodeToString(addr) != tx.Contract || !ok {
			t.Fatalf("unprovided storage read %x/%s", addr, k)
		}
		seen[k] = true
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{blacklistSlot(a), sweepSlot(sweepRecipient), sweepSlot(tx.Owner)} {
		if !seen[k] {
			t.Fatal("unexercised sweep input", k)
		}
	}
	return got
}

func sweepJVM(t *testing.T, java *OracleClient, w World, tx Tx, goResult Execution) Execution {
	t.Helper()
	ref, err := java.Execute(w, tx)
	if err != nil {
		t.Fatal(err)
	}
	if diffs := Diff(goResult, ref); len(diffs) != 0 {
		t.Fatalf("sweep %s JVM differences: %+v", tx.TxID, diffs)
	}
	return ref
}

func (b sweepBatch) run(t *testing.T, java *OracleClient, factor, rate int64, stocks map[string]Account) []sweepMeasurement {
	t.Helper()
	gw := b.world(t, factor, rate)
	var jw World
	if java != nil {
		jw = b.world(t, factor, rate)
	}
	dest := sweepSlot(sweepRecipient)
	running, ok := new(big.Int).SetString(b.words[dest], 16)
	if !ok || running.Sign() <= 0 {
		t.Fatal("no prior shared balance")
	}
	var out []sweepMeasurement
	for _, c := range b.calls {
		tx := c.tx
		key := sweepSlot(tx.Owner)
		amount, ok := new(big.Int).SetString(tx.Data[72:], 16)
		if !ok || tx.Data[72:] != b.words[key] {
			t.Fatalf("not the complete independently reconstructed balance at %d", c.index)
		}
		running.Add(running, amount)
		recipient := fmt.Sprintf("%064x", running)
		words := map[string]string{key: word256(0), dest: recipient}
		want := LogEntry{Address: tx.Contract, Topics: []string{eventTopic("Transfer(address,address,uint256)"), fmt.Sprintf("%064s", tx.Owner[2:]), tx.Data[8:72]}, Data: tx.Data[72:]}
		limit := sweepPrincipal / 1_000_000 * rate / 2
		if stocks != nil {
			a, ok := stocks[tx.Owner]
			if !ok || a.AcquiredDelegatedV2Energy != sweepPrincipal {
				t.Fatal("missing recovered payer")
			}
			gw.Accounts[tx.Owner] = a
			if java != nil {
				jw.Accounts[tx.Owner] = a
			}
			window := resource.UsageWindow{Usage: a.EnergyUsage, LastSlot: a.LatestConsumeSlot, RawSize: a.EnergyWindowSize, Optimized: a.EnergyWindowOptimized}
			limit = (sweepPrincipal+a.FrozenV2Energy)/1_000_000*rate/2 - window.Recovered(b.fixture.ParentHeader.Timestamp/3000, resource.WindowPolicy{Stake2: true, Scaled: true})
		}
		result := sweepExecution(t, gw, tx)
		var diff []Divergence
		diffLogs(&diff, result.Logs, []LogEntry{want})
		// The deployed transfer returns a zero word (also #86495203/37), unlike approve.
		if result.Result != "SUCCESS" || result.Return != word256(0) || result.EnergyUsed <= 0 || result.EnergyUsed > b.capacity ||
			result.EnergyLimit != limit || result.CallerEnergyUsage != result.EnergyUsed || result.EnergyFee != 0 || result.OriginEnergyUsage != 0 ||
			len(diff) != 0 || len(result.StorageWrites) != 1 || !maps.Equal(result.StorageWrites[tx.Contract], words) {
			t.Fatalf("sweep #%d: result=%s limit=%d total=%d stake=%d fee=%d return=%s logs=%v writes=%v", c.index, result.Result, result.EnergyLimit, result.EnergyUsed, result.CallerEnergyUsage, result.EnergyFee, result.Return, diff, result.StorageWrites)
		}
		if java != nil {
			ref := sweepJVM(t, java, jw, tx, result)
			advanceMeterWorld(t, &jw, tx, ref)
		}
		advanceMeterWorld(t, &gw, tx, result)
		out = append(out, sweepMeasurement{c.index, tx.TxID, reading(result.EnergyUsed, result.EnergyPenaltyTotal), recipient})
	}
	return out
}

// Vary residual usage one unit on either side of the required VM budget.
// The failed path must not leave the sender clear or the shared credit.
func (b sweepBatch) boundary(t *testing.T, java *OracleClient, factor, need int64) {
	t.Helper()
	tx := b.calls[0].tx
	for _, delta := range []int64{-1, 0, 1} {
		w := b.world(t, factor, 19)
		a := w.Accounts[tx.Owner]
		a.LatestConsumeSlot = resource.HeadSlot(b.fixture.ParentHeader.Timestamp, 0)
		a.EnergyUsage = b.capacity - need - delta
		w.Accounts[tx.Owner] = a
		result, err := Execute(w, tx)
		if err != nil || result.EnergyLimit != need+delta {
			t.Fatalf("usage bound %d: got limit %d, err %v", a.EnergyUsage, result.EnergyLimit, err)
		}
		if delta < 0 {
			if result.Result != "OUT_OF_ENERGY" || result.EnergyUsed != need-1 || len(result.Logs) != 0 || result.Return != "" || storageSlotCount(result.StorageWrites) != 0 {
				t.Fatalf("shortfall not rolled back: %+v", result)
			}
		} else if result.Result != "SUCCESS" || result.EnergyUsed != need || storageSlotCount(result.StorageWrites) != 2 || result.Return != word256(0) {
			t.Fatalf("wrong exact/above outcome: %+v", result)
		}
		if java != nil {
			sweepJVM(t, java, w, tx, result)
		}
		t.Logf("modeled residual %d: limit %d, %s, %d committed writes", a.EnergyUsage, result.EnergyLimit, result.Result, storageSlotCount(result.StorageWrites))
	}
}

// Exercise the actual advancing Manager, including the original 72 calls,
// on an in-memory copy only. The unanchored report must remain unanchored.
func (b sweepBatch) modeledManager(t *testing.T, factor int64) replay.ContractBlockFixture {
	t.Helper()
	f := *b.fixture
	p := *f.PreState
	p.Accounts = maps.Clone(p.Accounts)
	token := p.Accounts[historicalUSDT]
	token.Storage = maps.Clone(token.Storage)
	maps.Copy(token.Storage, b.words)
	p.Accounts[historicalUSDT] = token
	f.PreState = &p
	cs := &replay.ChainState{Number: f.ParentHeader.Number, BlockID: f.ParentHeader.BlockID, Accounts: map[string]replay.AccountResource{},
		DynamicProps: replay.DynamicProps{TotalEnergyWeight: 20_000_000_000, TotalEnergyCurrentLimit: 190_000_000_000, EnergyFee: 100, UnfreezeDelayDays: 14}}
	selected := map[string]bool{}
	for _, id := range f.Scope.ContractTxIDs {
		selected[id] = true
	}
	for _, c := range b.calls {
		cs.Accounts[c.tx.Owner] = replay.AccountResource{AcquiredDelegatedV2Energy: sweepPrincipal}
		selected[c.tx.TxID] = true
	}
	f.ChainState = cs
	f.DynamicEnergy = &replay.DynamicEnergyCheckpoint{Number: cs.Number, BlockID: cs.BlockID, Params: &resource.DynamicEnergyParams{CurrentCycle: 1},
		Contracts: map[string]resource.ContractEnergyState{historicalUSDT: {UpdateCycle: 1, EnergyFactor: factor}}}
	f.Scope.ContractTxIDs = nil
	for _, tf := range f.Block.Transactions {
		if selected[tf.TxID] {
			f.Scope.ContractTxIDs = append(f.Scope.ContractTxIDs, tf.TxID)
		}
	}
	return f
}

func TestJavaOracleMainnetContractBlockSweeps(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron")
	}
	java, err := NewOracleClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer java.Close()
	requireMainnetReference(t, java)
	checkSweeps(t, java, mainnetOracleRevision)
}

func checkSweeps(t *testing.T, java *OracleClient, revision string) {
	t.Helper()
	checkContractHistory(t, nil)
	b := verifiedSweepBatch(t)
	f := b.fixture
	var controls meteringWitness
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "test/differential/testdata/contract_block_metering.json"))
	if err != nil || json.Unmarshal(raw, &controls) != nil {
		t.Fatal("missing independent calibration")
	}
	ids := slices.Clone(f.Scope.ContractTxIDs)
	for _, c := range b.calls {
		ids = append(ids, c.tx.TxID)
	}
	factor, _ := calibrateControls(t, f.Block, f.PreState, ids, controls)
	first := b.run(t, java, factor, 19, nil)
	second := b.run(t, java, factor, 20, nil)
	if len(first) != 62 || !slices.Equal(first, second) {
		t.Fatal("budget changed sweep result")
	}
	b.boundary(t, java, factor, first[0].Paid.Total)
	recovery := b.recovery(t, java, factor, first)
	// Only now compare the complete held-out results and strict checkpoint
	// write requirements. Hashing the corpus does not supply execution inputs.
	vm, _, _, err := f.CheckpointOracles()
	if err != nil {
		t.Fatal(err)
	}
	dest := sweepSlot(sweepRecipient)
	for i, row := range first {
		tx := b.calls[i].tx
		ref := vm[row.TxID]
		wants := map[string]string{dest: row.To, sweepSlot(tx.Owner): word256(0)}
		if ref.Result != "SUCCESS" || !slices.Equal(ref.ContractResult, []string{word256(0)}) || len(ref.Logs) != 1 || ref.Logs[0].Address != tx.Contract[2:] ||
			!slices.Equal(ref.Logs[0].Topics, []string{eventTopic("Transfer(address,address,uint256)"), fmt.Sprintf("%064s", tx.Owner[2:]), tx.Data[8:72]}) ||
			ref.Logs[0].Data != tx.Data[72:] || ref.EnergyPenaltyTotal == nil || row.Paid != reading(ref.EnergyUsageTotal, *ref.EnergyPenaltyTotal) ||
			len(ref.StorageWrites) != 1 || !maps.Equal(ref.StorageWrites[tx.Contract], wants) {
			t.Fatalf("held-out receipt or independent write mismatch at %d", row.Index)
		}
	}
	experiment := b.modeledManager(t, factor)
	r, err := node.SignoffContractBlock(&experiment)
	if err != nil {
		t.Fatal(err)
	}
	if r.Checked != 134 || r.Matched != 134 || len(r.Divergences) != 0 || len(r.StorageReads) != 246 || r.PreStateAnchorMatched || len(r.SkippedContractTxIDs) != 74 || r.Unverified != 136 {
		t.Fatalf("conditional Manager: %d/%d, reads %d, unverified %d, first differences %+v", r.Matched, r.Checked, len(r.StorageReads), r.Unverified, r.Divergences[:min(len(r.Divergences), 2)])
	}
	// The failed transfer has no measured total. Require independent VM
	// total and penalty matches for every success, without silently treating
	// that missing field as zero or changing the reported 134-call experiment.
	metered := experiment
	fault, err := f.HistoricalZeroBudget()
	if err != nil || fault == nil {
		t.Fatal("missing zero-budget reference")
	}
	metered.Scope.ContractTxIDs = slices.DeleteFunc(slices.Clone(experiment.Scope.ContractTxIDs), func(id string) bool { return id == fault.TxID })
	metered.Scope.CompareVMEnergy = true
	m, err := node.SignoffContractBlock(&metered)
	if err != nil || m.Matched != 133 || len(m.VMEnergyChecks) != 133 || len(m.Divergences) != 0 {
		t.Fatalf("conditional Manager metering failed: %v", err)
	}
	if f.ChainState != nil || f.DynamicEnergy != nil || len(f.Scope.ContractTxIDs) != 72 || len(f.PreState.Accounts[historicalUSDT].Storage) != 121 {
		t.Fatal("ordinary scope mutated by experiment")
	}
	if path := os.Getenv("GOTRON_SWEEP_REPORT"); java != nil && path != "" {
		report := map[string]any{"blockID": f.Block.BlockID, "javaTronRevision": revision, "conditional": true, "fullBlockSignedOff": false,
			"priorRecovery": recovery, "ordinaryScope": 72, "controlIndex": sweepControl, "grantHeight": f.Block.Number - 7, "grantSun": sweepPrincipal,
			"grossFloor": b.capacity, "factorBasisPoints": factor, "modeledLimits": []int64{b.capacity, 75930}, "vmMatches": first, "modeledManager": r, "modeledMetering": m.VMEnergyChecks,
			"notVerified": []string{"historical blacklist storage and remaining quota", "historical resource parameters, recovery and fee split", "independent native parent and child"}}
		if err := writeMeteringReport(path, report); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("conditional only: 62 ordered sweeps; 124 writes; %d/%d modeled Manager, %d reads; ordinary scope stays 72/208; JVM=%t", r.Matched, r.Checked, len(r.StorageReads), java != nil)
}
