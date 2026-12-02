package vmoracle

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
	"google.golang.org/protobuf/proto"
)

func assetHex(t *testing.T, m proto.Message) string {
	t.Helper()
	b, e := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	return hex.EncodeToString(b)
}
func fromAssetHex(t *testing.T, s string, m proto.Message) {
	t.Helper()
	b, e := hex.DecodeString(s)
	if e != nil || proto.Unmarshal(b, m) != nil {
		t.Fatal("invalid raw asset stock", e)
	}
}

func sponsoredStocks(t *testing.T, op *core.TransferAssetContract, slot, n int64, extended bool) []WireStock {
	t.Helper()
	var out []WireStock
	for _, name := range []string{"exact", "public-short", "holder-short", "issuer-short", "all-plus-one", "disabled", "half-recovered", "legacy", "alias", "legacy-alias", "free-fallback"} {
		if !extended && (name == "half-recovered" || name == "legacy" || name == "alias" || name == "legacy-alias" || name == "free-fallback") {
			continue
		}
		id := string(op.AssetName)
		addr := append([]byte(nil), op.OwnerAddress...)
		addr[1] ^= 0x80
		payer := &core.Account{Address: op.OwnerAddress, Balance: 10_000_000, LatestOprationTime: 456}
		issuer := &core.Account{Address: addr, Balance: 20_000_000, LatestOprationTime: 789, FrozenV2: []*core.Account_FreezeV2{{Type: core.ResourceCode_BANDWIDTH, Amount: n * 1_000_000}}}
		issue := &core.AssetIssueContract{Id: id, Name: []byte("control"), OwnerAddress: addr, PublicFreeAssetNetLimit: n, FreeAssetNetLimit: n, Description: []byte("keep"), TotalSupply: 1000}
		s := WireStock{Name: name, Repeats: 2, NetLimit: 1, NetWeight: 1, DelayDays: 14, CancelAll: 1}
		switch name {
		case "public-short":
			issue.PublicFreeAssetNetLimit--
		case "holder-short":
			issue.FreeAssetNetLimit--
		case "issuer-short":
			issuer.FrozenV2[0].Amount -= 1_000_000
		case "all-plus-one":
			issue.PublicFreeAssetNetLimit++
			issue.FreeAssetNetLimit++
			issuer.FrozenV2[0].Amount += 1_000_000
		case "disabled":
			issue.PublicFreeAssetNetLimit = 0
		case "free-fallback":
			issue.FreeAssetNetLimit = 0
			s.FreeLimit = 3 * n
			s.PublicLimit = 3 * n
		case "half-recovered":
			issue.PublicFreeAssetNetUsage, issue.PublicLatestFreeNetTime, issue.PublicFreeAssetNetLimit = 100, slot-14400, n+50
			payer.FreeAssetNetUsageV2 = map[string]int64{id: 100}
			payer.LatestAssetOperationTimeV2 = map[string]int64{id: slot - 14400}
			issue.FreeAssetNetLimit = n + 50
			issuer.NetUsage, issuer.LatestConsumeTime, issuer.NetWindowSize, issuer.NetWindowOptimized = 100, slot-5, 10_000, true
			issuer.FrozenV2[0].Amount += 50_000_000
		}
		if name == "legacy" || name == "legacy-alias" {
			s.LegacyAsset = true
			issue.Name, issue.Id = op.AssetName, "8100119"
		}
		if name == "alias" || name == "legacy-alias" {
			payer.FrozenV2 = issuer.FrozenV2
			issuer = proto.Clone(payer).(*core.Account)
			issue.OwnerAddress = payer.Address
		}
		if s.LegacyAsset {
			mirror := proto.Clone(issue).(*core.AssetIssueContract)
			mirror.Description = []byte("distinct V2 data")
			mirror.Precision = 6
			s.Mirror = assetHex(t, mirror)
		}
		s.Payer, s.Issuer, s.Issue = assetHex(t, payer), assetHex(t, issuer), assetHex(t, issue)
		out = append(out, s)
	}
	return out
}

func goSponsoredSteps(t *testing.T, w WireInput, s WireStock, n int, key []byte) ([]wireBill, int) {
	t.Helper()
	payer, issuer, issue := new(core.Account), new(core.Account), new(core.AssetIssueContract)
	fromAssetHex(t, s.Payer, payer)
	fromAssetHex(t, s.Issuer, issuer)
	fromAssetHex(t, s.Issue, issue)
	var mirror *core.AssetIssueContract
	if s.Mirror != "" {
		mirror = new(core.AssetIssueContract)
		fromAssetHex(t, s.Mirror, mirror)
	}
	lookup := func(k []byte, v2 bool) (*core.AssetIssueContract, error) {
		if v2 && s.LegacyAsset && mirror != nil && string(k) == mirror.Id {
			return mirror, nil
		}
		if v2 == !s.LegacyAsset && bytes.Equal(k, key) {
			return issue, nil
		}
		return nil, fmt.Errorf("unexpected asset lookup %x, v2=%t", k, v2)
	}
	account := func(k []byte) (*core.Account, error) {
		if !bytes.Equal(issuer.Address, k) {
			return nil, fmt.Errorf("wrong issuer %x", k)
		}
		return issuer, nil
	}
	params := bandwidth.Params{GenesisTimestamp: w.GenesisTimestamp, FreeNetLimit: s.FreeLimit, TotalNetLimit: s.NetLimit, TotalNetWeight: s.NetWeight, TransactionFee: w.BytePrice, Window: resource.WindowPolicy{Stake2: true, Scaled: true}}
	pool := bandwidth.PublicPool{Limit: s.PublicLimit}
	alias := bytes.Equal(payer.Address, issuer.Address)
	var out []wireBill
	hits := 0
	for step := 0; step < s.Repeats; step++ {
		before := payer.Balance
		a, e := bandwidth.PlanAsset(n, payer, key, !s.LegacyAsset, w.ParentTimestamp, params, lookup, account)
		if e != nil {
			t.Fatal(e)
		}
		bill := wireBill{}
		if a != nil {
			hits++
			payer, issue, mirror = a.Payer, a.Issue, a.Mirror
			if a.Issuer != nil {
				issuer = a.Issuer
			}
			bill.Units = int64(n)
		} else {
			c, e := bandwidth.Plan(n, payer, w.ParentTimestamp, params, func() (bandwidth.PublicPool, error) { return pool, nil })
			if e != nil {
				t.Fatal(e)
			}
			payer.Balance -= c.NetFee
			bandwidth.ApplyWithParams(payer, c, w.ParentTimestamp, params)
			if c.PublicAfter != nil {
				pool = *c.PublicAfter
			}
			bill.Units, bill.Fee = c.NetUsed+c.FreeNetUsed, c.NetFee
		}
		if alias {
			issuer = payer
		}
		bill.Account, bill.Issuer, bill.Issue = assetHex(t, payer), assetHex(t, issuer), assetHex(t, issue)
		if mirror != nil {
			bill.Mirror = assetHex(t, mirror)
		}
		bill.Debit, bill.PublicUsage, bill.PublicSlot = before-payer.Balance, pool.Usage, pool.LastSlot
		out = append(out, bill)
	}
	return out, hits
}

func TestJavaOracleMainnetContractBlockAssetBandwidth(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires original java-tron BandwidthProcessor")
	}
	f, e := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test/differential/testdata/contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.Block.Build()
	if e != nil || f.Block.Check(b) != nil {
		t.Fatal("invalid signed block", e)
	}
	j, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	requireMainnetReference(t, j)
	_, policy, vectors, e := f.AuditBandwidth(b)
	if e != nil {
		t.Fatal(e)
	}
	type group struct {
		Index  int
		TxID   string
		Stocks []WireStock
		Runs   [][]wireBill
	}
	var groups []group
	steps, hits := 0, 0
	for i, tx := range b.Transactions {
		c := tx.RawData.Contract[0]
		if c.Type != core.Transaction_Contract_TransferAssetContract {
			continue
		}
		var op core.TransferAssetContract
		if e := c.Parameter.UnmarshalTo(&op); e != nil {
			t.Fatal(e)
		}
		if vectors[i].Creates {
			t.Fatal("this corpus expects existing token recipients")
		}
		w := WireInput{Signed: assetHex(t, tx), ParentTimestamp: f.ParentHeader.Timestamp, SupportVM: policy.SupportVM, BytePrice: policy.BytePrice, CreatePrice: policy.CreatePrice, CreateRate: policy.CreateRate}
		n := vectors[i].Size
		w.Stocks = sponsoredStocks(t, &op, resource.HeadSlot(w.ParentTimestamp, 0), int64(n), len(groups) == 0)
		var got wireComparison
		if e := j.roundTrip(Request{Method: "bandwidth", Wire: &w}, &got); e != nil {
			t.Fatalf("original JVM tx %d: %v", i, e)
		}
		if got.ID != vectors[i].ID || len(got.Runs) != len(w.Stocks) {
			t.Fatal("foreign or missing signed runs")
		}
		for k, s := range w.Stocks {
			want, admitted := goSponsoredSteps(t, w, s, n, op.AssetName)
			if len(got.Runs[k]) != len(want) {
				t.Fatal("missing step")
			}
			for l, row := range want {
				if got.Runs[k][l] != row {
					t.Fatalf("#%d %s step %d: Go %+v JVM %+v", i, s.Name, l, row, got.Runs[k][l])
				}
			}
			expect := 0
			switch s.Name {
			case "exact", "all-plus-one", "half-recovered", "legacy", "alias", "legacy-alias":
				expect = 1
			}
			if admitted != expect {
				t.Fatalf("issuer lane %s: %d admissions, want %d", s.Name, admitted, expect)
			}
			steps += len(want)
			hits += admitted
		}
		groups = append(groups, group{i, got.ID, w.Stocks, got.Runs})
	}
	if len(groups) != 50 || steps != 610 || hits != 104 {
		t.Fatalf("coverage: signed %d, steps %d, sponsored %d", len(groups), steps, hits)
	}
	t.Logf("50 signed TRC10 transfers; %d exact Go/JVM byte-level comparisons, %d modeled sponsored charges (not historical usages)", steps, hits)
	if path := os.Getenv("GOTRON_ASSET_BANDWIDTH_REPORT"); path != "" {
		if e := writeMeteringReport(path, map[string]any{"blockID": f.Block.BlockID, "javaTronRevision": mainnetOracleRevision, "signedTRC10": len(groups), "controlledSteps": steps, "controlledSponsorCharges": hits, "rawControls": groups, "scope": "Controlled input stocks; not the raw mainnet payer/issuer accounts or historical quota allocation."}); e != nil {
			t.Fatal(e)
		}
	}
}
