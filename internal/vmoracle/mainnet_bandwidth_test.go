package vmoracle

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

type wireBill struct {
	OperationMs int64 `json:"operationMs"`
	Units       int64 `json:"units"`
	Fee         int64 `json:"fee"`
	Debit       int64 `json:"debit"`
	Creation    bool  `json:"creation"`
}
type wireComparison struct {
	ID      string   `json:"txID"`
	Covered wireBill `json:"covered"`
	Burned  wireBill `json:"burned"`
}

func TestJavaOracleMainnetContractBlockBandwidth(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron BandwidthProcessor")
	}
	f, e := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test/differential/testdata/contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.Block.Build()
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Block.Check(b); e != nil {
		t.Fatal(e)
	}
	audit, p, vectors, e := f.AuditBandwidth(b)
	if e != nil {
		t.Fatal(e)
	}
	if audit == nil || len(vectors) != 556 {
		t.Fatal("missing entire signed corpus")
	}
	j, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	requireMainnetReference(t, j)
	pairs := make([]wireComparison, 0, len(vectors))
	params := bandwidth.Params{TotalNetWeight: 1, TotalNetLimit: 1_000_000, TransactionFee: p.BytePrice}
	for i, v := range vectors {
		raw, e := proto.Marshal(b.Transactions[i])
		if e != nil {
			t.Fatal(e)
		}
		wire := WireInput{ParentTimestamp: f.ParentHeader.Timestamp, Signed: hex.EncodeToString(raw), Creates: v.Creates, SupportVM: p.SupportVM, BytePrice: p.BytePrice, CreatePrice: p.CreatePrice, CreateRate: p.CreateRate}
		var got wireComparison
		if e = j.roundTrip(Request{Method: "bandwidth", Wire: &wire}, &got); e != nil {
			t.Fatalf("java tx %d %s: %v", i, v.ID, e)
		}
		want := wireComparison{ID: v.ID}
		for _, covered := range []bool{true, false} {
			a := &core.Account{Balance: 100_000_000_000}
			if covered {
				a.Frozen = []*core.Account_Frozen{{FrozenBalance: 1_000_000}}
			}
			c := bandwidth.Plan(v.Size, a, 1, params)
			if v.Creates {
				c, e = bandwidth.ActivationCharge(v.Size, p.CreateRate, p.CreatePrice, a, 1, params)
				if e != nil {
					t.Fatal(e)
				}
			}
			bandwidth.ApplyWithParams(a, c, f.ParentHeader.Timestamp, params)
			bill := wireBill{OperationMs: a.LatestOprationTime, Units: c.NetUsed + c.FreeNetUsed, Fee: c.NetFee, Debit: c.NetFee, Creation: v.Creates}
			if covered {
				want.Covered = bill
			} else {
				want.Burned = bill
			}
		}
		if got != want || want.Covered.Units != v.CoveredUnits || want.Burned.Fee != v.BurnSun {
			t.Fatalf("tx %d %s: Go %+v, java %+v, trace vector %+v", i, v.ID, want, got, v)
		}
		pairs = append(pairs, got)
	}
	t.Logf("%d signed txs, %d original BandwidthProcessor checks; native traces resolve %d fee splits, %d ambiguous", len(pairs), 2*len(pairs), audit.UniqueTraceSplits, len(audit.AmbiguousTraceTxIDs))
	if path := os.Getenv("GOTRON_BANDWIDTH_REPORT"); path != "" {
		if e = writeMeteringReport(path, map[string]any{"blockID": f.Block.BlockID, "javaTronRevision": mainnetOracleRevision, "policy": p, "nativeTraceAudit": audit, "counterfactuals": pairs, "scope": "Covered-by-stake vs full burn, zero free/issuer pools. Neither is evidence of historical resource stocks or full VM execution."}); e != nil {
			t.Fatal(e)
		}
	}
}
