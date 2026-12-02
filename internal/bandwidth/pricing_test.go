package bandwidth

import (
	"bytes"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func TestBandwidthNeverMixesInsufficientPools(t *testing.T) {
	p := DefaultParams()
	p.FreeNetLimit = 100
	p.TotalNetLimit = 90
	p.TotalNetWeight = 1
	p.TransactionFee = 1000
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}
	for _, c := range []struct {
		size           int
		net, free, fee int64
	}{{89, 89, 0, 0}, {90, 90, 0, 0}, {91, 0, 91, 0}, {100, 0, 100, 0}, {101, 0, 0, 101000}} {
		r := testPlan(t, c.size, a, 0, p)
		if r.NetUsed != c.net || r.FreeNetUsed != c.free || r.NetFee != c.fee {
			t.Errorf("%d bytes: %+v, want net/free/burn=%d/%d/%d", c.size, r, c.net, c.free, c.fee)
		}
	}
	// Burning must not decay a stored counter while keeping its old timestamp.
	a.FreeNetUsage = 75
	a.NetUsage = 60
	a.LatestConsumeTime = 1
	a.LatestConsumeFreeTime = 1
	const headMS = 51 * 3000
	old := proto.Clone(a).(*core.Account)
	old.LatestOprationTime = headMS // Java stamps the operation, not either unused pool.
	ApplyWithParams(a, testPlan(t, 101, a, headMS, p), headMS, p)
	if !proto.Equal(old, a) {
		t.Fatal("burn changed unspent bandwidth windows")
	}
}

func TestBandwidthWireSizeReservesResultWithoutMutatingLeaf(t *testing.T) {
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TransferContract}}}, Signature: [][]byte{bytes.Repeat([]byte{9}, 65)}, Ret: []*core.Transaction_Result{{ContractRet: core.Transaction_Result_REVERT}}}
	old := proto.Clone(tx).(*core.Transaction)
	bare := proto.Clone(tx).(*core.Transaction)
	bare.Ret = nil
	for _, in := range []*core.Transaction{tx, bare} {
		got, e := BillableSize(in, true)
		if e != nil || got != proto.Size(bare)+64 {
			t.Fatal(got, e)
		}
		raw, e := BillableSize(in, false)
		if e != nil || raw != proto.Size(in) {
			t.Fatal(raw, e)
		}
	}
	if !proto.Equal(old, tx) {
		t.Fatal("mutated block-committed ret")
	}
}

func TestActivationRateRequiresWholeStake(t *testing.T) {
	p := DefaultParams()
	p.TotalNetLimit = 536
	p.TotalNetWeight = 1
	a := &core.Account{Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}}}
	for _, x := range []struct {
		size       int
		units, fee int64
	}{{267, 534, 0}, {268, 536, 0}, {269, 0, 100000}} {
		c, e := ActivationCharge(x.size, 2, 100000, a, 0, p)
		if e != nil || c.Size != x.size || c.NetUsed != x.units || c.FreeNetUsed != 0 || c.NetFee != x.fee {
			t.Fatalf("size %d: %+v %v", x.size, c, e)
		}
	}
}
