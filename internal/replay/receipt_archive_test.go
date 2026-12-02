package replay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The block-committed ret and the bulk receipt are independent inputs; matching
// them is not execution. Corruptions at the edges must not become "skipped".
func TestBlockReceiptArchiveBindsEveryRow(t *testing.T) {
	path := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	f, err := LoadContractBlock(path)
	if err != nil {
		t.Fatal(err)
	}
	receipts, cov, err := f.ResolvedReceipts()
	if err != nil || cov == nil || cov.Transactions != 556 || cov.VMResults != 208 || cov.Outcomes["SUCCESS"] != 201 || cov.Outcomes["OUT_OF_ENERGY"] != 7 || len(receipts) != 208 {
		t.Fatalf("coverage=%+v receipts=%d err=%v", cov, len(receipts), err)
	}
	// The old prestate lacks a full billing snapshot. A missing proto penalty
	// in a zero-cost exception is not silently promoted to a measured zero.
	if r := receipts[f.Block.Transactions[105].TxID]; r.Result != "OUT_OF_ENERGY" || r.EnergyPenaltyTotal != nil {
		t.Fatalf("lost exception evidence: %+v", r)
	}
	for _, v := range []struct {
		name   string
		mutate func(*ContractBlockFixture)
	}{
		{"no rows", func(g *ContractBlockFixture) { g.blockInfos = nil }},
		{"missing last", func(g *ContractBlockFixture) { g.blockInfos = g.blockInfos[:len(g.blockInfos)-1] }},
		{"extra", func(g *ContractBlockFixture) { g.blockInfos = append(g.blockInfos, g.blockInfos[0]) }},
		{"duplicate", func(g *ContractBlockFixture) { g.blockInfos[1] = g.blockInfos[0] }},
		{"out of order", func(g *ContractBlockFixture) { g.blockInfos[0], g.blockInfos[1] = g.blockInfos[1], g.blockInfos[0] }},
		{"height before", func(g *ContractBlockFixture) { g.blockInfos[0].BlockNumber-- }},
		{"height after", func(g *ContractBlockFixture) { g.blockInfos[0].BlockNumber++ }},
		{"time before", func(g *ContractBlockFixture) { g.blockInfos[0].BlockTimeStamp-- }},
		{"time after", func(g *ContractBlockFixture) { g.blockInfos[0].BlockTimeStamp++ }},
		{"uncommitted status", func(g *ContractBlockFixture) {
			r := *g.blockInfos[1].Resource
			r.Result = "REVERT"
			g.blockInfos[1].Resource = &r
		}},
		{"success marked failed", func(g *ContractBlockFixture) { g.blockInfos[1].Overall = "FAILED" }},
		{"failure marked successful", func(g *ContractBlockFixture) { g.blockInfos[105].Overall = "SUCESS" }},
		{"missing receipt", func(g *ContractBlockFixture) { g.blockInfos[1].Resource = nil }},
		{"conflicting inline oracle", func(g *ContractBlockFixture) {
			id := g.Scope.ContractTxIDs[0]
			r := g.Receipts[id]
			r.EnergyFee++
			g.Receipts = map[string]Receipt{id: r}
		}},
	} {
		t.Run(v.name, func(t *testing.T) {
			g := *f
			g.blockInfos = append([]blockInfo(nil), f.blockInfos...)
			v.mutate(&g)
			if _, _, err := g.ResolvedReceipts(); err == nil {
				t.Fatal("accepted invalid bulk receipt archive")
			}
		})
	}
	for _, raw := range []string{`{"receipts":{"id":{"energyFee":0}}}`, `{"receipts":{"id":{"result":"","storageWrites":{}}}}`, `{"receipts":{"id":{"storageWrites":{},"energyUsage":0}}}`} {
		if err := validateBulkOverlays([]byte(raw)); err == nil {
			t.Fatalf("accepted misleading partial receipt %s", raw)
		}
	}
	dir := t.TempDir()
	moved := filepath.Join(dir, "sample.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadContractBlock(moved); err == nil {
		t.Fatal("accepted missing companion")
	}
	gz, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".receipts.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.receipts.json.gz"), gz, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, []byte(strings.Replace(string(raw), f.ReceiptArchiveSHA256, strings.Repeat("0", 64), 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadContractBlock(moved); err == nil {
		t.Fatal("accepted wrong archive digest")
	}
}
