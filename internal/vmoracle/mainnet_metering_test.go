package vmoracle

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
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
	TxID     string        `json:"txID"`
	Role     string        `json:"role"`
	Chain    meterReading  `json:"chain"`
	Go       meterReading  `json:"goTVM"`
	Java     meterReading  `json:"javaTVM"`
	Actuator *meterReading `json:"goActuator,omitempty"`
}

func TestMainnetContractBlockMetering(t *testing.T) { checkMainnetMetering(t, nil) }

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
	checkMainnetMetering(t, client)
}

func checkMainnetMetering(t *testing.T, java *OracleClient) {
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
	if f.PreState == nil || len(f.Scope.ContractTxIDs) != 1 {
		t.Fatal("missing holdout input")
	}

	// Crucially, this function has no access to the target receipt or resource state.
	factor, cases := calibrateControls(t, f.Block, f.PreState, f.Scope.ContractTxIDs[0], proof)
	w, tx, oracle, err := contractBlockOracleInput(f)
	if err != nil {
		t.Fatal(err)
	}
	if oracle.EnergyPenaltyTotal == nil || len(oracle.Logs) != 1 || len(oracle.ContractResult) != 1 {
		t.Fatal("missing target evidence")
	}
	log := oracle.Logs[0]
	cases = append(cases, meteringCase{w, tx, oracle.EnergyUsageTotal, *oracle.EnergyPenaltyTotal, LogEntry{Address: "41" + log.Address, Topics: log.Topics, Data: log.Data}})
	var measurements []measuredTransfer
	for i, c := range cases {
		// Equal cycle labels deliberately avoid fabricating historical usage, cycle
		// transitions or governance parameters. Only the measured factor matters.
		c.world.DynamicEnergy = &resource.DynamicEnergyParams{CurrentCycle: 1}
		c.world.ContractEnergy = map[string]resource.ContractEnergyState{c.tx.Contract: {UpdateCycle: 1, EnergyFactor: factor}}
		got, err := Execute(c.world, c.tx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Result != "SUCCESS" || got.EnergyUsed != c.total || got.EnergyPenaltyTotal != c.penalty ||
			got.ContractEnergy[c.tx.Contract].EnergyUsage != c.total-c.penalty {
			t.Fatalf("%s: Go result=%s total=%d penalty=%d, chain total=%d penalty=%d", c.tx.TxID, got.Result, got.EnergyUsed, got.EnergyPenaltyTotal, c.total, c.penalty)
		}
		var diffs []Divergence
		diffLogs(&diffs, got.Logs, []LogEntry{c.event})
		if len(diffs) > 0 {
			t.Fatalf("%s: confirmed Transfer mismatch: %+v", c.tx.TxID, diffs)
		}
		if i == len(cases)-1 && (got.Return != oracle.ContractResult[0] || !equalOracleStorage(got.StorageWrites, oracle.StorageWrites)) {
			t.Fatal("holdout return or pinned writes diverged")
		}
		if java != nil {
			ref, err := java.Execute(c.world, c.tx)
			if err != nil {
				t.Fatal(err)
			}
			role := "control"
			if i == len(cases)-1 {
				role = "holdout"
			}
			measurements = append(measurements, measuredTransfer{TxID: c.tx.TxID, Role: role, Chain: reading(c.total, c.penalty), Go: reading(got.EnergyUsed, got.EnergyPenaltyTotal), Java: reading(ref.EnergyUsed, ref.EnergyPenaltyTotal)})
			if d := Diff(got, ref); len(d) != 0 {
				t.Fatalf("%s: java-tron differential: %+v", c.tx.TxID, d)
			}
		}
	}
	// Also run the actual signed holdout through the node actuator, without
	// inventing a parent-height checkpoint or claiming its unsupplied payer state.
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if err := st.Properties.SaveDynamicEnergy(resource.DynamicEnergyParams{CurrentCycle: 1}); err != nil {
		t.Fatal(err)
	}
	contract, err := hex.DecodeString(tx.Contract)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Contracts.PutEnergyState(contract, resource.ContractEnergyState{UpdateCycle: 1, EnergyFactor: factor}); err != nil {
		t.Fatal(err)
	}
	provider, err := replay.NewMapProvider(f.PreState)
	if err != nil {
		t.Fatal(err)
	}
	var signed *core.Transaction
	for _, tf := range f.Block.Transactions {
		if tf.TxID == tx.TxID {
			signed, err = tf.BuildTx()
			break
		}
	}
	if signed == nil || err != nil {
		t.Fatalf("missing signed holdout: %v", err)
	}
	ctx := actuator.BlockContext{Number: f.Block.Number, Timestamp: f.Block.Timestamp, Version: f.Block.Version, Provider: provider}
	ctx.Witness, err = hex.DecodeString(f.Block.WitnessAddress)
	if err != nil {
		t.Fatal(err)
	}
	result, err := actuator.Apply(st, signed, ctx)
	if err != nil || len(result.Receipts) != 1 {
		t.Fatalf("production actuator: %+v %v", result, err)
	}
	r := result.Receipts[0]
	if r.Result != oracle.Result || r.Energy.EnergyUsageTotal != oracle.EnergyUsageTotal || r.Energy.EnergyPenaltyTotal != *oracle.EnergyPenaltyTotal || r.BaseEnergy != oracle.EnergyUsageTotal-*oracle.EnergyPenaltyTotal || !equalOracleStorage(r.StorageWrites, oracle.StorageWrites) {
		t.Fatalf("production actuator receipt: %+v", r)
	}
	if path := os.Getenv("GOTRON_METERING_REPORT"); java != nil && path != "" {
		a := meterReading{Base: r.BaseEnergy, Penalty: r.Energy.EnergyPenaltyTotal, Total: r.Energy.EnergyUsageTotal}
		measurements[len(measurements)-1].Actuator = &a
		report := map[string]any{"blockNumber": f.Block.Number, "blockID": f.Block.BlockID, "javaTronRevision": mainnetOracleRevision,
			"factorBasisPoints": factor, "factorSource": "two independent same-block transfer receipts and opcode cost difference",
			"measurements": measurements, "notVerified": []string{"historical ContractState", "full historical storage", "payer split and bandwidth fees", "whole-block execution"}}
		if err := writeMeteringReport(path, report); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("two disjoint controls -> factor=%d; held-out %s: base=%d penalty=%d total=%d (payer split and full historical state not tested)", factor, tx.TxID, oracle.EnergyUsageTotal-*oracle.EnergyPenaltyTotal, *oracle.EnergyPenaltyTotal, oracle.EnergyUsageTotal)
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
func calibrateControls(t *testing.T, b replay.BlockFixture, pre *replay.PreState, holdout string, p meteringWitness) (int64, []meteringCase) {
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
		if c.TxID == holdout || c.Index < 0 || c.Index >= len(b.Transactions) || c.Result != "SUCCESS" || c.Amount <= 0 || c.EnergyPenaltyTotal < 0 || c.EnergyUsageTotal < c.EnergyPenaltyTotal {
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
