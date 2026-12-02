package vmoracle

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// Account is the exact AccountStore.put protobuf (not a reference to a mutable mock).
type wireBill struct {
	Units       int64  `json:"units"`
	Fee         int64  `json:"fee"`
	Debit       int64  `json:"debit"`
	Creation    bool   `json:"creation"`
	Account     string `json:"account"`
	Issue       string `json:"issue,omitempty"`
	Mirror      string `json:"mirror,omitempty"`
	Issuer      string `json:"issuer,omitempty"`
	PublicUsage int64  `json:"publicUsage"`
	PublicSlot  int64  `json:"publicSlot"`
}
type wireComparison struct {
	ID   string       `json:"txID"`
	Runs [][]wireBill `json:"runs"`
}

func encodePayer(t *testing.T, a *core.Account) string {
	t.Helper()
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func wireStocks(t *testing.T, owner []byte, p replay.WirePolicy, slot, n int64, boundaries bool) []WireStock {
	t.Helper()
	// These are controlled holdings, never inferred from target receipt values.
	// The fee and fork policy are taken separately from historical proposals.
	base := WireStock{NetWeight: 1, NetLimit: 1_000_000, FreeLimit: p.FreeNetLimit, PublicLimit: 1_000_000, PublicUsage: 150, PublicSlot: slot - 14_400, DelayDays: p.UnfreezeDelayDays, CancelAll: p.AllowCancelAllUnfreezeV2, Repeats: 1}
	payer := &core.Account{Address: owner, Balance: 100_000_000_000, FreeNetUsage: p.FreeNetLimit, LatestConsumeFreeTime: slot}
	var out []WireStock
	add := func(name string, s WireStock, a *core.Account) {
		s.Name = name
		s.Payer = encodePayer(t, a)
		out = append(out, s)
	}

	stake := proto.Clone(payer).(*core.Account)
	stake.FrozenV2 = []*core.Account_FreezeV2{{Type: core.ResourceCode_BANDWIDTH, Amount: 1_500_000}}
	stake.NetUsage, stake.LatestConsumeTime, stake.NetWindowSize, stake.NetWindowOptimized = 1000, slot-5, 10_777, true
	add("sufficient-stake", base, stake)
	add("full-burn", base, payer)
	free := proto.Clone(payer).(*core.Account)
	free.FreeNetUsage, free.LatestConsumeFreeTime = 300, slot-14_400
	s := base
	s.Repeats = 2
	add("repeat-at-same-slot", s, free)
	s = base
	s.PublicUsage, s.PublicSlot = s.PublicLimit, slot
	add("public-pool-spent", s, free)

	if boundaries {
		// First signed USDT transfer and first funded recipient activation.
		// Probe the exact bytes needed, once on either side as well.
		for _, d := range []int64{-1, 0, 1} {
			a := proto.Clone(stake).(*core.Account)
			a.FrozenV2[0].Amount = 1_000_000
			a.NetUsage, a.LatestConsumeTime, a.NetWindowSize = 100, slot-50, 100_777
			s = base
			s.NetLimit = n + 50 + d
			add(fmt.Sprintf("stake-left%+d", d), s, a)
			s = base
			s.PublicLimit = n + 75 + d
			add(fmt.Sprintf("public-left%+d", d), s, free)
		}
		// The fractional fork is distinguishable from the whole-TRX branch;
		// the earlier Stake2 fork persists unscaled, integer-weighted windows.
		a := proto.Clone(stake).(*core.Account)
		a.FrozenV2[0].Amount = 500_000
		s = base
		s.DelayDays = 0
		add("legacy-fractional-stake", s, a)
		s = base
		add("stake2-fractional-stake", s, a)
		a.FrozenV2[0].Amount = 1_000_000
		a.NetWindowSize, a.NetWindowOptimized = 10, false
		s = base
		s.CancelAll = 0
		add("unscaled-weighted-window", s, a)
		s.DelayDays = 0
		add("legacy-fixed-window", s, a)
	}
	return out
}

func goWireSteps(t *testing.T, wire WireInput, stock WireStock, n int, lanes map[string]int) []wireBill {
	t.Helper()
	buf, err := hex.DecodeString(stock.Payer)
	if err != nil {
		t.Fatal(err)
	}
	a := new(core.Account)
	if err = proto.Unmarshal(buf, a); err != nil {
		t.Fatal(err)
	}
	params := bandwidth.Params{GenesisTimestamp: wire.GenesisTimestamp, FreeNetLimit: stock.FreeLimit, TotalNetLimit: stock.NetLimit, TotalNetWeight: stock.NetWeight, TransactionFee: wire.BytePrice,
		Window: resource.WindowPolicy{Stake2: stock.DelayDays > 0, Scaled: stock.DelayDays > 0 && stock.CancelAll == 1}}
	pool := bandwidth.PublicPool{Limit: stock.PublicLimit, Usage: stock.PublicUsage, LastSlot: stock.PublicSlot}
	var out []wireBill
	for i := 0; i < stock.Repeats; i++ {
		var c bandwidth.Charge
		if wire.Creates {
			c, err = bandwidth.ActivationCharge(n, wire.CreateRate, wire.CreatePrice, a, wire.ParentTimestamp, params)
		} else {
			c, err = bandwidth.Plan(n, a, wire.ParentTimestamp, params, func() (bandwidth.PublicPool, error) { return pool, nil })
		}
		if err != nil {
			t.Fatal(err)
		}
		prior := a.Balance
		a.Balance -= c.NetFee
		bandwidth.ApplyWithParams(a, c, wire.ParentTimestamp, params)
		lane := "burn"
		if c.PublicAfter != nil {
			pool = *c.PublicAfter
			lane = "free"
		} else if c.NetUsed > 0 {
			lane = "stake"
		}
		lanes[lane]++
		out = append(out, wireBill{Units: c.NetUsed + c.FreeNetUsed, Fee: c.NetFee, Debit: prior - a.Balance, Creation: wire.Creates, Account: encodePayer(t, a), PublicUsage: pool.Usage, PublicSlot: pool.LastSlot})
	}
	return out
}

func TestJavaOracleMainnetContractBlockBandwidth(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron BandwidthProcessor")
	}
	f, err := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test/differential/testdata/contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.Block.Build()
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Block.Check(b); err != nil {
		t.Fatal(err)
	}
	audit, p, vectors, err := f.AuditBandwidth(b)
	if err != nil {
		t.Fatal(err)
	}
	if audit == nil || len(vectors) != 556 || f.ParentHeader.Timestamp != 1_790_157_948_000 {
		t.Fatal("missing signed corpus or parent clock")
	}
	j, err := NewOracleClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	requireMainnetReference(t, j)
	type signedChecks struct {
		WireID string       `json:"txID"`
		Stocks []WireStock  `json:"stocks"`
		Runs   [][]wireBill `json:"runs"`
	}
	pairs := make([]signedChecks, 0, len(vectors))
	lanes := map[string]int{}
	for i, v := range vectors {
		tx := b.Transactions[i]
		owner, err := actuator.TransactionOwner(tx)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := proto.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		wire := WireInput{ParentTimestamp: f.ParentHeader.Timestamp, Signed: hex.EncodeToString(raw), Creates: v.Creates, SupportVM: p.SupportVM, BytePrice: p.BytePrice, CreatePrice: p.CreatePrice, CreateRate: p.CreateRate}
		n, err := bandwidth.BillableSize(tx, wire.SupportVM)
		if err != nil || n != v.Size {
			t.Fatalf("signed wire size %d: %d %v", i, n, err)
		}
		cost := int64(n)
		if wire.Creates {
			cost *= wire.CreateRate
		}
		wire.Stocks = wireStocks(t, owner, p, 596_719_316, cost, i == 1 || i == 47)
		var got wireComparison
		if err = j.roundTrip(Request{Method: "bandwidth", Wire: &wire}, &got); err != nil {
			t.Fatalf("java tx %d %s: %v", i, v.ID, err)
		}
		if got.ID != v.ID || len(got.Runs) != len(wire.Stocks) {
			t.Fatal("wrong tx or missing java runs")
		}
		for k, s := range wire.Stocks {
			want := goWireSteps(t, wire, s, n, lanes)
			if len(got.Runs[k]) != len(want) {
				t.Fatalf("tx %d case %s: missing repeats", i, s.Name)
			}
			for l, w := range want {
				if g := got.Runs[k][l]; g != w {
					t.Fatalf("tx %d case %s step %d: Go %+v, JVM %+v", i, s.Name, l, w, g)
				}
			}
		}
		if got.Runs[0][0].Units != v.CoveredUnits || got.Runs[1][0].Fee != v.BurnSun {
			t.Fatalf("tx %d independent whole-bill controls differ", i)
		}
		pairs = append(pairs, signedChecks{v.ID, wire.Stocks, got.Runs})
	}
	count := lanes["stake"] + lanes["free"] + lanes["burn"]
	if count != 2800 || lanes["stake"] < 556 || lanes["free"] == 0 || lanes["burn"] < 556 {
		t.Fatalf("incomplete gate: %d %+v", count, lanes)
	}
	t.Logf("%d signed transactions; %d raw payer and public-pool states match original BandwidthProcessor: %v; %d independent trace splits, %d ambiguous", len(vectors), count, lanes, audit.UniqueTraceSplits, len(audit.AmbiguousTraceTxIDs))
	if path := os.Getenv("GOTRON_BANDWIDTH_REPORT"); path != "" {
		if err = writeMeteringReport(path, map[string]any{"blockID": f.Block.BlockID, "parentTimestamp": f.ParentHeader.Timestamp, "parentSlot": 596_719_316, "javaTronRevision": mainnetOracleRevision, "policy": p, "nativeTraceAudit": audit, "counterfactuals": pairs, "checkedStates": count, "controlledLanes": lanes, "scope": "Signed wire bodies and historical fork/fee policy, controlled account and network stocks, no issuer sponsorship. Repeats are quota-depletion controls, not extra historical inclusions. Does not establish historical resources or VM execution."}); err != nil {
			t.Fatal(err)
		}
	}
}
