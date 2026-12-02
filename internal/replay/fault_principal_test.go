package replay

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func loadPrincipal(t *testing.T) *ContractBlockFixture {
	t.Helper()
	f, e := LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if e != nil {
		t.Fatal(e)
	}
	return f
}

func TestMainnetContractBlockIndependentFaultPrincipal(t *testing.T) {
	f := loadPrincipal(t)
	// Both sides of the target outcome are withheld. Neither the archived
	// error nor the ret committed in the block supplies a principal input.
	f.blockInfos = nil
	f.Receipts = nil
	f.Block.Transactions[125].Ret = nil
	bound, e := f.HistoricalZeroBudget()
	if e != nil || bound == nil || bound.Index != 125 || bound.Price != 100 || bound.Liquid != 38 || bound.Limit != 0 || bound.SignedRows != 114 || bound.LastEnergyMS != 1785678228000 {
		t.Fatalf("missing independent bound: %+v %v", bound, e)
	}
	t.Logf("two later solid views + %d signed outgoings, %d SUN at %d SUN/Energy, zero caller principal independently of ret/receipts", bound.SignedRows, bound.Liquid, bound.Price)
	for _, tc := range []struct {
		name  string
		delta int64
		valid bool
	}{
		{"one slot before", -3000, true}, {"at", 0, false}, {"one slot after", 3000, false},
	} {
		t.Run("recall clock/"+tc.name, func(t *testing.T) {
			g := loadPrincipal(t)
			for i := range g.principal.Views {
				g.principal.Views[i].LastEnergyMS = g.ParentHeader.Timestamp + tc.delta
			}
			_, e := g.HistoricalZeroBudget()
			if (e == nil) != tc.valid {
				t.Fatal(e)
			}
		})
	}
	for _, v := range []int64{99, 100, 101} {
		g := loadPrincipal(t)
		p := g.principal
		for i := range p.Balances {
			p.Balances[i].Balance = &v
		}
		a := g.PreState.Accounts[p.Owner]
		a.Balance = v
		g.PreState.Accounts[p.Owner] = a
		_, e := g.HistoricalZeroBudget()
		if (e == nil) != (v < 100) {
			t.Fatalf("affordability %d: %v", v, e)
		}
	}
	// Activation has a one-day safety margin, creation must strictly predate
	// the parent; retain a valid earlier Energy observation when testing this.
	g := loadPrincipal(t)
	margin := g.wire.Proposals[83].Expires + 86_400_000
	for _, v := range []int64{margin - 3000, margin, margin + 3000} {
		for i := range g.principal.Views {
			g.principal.Views[i].Created = v
		}
		_, e := g.HistoricalZeroBudget()
		if (e == nil) != (v > margin) {
			t.Fatalf("creation %d: %v", v, e)
		}
	}
}

func TestMainnetContractBlockRejectsUnboundFaultPrincipal(t *testing.T) {
	for name, damage := range map[string]func(*ContractBlockFixture){
		"pre Stake2 external delegation possible": func(f *ContractBlockFixture) {
			for i := range f.principal.Views {
				f.principal.Views[i].Created = 1607365770000
			}
		},
		"account recreated":              func(f *ContractBlockFixture) { f.principal.Views[1].Created += 3000 },
		"contract can release own stake": func(f *ContractBlockFixture) { f.principal.Views[1].Kind = "Contract" },
		"one observer lacks principal":   func(f *ContractBlockFixture) { delete(f.principal.Views[0].Principal, "selfV1") },
		"own outgoing stake":             func(f *ContractBlockFixture) { x := int64(1); f.principal.Views[0].Principal["outgoingV2"] = &x },
		"incoming legacy stake":          func(f *ContractBlockFixture) { x := int64(1); f.principal.Views[0].Principal["incomingV1"] = &x },
		"loss of old clock":              func(f *ContractBlockFixture) { f.principal.Views[0].LastEnergyMS = f.ParentHeader.Timestamp },
		"duplicate observation":          func(f *ContractBlockFixture) { f.principal.Views[1].Source = f.principal.Views[0].Source },
		"wrong fork":                     func(f *ContractBlockFixture) { f.principal.Views[0].Target.Timestamp += 3000 },
		"not surveyed protocol":          func(f *ContractBlockFixture) { f.principal.Views[0].After.Version = 40 },
		"different history scope": func(f *ContractBlockFixture) {
			f.principal.Query = strings.Replace(f.principal.Query, "only_from=true", "only_to=true", 1)
		},
		"incomplete history":    func(f *ContractBlockFixture) { *f.principal.HasNext = true },
		"missing page terminal": func(f *ContractBlockFixture) { f.principal.HasNext = nil },
		"missing row":           func(f *ContractBlockFixture) { f.principal.Rows = f.principal.Rows[:len(f.principal.Rows)-1] },
		"last duplicated":       func(f *ContractBlockFixture) { x := f.principal.Rows; x[len(x)-1] = x[len(x)-2] },
		"foreign owner signature": func(f *ContractBlockFixture) {
			f.principal.Rows[3].Tx.Signatures = slices.Clone(f.Block.Transactions[5].Signatures)
		},
		"truncated signed bytes":            func(f *ContractBlockFixture) { f.principal.Rows[4].Tx.RawDataHex += "00" },
		"future row":                        func(f *ContractBlockFixture) { f.principal.Rows[len(f.principal.Rows)-1].Timestamp += 86_400_000 },
		"target outcome slipped into input": func(f *ContractBlockFixture) { f.principal.Rows[0].Tx.Ret = f.Block.Transactions[125].Ret },
		"parent balance conflict":           func(f *ContractBlockFixture) { *f.principal.Balances[0].Balance++ },
		"wrong parent query":                func(f *ContractBlockFixture) { f.principal.BalanceQuery.Block.Number-- },
		"earlier native touch":              func(f *ContractBlockFixture) { f.wire.Trace.Txs[0].Operation[0].Address = f.principal.Owner },
		"origin alone may fund": func(f *ContractBlockFixture) {
			f.PreState.Accounts["41a614f803b6fd780986a42c78ec9c7f77e6ded13c"].Contract.ConsumeUserResourcePercent = 0
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := loadPrincipal(t)
			damage(f)
			if b, e := f.HistoricalZeroBudget(); e == nil || b != nil {
				t.Fatalf("accepted broken input: %+v", b)
			}
		})
	}
}

// Isolate the exclusion that matters: the extra row has a *valid owner
// signature*. Reject a withdrawal for its effect, not because its bytes are bad.
func TestMainnetContractBlockFaultOwnerHistoryWithdrawal(t *testing.T) {
	f := loadPrincipal(t)
	h := f.principal
	signer, e := crypto.NewBlockSignerHex(strings.Repeat("01", 32))
	if e != nil {
		t.Fatal(e)
	}
	who, e := address.FromBytes(signer.Address())
	if e != nil {
		t.Fatal(e)
	}
	through := max(h.Views[0].After.Timestamp, h.Views[1].After.Timestamp)
	h.Query = strings.Replace(h.Query, "THWJ4Hm5mEdn7ap39tyn39rKJeUZG4gshd", who.Base58(), 1)
	signed := func(kind core.Transaction_Contract_ContractType, msg proto.Message, ts int64) TxFixture {
		a, e := anypb.New(msg)
		if e != nil {
			t.Fatal(e)
		}
		raw, e := proto.Marshal(&core.TransactionRaw{Timestamp: ts, Contract: []*core.Transaction_Contract{{Type: kind, Parameter: a}}})
		if e != nil {
			t.Fatal(e)
		}
		hash := sha256.Sum256(raw)
		sig, e := signer.Sign(hash[:])
		if e != nil {
			t.Fatal(e)
		}
		return TxFixture{TxID: hex.EncodeToString(hash[:]), RawDataHex: hex.EncodeToString(raw), Signatures: []string{hex.EncodeToString(sig)}}
	}
	ms := f.Block.Timestamp
	first := signed(core.Transaction_Contract_TriggerSmartContract, &core.TriggerSmartContract{OwnerAddress: who.Bytes()}, ms)
	h.TxID = first.TxID
	f.Block.Transactions[h.Index] = first
	h.PageSize = 2
	for _, v := range []struct {
		kind     core.Transaction_Contract_ContractType
		msg      proto.Message
		canBound bool
	}{
		{core.Transaction_Contract_TransferAssetContract, &core.TransferAssetContract{OwnerAddress: who.Bytes()}, true},
		{core.Transaction_Contract_UnfreezeBalanceContract, &core.UnfreezeBalanceContract{OwnerAddress: who.Bytes()}, false},
		{core.Transaction_Contract_UnfreezeBalanceV2Contract, &core.UnfreezeBalanceV2Contract{OwnerAddress: who.Bytes()}, false},
	} {
		h.Rows = []indexedSignedTx{{first, f.Block.Number, ms}, {signed(v.kind, v.msg, ms+3000), f.Block.Number + 1, ms + 3000}}
		e = h.checkHistory(f, who, through)
		if (e == nil) != v.canBound || (!v.canBound && !strings.Contains(e.Error(), "principal-changing")) {
			t.Fatalf("%s: %v", v.kind, e)
		}
	}
}
