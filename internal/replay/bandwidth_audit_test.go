package replay

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMainnetContractBlockBandwidthEvidence(t *testing.T) {
	path := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	f, e := LoadContractBlock(path)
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
	a, p, v, e := f.AuditBandwidth(b)
	if e != nil {
		t.Fatal(e)
	}
	if a == nil || a.Transactions != 556 || a.VMTransactions != 208 || a.NativeTraceTransactions != 186 || a.UniqueTraceSplits != 527 || len(a.AmbiguousTraceTxIDs) != 29 || a.Covered != 494 || a.Burned != 62 || a.MultiSignatureTransactions != 7 || a.Activations != 9 || a.PriorProposals != 107 || len(v) != 556 {
		t.Fatalf("partial or mislabeled audit: %+v", a)
	}
	if p.FreeNetLimit != 600 || p.UnfreezeDelayDays != 14 || p.AllowCancelAllUnfreezeV2 != 1 || !p.SupportVM || p.BytePrice != 1000 || p.CreatePrice != 100_000 || p.CreateRate != 1 || p.ActivationFee != 1_000_000 || p.MultiSignFee != 1_000_000 || p.MemoFee != 1_000_000 || p.EnergyPrice != 100 {
		t.Fatalf("policy from historical proposals: %+v", p)
	}
	if a.BillableBytes != 168838 || a.NetUsage != 148076 || a.NetFeeSun != 20_092_000 || a.ReceiptEnergyBurnSun != 71_057_400 || a.ActivationFeeSun != 9_000_000 || a.MultiSignFeeSun != 7_000_000 || a.MemoFeeSun != 0 || a.TraceTotalFeeSun != 107_149_400 || a.TraceTotalFeeSun != a.NetFeeSun+a.ActivationFeeSun+a.MultiSignFeeSun+a.ReceiptEnergyBurnSun+a.MemoFeeSun {
		t.Fatalf("fee conservation: %+v", a)
	}
	if v[47].BurnSun != 100_000 || !v[47].Creates || v[55].Size != 412 || v[5].Size != 345 {
		t.Fatal("signed fee controls changed")
	}
	if p.AllowTransactionFeePool != 0 || p.AllowBlackHoleOptimization != 1 || a.OptimizedFeeProjection == nil ||
		*a.OptimizedFeeProjection != (OptimizedFeeProjection{TraceFeeBurnSun: 107149400, TraceTransactionCostMinSun: 9171000, TraceTransactionCostMaxSun: 19692000, ReceiptTransactionCostSun: 19692000, TraceCreateAccountCostSun: 400000}) {
		t.Fatalf("fee postings are deltas, not checkpoint stocks: %+v", a.OptimizedFeeProjection)
	}
	if _, e = readWireEvidence(path, strings.Repeat("0", 64)); e == nil {
		t.Fatal("accepted detached evidence checksum")
	}
	if !slices.Contains(a.AmbiguousTraceTxIDs, v[5].ID) || slices.Contains(a.AmbiguousTraceTxIDs, v[231].ID) {
		t.Fatal("confused unlabelled one-operation and ordered two-operation traces")
	}

	// This alternative to receipt #5 is intentionally *not* distinguishable. Changing
	// bandwidth to covered and charging matching energy leaves the same single debit.
	f.blockInfos[5].Resource.NetUsage = 345
	f.blockInfos[5].Resource.NetFee = 0
	f.blockInfos[5].Resource.EnergyFee = 345_000
	alt, _, _, e := f.AuditBandwidth(b)
	if e != nil || !slices.Equal(a.AmbiguousTraceTxIDs, alt.AmbiguousTraceTxIDs) || a.TraceTotalFeeSun != alt.TraceTotalFeeSun || a.NetFeeSun == alt.NetFeeSun {
		t.Fatalf("manufactured certainty by copying a receipt: %+v, %v", alt, e)
	}
	wantAlt := *a.OptimizedFeeProjection
	wantAlt.ReceiptTransactionCostSun -= 345000
	if alt.OptimizedFeeProjection == nil || *alt.OptimizedFeeProjection != wantAlt {
		t.Fatalf("trace-derived postings changed with an ambiguous receipt: %+v", alt.OptimizedFeeProjection)
	}
	// A counterfactual approved pool must remove this burn-only projection.
	f.wire.Proposals[51].State = "APPROVED"
	if other, _, _, err := f.AuditBandwidth(b); err != nil || other.OptimizedFeeProjection != nil {
		t.Fatalf("incorrectly treated pooled fees as burns: %v", err)
	}

	mutations := map[string]func(*ContractBlockFixture){
		"invalid burn switch": func(f *ContractBlockFixture) { f.wire.Proposals[53].Parameters[0].Value = 2 },
		"wrong target":        func(f *ContractBlockFixture) { f.wire.Trace.Block.Hash = f.ParentHeader.BlockID },
		"wrong parent":        func(f *ContractBlockFixture) { f.wire.Parent = f.Block.BlockID },
		"missing vote": func(f *ContractBlockFixture) {
			f.wire.Proposals = append(f.wire.Proposals[:66], f.wire.Proposals[67:]...)
		},
		"future price":           func(f *ContractBlockFixture) { f.wire.Proposals[66].Expires = f.Block.Timestamp },
		"no later fence":         func(f *ContractBlockFixture) { f.wire.Proposals = f.wire.Proposals[:len(f.wire.Proposals)-1] },
		"wrong birth":            func(f *ContractBlockFixture) { f.wire.Activations[0].CreateTime = f.Block.Timestamp },
		"missing birth":          func(f *ContractBlockFixture) { f.wire.Activations = f.wire.Activations[1:] },
		"inverted native traces": func(f *ContractBlockFixture) { r := f.wire.Trace.Txs; r[0], r[1] = r[1], r[0] },
		"missing native transfer": func(f *ContractBlockFixture) {
			for i, tr := range f.wire.Trace.Txs {
				if tr.Type == "TransferContract" {
					f.wire.Trace.Txs = slices.Delete(f.wire.Trace.Txs, i, i+1)
					return
				}
			}
		},
		"missing operation amount": func(f *ContractBlockFixture) { f.wire.Trace.Txs[0].Operation[0].Amount = nil },
		"altered debit":            func(f *ContractBlockFixture) { *f.wire.Trace.Txs[0].Operation[0].Amount++ },
		"incorrect net usage":      func(f *ContractBlockFixture) { f.blockInfos[1].Resource.NetUsage-- },
		"incorrect total":          func(f *ContractBlockFixture) { f.blockInfos[47].Fee++ },
		// Still the same total; two independent ordered debits rule out this split.
		"incorrect unique split": func(f *ContractBlockFixture) {
			r := f.blockInfos[231].Resource
			r.NetUsage = 345
			r.NetFee = 0
			r.EnergyFee = 345_900
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			fresh, e := LoadContractBlock(path)
			if e != nil {
				t.Fatal(e)
			}
			mutate(fresh)
			if _, _, _, e = fresh.AuditBandwidth(b); e == nil {
				t.Fatal("invalid historical evidence passed")
			}
		})
	}
}
