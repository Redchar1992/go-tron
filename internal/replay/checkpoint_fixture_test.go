package replay

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestCheckpointBundleHTTP(t *testing.T) {
	// Exercise the raw HTTP decoder against the immutable, real archive;
	// this does not claim an independent trace for the old block.
	f, err := os.Open(targetBase + ".receipts.json.gz")
	targetOK(t, err)
	defer f.Close()
	z, err := gzip.NewReader(f)
	targetOK(t, err)
	defer z.Close()
	raw, err := io.ReadAll(io.LimitReader(z, 32<<20))
	targetOK(t, err)
	var rows []blockInfo
	targetOK(t, decodeCheckpointReceipts(raw, &rows))
	if len(rows) != 556 {
		t.Fatal("lost receipt positions")
	}
	for _, raw := range []string{
		`[{"receipt":{"net_fee":10,"net_fee":0}}]`,
		`[{"receipt":{"ENERGY_USAGE_TOTAL":0}}]`,
		`[{"receipt":{"energy_penalty_total":null}}]`,
		`[{"id":"a","\u0069d":"b"}]`,
	} {
		if err := decodeCheckpointReceipts([]byte(raw), new([]blockInfo)); err == nil {
			t.Fatalf("ambiguous archive accepted: %s", raw)
		}
	}
}

func TestCheckpointBundleObservation(t *testing.T) {
	raw := []byte(`[{"id":"ab","blockNumber":10,"blockTimeStamp":30000,"contractResult":["01"],
		"contract_address":"cd","receipt":{"result":"SUCCESS","energy_usage":5},
		"log":[{"address":"02","topics":["03","04"],"data":"05"}]}]`)
	obs := CheckpointObservation{Info: &core.TransactionInfo{
		Id: []byte{0xab}, BlockNumber: 10, BlockTimeStamp: 30000, ContractResult: [][]byte{{1}}, ContractAddress: []byte{0xcd},
		Receipt: &core.ResourceReceipt{Result: core.Transaction_Result_SUCCESS, EnergyUsage: 5, EnergyUsageTotal: 5, EnergyPenaltyTotal: 1},
		Log:     []*core.TransactionInfo_Log{{Address: []byte{2}, Topics: [][]byte{{3}, {4}}, Data: []byte{5}}},
	}, Writes: map[string]map[string]string{}}
	check := func(payload []byte) error {
		var rows []blockInfo
		targetOK(t, decodeCheckpointReceipts(payload, &rows))
		return rows[0].matchObservation("ab", obs)
	}
	targetOK(t, check(raw))
	for _, tc := range []struct{ from, to string }{
		{`"ab"`, `"ba"`},
		{`"01"`, `"00"`},
		{`"03","04"`, `"04","03"`},
		{`"data":"05"`, `"data":"06"`},
		{`"energy_usage":5`, `"energy_usage":5,"energy_usage_total":0`},
		{`"energy_usage":5`, `"energy_usage":5,"energy_penalty_total":0`},
	} {
		if err := check(bytes.Replace(raw, []byte(tc.from), []byte(tc.to), 1)); err == nil {
			t.Errorf("accepted conflicting receipt: %s", tc.to)
		}
	}
	obs.Writes = nil
	if err := check(raw); err == nil {
		t.Fatal("unknown writes counted as empty")
	}
}

func TestCheckpointBundleSelection(t *testing.T) {
	raw, err := os.ReadFile(targetBase + ".target.json")
	targetOK(t, err)
	var target checkpointTarget
	targetOK(t, json.Unmarshal(raw, &target))
	source := checkpoint.Anchor{Number: target.Parent.Number - 1, ID: "000000000527cfe6" + strings.Repeat("b", 48)}
	target.Selection = &CheckpointSelection{SourceHeight: source.Number, FromHeight: target.Parent.Number,
		ThroughHeight: target.Child.Number, SolidThrough: target.Child.Number, FirstEligibleID: target.Child.ID}
	a := scanRow{Number: target.Parent.Number, ID: target.Parent.ID, Parent: source.ID,
		Types: map[string]int{"TransferContract": 1}, Outcomes: map[string]int{}}
	b := scanRow{Number: target.Child.Number, ID: target.Child.ID, Parent: target.Parent.ID,
		Types: target.Types, Multisigned: target.Permissions.Multisigned, Outcomes: target.Oracle.Outcomes}
	check := func(rows ...scanRow) error {
		record := checkpointScan{Version: 1, Network: "mainnet", SourceID: source.ID, RuleSHA256: target.RuleSHA256, Rows: rows}
		payload, err := json.MarshalIndent(record, "", "  ")
		targetOK(t, err)
		payload = append(payload, '\n')
		target.Selection.ScanSHA256 = targetDigest(payload)
		return target.checkScan(source, source.ID, payload)
	}
	targetOK(t, check(a, b))
	earlier := a
	earlier.Types, earlier.Outcomes, earlier.Multisigned = b.Types, b.Outcomes, b.Multisigned
	if err := check(earlier, b); err == nil || !strings.Contains(err.Error(), "earlier eligible") {
		t.Fatalf("accepted a later target: %v", err)
	}
	if check(b) == nil || check(b, a) == nil {
		t.Fatal("missing or reordered scan rows")
	}
	invalid := a
	invalid.Outcomes = map[string]int{"SUCCESS": 1}
	if check(invalid, b) == nil {
		t.Fatal("impossible outcomes")
	}
	invalid = a
	invalid.ID = invalid.ID[:16] + strings.Repeat("a", 48)
	if check(invalid, b) == nil {
		t.Fatal("disconnected scan")
	}
}
