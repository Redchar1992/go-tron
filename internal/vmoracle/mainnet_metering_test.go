package vmoracle

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

type controlTransfer struct {
	Block, Timestamp, Amount int64
	TxID, From, To           string
}
type meteringControl struct {
	Index                                        int
	TxID, Sender, Receiver, Result               string
	Amount, EnergyUsageTotal, EnergyPenaltyTotal int64
	History                                      struct {
		Method                      string
		Start, End, Limit, CloseDay int64
		EmptyNextPage               string
		NextPageCount               *int
		Closing                     *int64
		Events                      []controlTransfer
	}
}
type meteringWitness struct {
	BlockNumber    int64
	BlockID, Token string
	Controls       []meteringControl
}
type opcodePrice struct {
	depth, pc int
	op        tvm.OpCode
	base      uint64
}
type meteringCase struct {
	world          World
	tx             Tx
	total, penalty int64
	event          LogEntry
}

type meterReading struct {
	Base    int64 `json:"base"`
	Penalty int64 `json:"penalty"`
	Total   int64 `json:"total"`
}

func reading(total, penalty int64) meterReading { return meterReading{total - penalty, penalty, total} }

type measuredTransfer struct {
	TxID         string        `json:"txID"`
	Role         string        `json:"role"`
	Chain        meterReading  `json:"chain"`
	Go           meterReading  `json:"goTVM"`
	Java         meterReading  `json:"javaTVM"`
	Actuator     *meterReading `json:"goActuator,omitempty"`
	MultiSignFee int64         `json:"modeledMultiSignFeeSun,omitempty"`
	LiquidBefore *int64        `json:"modeledLiquidBeforeSun,omitempty"`
	LiquidAfter  *int64        `json:"modeledLiquidAfterSun,omitempty"`
	LiquidBudget *int64        `json:"liquidOnlyBudgetAfterMaxBandwidth,omitempty"`
}

func TestMainnetContractBlockMetering(t *testing.T) { checkMainnetMetering(t, nil, "") }

func TestJavaOracleMainnetContractBlockMetering(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron")
	}
	client, err := NewOracleClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	requireMainnetReference(t, client)
	checkMainnetMetering(t, client, mainnetOracleRevision)
}

func checkMainnetMetering(t *testing.T, java *OracleClient, revision string) {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test", "differential", "testdata")
	f, err := replay.LoadContractBlock(filepath.Join(dir, "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "contract_block_metering.json"))
	if err != nil {
		t.Fatal(err)
	}
	var proof meteringWitness
	if err := json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	if f.PreState == nil || len(f.Scope.ContractTxIDs) == 0 {
		t.Fatal("missing holdout input")
	}

	// Calibration receives neither holdout receipts nor historical resource bills.
	bound, e := f.HistoricalZeroBudget()
	if e != nil || bound == nil || !slices.Contains(f.Scope.ContractTxIDs, bound.TxID) {
		t.Fatalf("missing separately verified fault: %v", e)
	}
	// Failed transactions have no measured base/penalty. The original-JVM
	// fault suite compares the first PC/op and complete exception separately.
	successIDs := slices.DeleteFunc(slices.Clone(f.Scope.ContractTxIDs), func(id string) bool { return id == bound.TxID })
	factor, controls := calibrateControls(t, f.Block, f.PreState, f.Scope.ContractTxIDs, proof)
	receipts, _, err := f.ResolvedReceipts()
	if err != nil {
		t.Fatal(err)
	}
	liquid := verifiedLiquidTransfers(t, f)
	var measurements []measuredTransfer
	for _, c := range controls {
		oracle := receipts[c.tx.TxID]
		if oracle.Result != "SUCCESS" || oracle.EnergyPenaltyTotal == nil || oracle.EnergyUsageTotal != c.total || *oracle.EnergyPenaltyTotal != c.penalty {
			t.Fatal("control capture contradicts complete receipt archive")
		}
		meterWorld(&c.world, c.tx.Contract, factor)
		_, _, row := measureTransfer(t, java, c.world, c.world, c, "control")
		measurements = append(measurements, row)
	}

	// Each engine owns its own evolving state. The actuator uses a single real
	// DB; the two independent VM worlds carry only this cohort's local effects.
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Properties.SaveDynamicEnergy(resource.DynamicEnergyParams{CurrentCycle: 1}); err != nil {
		t.Fatal(err)
	}
	provider, err := replay.NewMapProvider(f.PreState)
	if err != nil {
		t.Fatal(err)
	}
	witness, err := hex.DecodeString(f.Block.WitnessAddress)
	if err != nil {
		t.Fatal(err)
	}
	ctx := actuator.BlockContext{Number: f.Block.Number, Timestamp: f.Block.Timestamp, Version: f.Block.Version, Provider: provider, Witness: witness}
	var gw, jw World
	var count int
	for index, tf := range f.Block.Transactions {
		if !slices.Contains(successIDs, tf.TxID) {
			continue
		}
		w, tx, r, err := contractBlockOracleInputFor(f, tf.TxID)
		if err != nil {
			t.Fatal(err)
		}
		if successIDs[count] != tx.TxID || tx.CallValue != 0 || tx.Contract != historicalUSDT || len(tx.Data) != 136 || r.Result != "SUCCESS" || r.EnergyPenaltyTotal == nil || len(r.Logs) != 1 || len(r.Logs[0].Topics) != 3 || len(r.ContractResult) != 1 {
			t.Fatalf("missing or out-of-order cohort evidence at %d", index)
		}
		writes, signature := 2, "Transfer(address,address,uint256)"
		switch tx.Data[:8] {
		case "a9059cbb":
		case "095ea7b3":
			writes, signature = 1, "Approval(address,address,uint256)"
		default:
			t.Fatalf("unknown held-out method at %d", index)
		}
		if storageSlotCount(r.StorageWrites) != writes || r.Logs[0].Topics[0] != hex.EncodeToString(crypto.Keccak256([]byte(signature))) {
			t.Fatalf("wrong write count or event for %s at %d", signature, index)
		}
		contract, err := hex.DecodeString(tx.Contract)
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			gw = w
			jw, _, _, err = contractBlockOracleInputFor(f, tf.TxID)
			if err != nil {
				t.Fatal(err)
			}
			meterWorld(&gw, tx.Contract, factor)
			meterWorld(&jw, tx.Contract, factor)
			if err := st.Contracts.PutEnergyState(contract, gw.ContractEnergy[tx.Contract]); err != nil {
				t.Fatal(err)
			}
		}
		count++
		event := r.Logs[0]
		c := meteringCase{tx: tx, total: r.EnergyUsageTotal, penalty: *r.EnergyPenaltyTotal, event: LogEntry{Address: "41" + event.Address, Topics: event.Topics, Data: event.Data}}
		plan, tracked := liquid[tx.TxID]
		var before, vmBalance, units int64
		if tracked {
			before = gw.Accounts[plan.owner].Balance
			vmBalance, units, err = plan.beforeVM(before)
			if err != nil || tx.Owner != plan.owner || tx.FeeLimit != plan.cap {
				t.Fatalf("liquid funding at %d: %v", index, err)
			}
			for _, w := range []*World{&gw, &jw} {
				if w == &jw && java == nil {
					continue
				}
				account := w.Accounts[plan.owner]
				if account.Balance != before {
					t.Fatalf("inconsistent liquid carry at %d", index)
				}
				account.Balance = vmBalance
				w.Accounts[plan.owner] = account
			}
		}
		got, ref, row := measureTransfer(t, java, gw, jw, c, "holdout")
		if tracked {
			after, e := transferRemainder(vmBalance, plan.energyPrice, units, got.EnergyUsed)
			if e != nil || got.EnergyFee != got.EnergyUsed*plan.energyPrice {
				t.Fatalf("holdout %d needs %d, budget %d, fee %d: %v", index, got.EnergyUsed, units, got.EnergyFee, e)
			}
			row.MultiSignFee = plan.multiSignFee
			row.LiquidBudget, row.LiquidBefore, row.LiquidAfter = &units, &before, &after
			delete(liquid, tx.TxID)
		}
		if got.Return != r.ContractResult[0] || !equalOracleStorage(got.StorageWrites, r.StorageWrites) {
			t.Fatalf("holdout %d return or historical writes diverged", index)
		}

		signed, err := tf.BuildTx()
		if err != nil {
			t.Fatal(err)
		}
		result, err := actuator.Apply(st, signed, ctx)
		if err != nil || len(result.Receipts) != 1 {
			t.Fatalf("production actuator %d: %+v %v", index, result, err)
		}
		ar := result.Receipts[0]
		a := meterReading{Base: ar.BaseEnergy, Penalty: ar.Energy.EnergyPenaltyTotal, Total: ar.Energy.EnergyUsageTotal}
		var diffs []Divergence
		diffLogs(&diffs, collectLogs(ar.Logs), []LogEntry{c.event})
		cs, err := st.Contracts.GetEnergyState(contract)
		if err != nil || cs != got.ContractEnergy[tx.Contract] || ar.Result != r.Result || a != row.Chain || hex.EncodeToString(ar.Return) != r.ContractResult[0] || len(diffs) > 0 || !equalOracleStorage(ar.StorageWrites, r.StorageWrites) {
			t.Fatalf("actuator mismatch at %d: %+v, state=%v err=%v", index, ar, cs, err)
		}
		row.Actuator = &a
		measurements = append(measurements, row)
		advanceMeterWorld(t, &gw, tx, got)
		if java != nil {
			advanceMeterWorld(t, &jw, tx, ref)
		}
		if tracked && (gw.Accounts[tx.Owner].Balance != *row.LiquidAfter || java != nil && jw.Accounts[tx.Owner].Balance != *row.LiquidAfter) {
			t.Fatalf("lost modeled debit after holdout %d", index)
		}
		t.Logf("holdout #%d: base=%d penalty=%d total=%d; %d ordered storage write(s)", index, a.Base, a.Penalty, a.Total, writes)
	}
	if count != len(successIDs) || count != 59 || len(liquid) != 0 {
		t.Fatal("missing cohort execution")
	}
	checkDualDebits(t, measurements)
	if path := os.Getenv("GOTRON_METERING_REPORT"); java != nil && path != "" {
		report := map[string]any{"blockNumber": f.Block.Number, "blockID": f.Block.BlockID, "javaTronRevision": revision,
			"factorBasisPoints": factor, "factorSource": "two independent same-block transfer receipts and opcode cost difference",
			"measurements": measurements, "notVerified": []string{"historical ContractState", "full historical storage", "payer split and bandwidth fees", "whole-block execution"}}
		if err := writeMeteringReport(path, report); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("two disjoint controls -> factor=%d, ordered holdouts=%d; payer split and full historical state not tested", factor, count)
}

// Equal cycle labels deliberately avoid inventing history. Only the measured
// factor is used; prior block usage is unknown, not asserted to be zero on-chain.
func meterWorld(w *World, contract string, factor int64) {
	w.DynamicEnergy = &resource.DynamicEnergyParams{CurrentCycle: 1}
	w.ContractEnergy = map[string]resource.ContractEnergyState{contract: {UpdateCycle: 1, EnergyFactor: factor}}
}

func measureTransfer(t *testing.T, java *OracleClient, gw, jw World, c meteringCase, role string) (Execution, Execution, measuredTransfer) {
	t.Helper()
	got, err := Execute(gw, c.tx)
	if err != nil {
		t.Fatal(err)
	}
	row := measuredTransfer{TxID: c.tx.TxID, Role: role, Chain: reading(c.total, c.penalty), Go: reading(got.EnergyUsed, got.EnergyPenaltyTotal)}
	var diffs []Divergence
	diffLogs(&diffs, got.Logs, []LogEntry{c.event})
	if got.Result != "SUCCESS" || row.Go != row.Chain || len(diffs) != 0 || got.ContractEnergy[c.tx.Contract].EnergyUsage != gw.ContractEnergy[c.tx.Contract].EnergyUsage+row.Chain.Base {
		t.Fatalf("%s: metering or confirmed event differs, chain=%+v go=%+v diffs=%+v", row.TxID, row.Chain, got, diffs)
	}
	var ref Execution
	if java != nil {
		ref, err = java.Execute(jw, c.tx)
		if err != nil {
			t.Fatal(err)
		}
		row.Java = reading(ref.EnergyUsed, ref.EnergyPenaltyTotal)
		if d := Diff(got, ref); len(d) != 0 {
			t.Fatalf("%s: java-tron differential: %+v", row.TxID, d)
		}
	}
	return got, ref, row
}

// These are successful zero-call-value direct calls with no TRX side effects
// besides the fee. The fee below is the engine's modeled fee, NOT a chain input.
func advanceMeterWorld(t *testing.T, w *World, tx Tx, r Execution) {
	t.Helper()
	for key, slots := range r.StorageWrites {
		acc, ok := w.Accounts[key]
		if !ok || acc.Storage == nil {
			t.Fatalf("unmodeled write address %s", key)
		}
		for k, v := range slots {
			acc.Storage[k] = v
		}
	}
	for k, v := range r.ContractEnergy {
		w.ContractEnergy[k] = v
	}
	a := w.Accounts[tx.Owner]
	if r.EnergyFee < 0 || a.Balance < r.EnergyFee {
		t.Fatal("invalid modeled caller fee")
	}
	a.Balance -= r.EnergyFee
	w.Accounts[tx.Owner] = a
}

// Publish a report only after the live JVM, Go engine and actuator assertions pass.
func writeMeteringReport(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".metering-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// The parameter is inferred from the DIFFERENCE between two other receipts;
// neither the holdout receipt nor a presumed mainnet maximum factor is an input.
func calibrateControls(t *testing.T, b replay.BlockFixture, pre *replay.PreState, holdouts []string, p meteringWitness) (int64, []meteringCase) {
	t.Helper()
	if p.BlockNumber != b.Number || p.BlockID != b.BlockID || len(p.Controls) != 2 || p.Controls[0].TxID == p.Controls[1].TxID {
		t.Fatal("invalid calibration block or controls")
	}
	token, err := address.FromBase58(p.Token)
	if err != nil {
		t.Fatal(err)
	}
	contract := pre.Accounts[token.Hex()]
	if contract.Code == "" {
		t.Fatal("missing deployed runtime")
	}
	var cases []meteringCase
	var traces [2][]opcodePrice
	for i, c := range p.Controls {
		if slices.Contains(holdouts, c.TxID) || c.Index < 0 || c.Index >= len(b.Transactions) || c.Result != "SUCCESS" || c.Amount <= 0 || c.EnergyPenaltyTotal < 0 || c.EnergyUsageTotal < c.EnergyPenaltyTotal {
			t.Fatal("invalid or non-independent control")
		}
		tf := b.Transactions[c.Index]
		full, err := tf.BuildTx()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := hex.DecodeString(tf.RawDataHex)
		if err != nil {
			t.Fatal(err)
		}
		if tf.TxID != c.TxID || hex.EncodeToString(crypto.Sha256(raw)) != c.TxID || len(full.GetRawData().GetContract()) != 1 {
			t.Fatal("control txID/body mismatch")
		}
		entry := full.GetRawData().GetContract()[0]
		var trigger core.TriggerSmartContract
		if entry.GetType() != core.Transaction_Contract_TriggerSmartContract || entry.GetParameter().UnmarshalTo(&trigger) != nil || trigger.GetCallValue() != 0 {
			t.Fatal("control is not a direct TRC20 call")
		}
		sender, err := address.FromBase58(c.Sender)
		if err != nil {
			t.Fatal(err)
		}
		recv, err := address.FromBase58(c.Receiver)
		if err != nil {
			t.Fatal(err)
		}
		data := trigger.GetData()
		if !bytes.Equal(trigger.GetContractAddress(), token.Bytes()) || !bytes.Equal(trigger.GetOwnerAddress(), sender.Bytes()) || sender == recv || len(data) != 68 ||
			hex.EncodeToString(data[:4]) != "a9059cbb" || !bytes.Equal(data[16:36], recv.Hash()) || new(big.Int).SetBytes(data[36:]).Cmp(big.NewInt(c.Amount)) != 0 {
			t.Fatal("indexed Transfer differs from signed calldata")
		}
		receiver := receiverClass(t, c, b)
		if (i == 0 && receiver <= 0) || (i == 1 && receiver != 0) {
			t.Fatal("controls must establish positive and zero pre-balances respectively")
		}
		slot := func(a address.Address) string {
			var key [64]byte
			copy(key[12:32], a.Hash())
			return hex.EncodeToString(crypto.Keccak256(key[:]))
		}
		storage := map[string]string{}
		for k, v := range contract.Storage {
			storage[k] = v
		}
		// We prove a cost class, not these senders' exact historical balances.
		storage[slot(sender)] = fmt.Sprintf("%064x", c.Amount+1)
		storage[slot(recv)] = fmt.Sprintf("%064x", receiver)
		tx := Tx{Type: "TriggerSmartContract", Owner: sender.Hex(), Contract: token.Hex(), Data: hex.EncodeToString(data), FeeLimit: full.GetRawData().GetFeeLimit(), TxID: c.TxID}
		w := World{Version: b.Version, Block: Block{Number: b.Number, Timestamp: b.Timestamp, Witness: b.WitnessAddress}, DynamicProps: DynamicProps{EnergyFee: 100}, Accounts: map[string]Account{tx.Contract: {Code: contract.Code, Storage: storage}, tx.Owner: {Balance: tx.FeeLimit}}}
		r, err := executeTraced(w, tx, func(depth, pc int, op tvm.OpCode, base uint64) {
			traces[i] = append(traces[i], opcodePrice{depth, pc, op, base})
		})
		if err != nil || r.Result != "SUCCESS" || r.EnergyUsed != c.EnergyUsageTotal-c.EnergyPenaltyTotal {
			t.Fatalf("%s: control base=%d, err=%v, result=%s", c.TxID, r.EnergyUsed, err, r.Result)
		}
		event := LogEntry{Address: tx.Contract, Topics: []string{hex.EncodeToString(crypto.Keccak256([]byte("Transfer(address,address,uint256)"))), fmt.Sprintf("%064x", sender.Hash()), fmt.Sprintf("%064x", recv.Hash())}, Data: fmt.Sprintf("%064x", c.Amount)}
		cases = append(cases, meteringCase{w, tx, c.EnergyUsageTotal, c.EnergyPenaltyTotal, event})
	}
	if len(traces[0]) == 0 || len(traces[0]) != len(traces[1]) {
		t.Fatal("control paths differ")
	}
	changes := 0
	for j, a := range traces[0] {
		b := traces[1][j]
		if a.depth != 0 || b.depth != 0 || a.pc != b.pc || a.op != b.op {
			t.Fatal("control instruction paths differ")
		}
		if a.base != b.base {
			if a.op != tvm.SSTORE || a.base != 5000 || b.base != 20000 {
				t.Fatal("unexpected control cost difference")
			}
			changes++
		}
	}
	if changes != 1 {
		t.Fatalf("%d cost differences; expected one recipient SSTORE", changes)
	}
	delta := cases[1].penalty - cases[0].penalty
	// floor(20000*f/10000)-floor(5000*f/10000) is strictly increasing.
	diff := func(f int) int64 { return int64(2*f - f/2) }
	factor := sort.Search(100001, func(f int) bool { return diff(f) >= delta })
	if factor > 100000 || diff(factor) != delta {
		t.Fatalf("no admissible factor for penalty delta %d", delta)
	}
	return int64(factor), cases
}

// Grouping by block avoids requiring log order within a block. The positive
// class needs only a lower bound; the zero class needs an actual closing anchor.
func receiverClass(t *testing.T, c meteringControl, b replay.BlockFixture) int64 {
	t.Helper()
	h := c.History
	const day = 86_400_000
	if h.Start > b.Timestamp || h.End < b.Timestamp || len(h.Events) == 0 || h.Limit != 50 || int64(len(h.Events)) >= h.Limit || h.NextPageCount == nil || *h.NextPageCount != 0 || h.EmptyNextPage == "" {
		t.Fatal("incomplete history page")
	}
	deltas := map[int64]int64{}
	matches := 0
	for _, e := range h.Events {
		if e.Timestamp < h.Start || e.Timestamp > h.End || e.Amount < 0 || (e.From != c.Receiver && e.To != c.Receiver) || (e.Block < b.Number && e.Timestamp >= b.Timestamp) || (e.Block > b.Number && e.Timestamp <= b.Timestamp) {
			t.Fatal("invalid event window or holder")
		}
		if e.Block == b.Number || e.TxID == c.TxID {
			if e.Block != b.Number || e.Timestamp != b.Timestamp || e.TxID != c.TxID || e.From != c.Sender || e.To != c.Receiver || e.Amount != c.Amount {
				t.Fatal("ambiguous same-block balance")
			}
			matches++
		}
		if e.To == c.Receiver {
			deltas[e.Block] += e.Amount
		}
		if e.From == c.Receiver {
			deltas[e.Block] -= e.Amount
		}
	}
	if matches != 1 {
		t.Fatalf("found %d control events", matches)
	}
	switch h.Method {
	case "positiveLowerBound":
		if h.End != b.Timestamp {
			t.Fatal("positive window does not end at target")
		}
		var blocks []int64
		for n := range deltas {
			if n < b.Number {
				blocks = append(blocks, n)
			}
		}
		sort.Slice(blocks, func(i, j int) bool { return blocks[i] < blocks[j] })
		var lower int64
		for _, n := range blocks {
			lower = max(0, lower+deltas[n])
		}
		return lower
	case "reverseFromClose":
		if h.Closing == nil || h.CloseDay != b.Timestamp/day*day || h.Start != h.CloseDay || h.End != h.CloseDay+day-1 {
			t.Fatal("missing or wrong UTC close")
		}
		value := *h.Closing
		for n, v := range deltas {
			if n >= b.Number {
				value -= v
			}
		}
		return value
	default:
		t.Fatal("unknown receiver history method")
		return -1
	}
}
