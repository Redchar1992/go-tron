package vmoracle

import (
	"encoding/hex"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/node"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestMainnetContractBlockSweepCapacity(t *testing.T) {
	// A different account at 538 could not pay this from 6,752 TRX at 9.5.
	// Leave one energy for rounding: require > 64,145, never >=.
	for _, x := range []struct {
		usage int64
		valid bool
	}{{64144, false}, {64145, false}, {64146, true}, {64285, true}} {
		n, e := sweepCapacity(6_752_000_000, x.usage, 7_593_000_000)
		if (e == nil) != x.valid || x.valid && n != 72133 {
			t.Fatalf("usage=%d, n=%d err=%v", x.usage, n, e)
		}
	}
	for _, x := range []struct{ sun, capacity int64 }{{7_592_999_999, 72124}, {7_593_000_000, 72133}, {7_593_000_001, 72133}} {
		if got, err := sweepCapacity(6_752_000_000, 64285, x.sun); err != nil || got != x.capacity {
			t.Fatalf("%d: %d, %v", x.sun, got, err)
		}
	}
	for _, bad := range []int64{-1, 0, math.MaxInt64} {
		if _, err := sweepCapacity(bad, 64285, 7593000000); err == nil {
			t.Fatal("accepted invalid control stake")
		}
		if _, err := sweepCapacity(6752000000, 64285, bad); err == nil {
			t.Fatal("accepted invalid granted stake")
		}
	}
}

// A wrong denominator, time boundary or intervention invalidates the
// inference even if all transfers would still succeed in a funded model.
func TestMainnetContractBlockSweepRejectsUnboundHistory(t *testing.T) {
	x := verifiedApprovalInterval(t)
	_, history := readContractHistory(t)
	calls, e := signedSweeps(x.fixture)
	if e != nil {
		t.Fatal(e)
	}
	actions := verifyApprovalActions(t, x)
	ev, balances := readSweeps(t)
	if _, err := sweepGrants(x, calls, ev, actions); err != nil {
		t.Fatal(err)
	}
	// Change a single independent fact before each check. No credential or
	// historical state can be inferred by observing the sweep receipts.
	for _, name := range []string{"no birth", "earlier birth", "later birth", "foreign block", "missing page", "foreign internal payer", "unstake", "unknown calibration source", "sponsor"} {
		t.Run(name, func(t *testing.T) {
			ev, _ := readSweeps(t)
			evidence := maps.Clone(actions)
			ref := &x.windows[6].Infos[sweepControl].Receipt
			saved := *ref
			defer func() { *ref = saved }()
			switch name {
			case "no birth":
				ev.Births = ev.Births[:1]
			case "earlier birth":
				ev.Births[0].Created--
			case "later birth":
				ev.Births[1].Created++
			case "foreign block":
				ev.Block.BlockID = x.fixture.Block.BlockID
			case "missing page":
				ev.Actions.Pages = nil
			case "unknown calibration source":
				ref.Stake--
			case "sponsor":
				ref.Origin = 1
			default:
				changed := false
				for id, a := range evidence {
					if a.Root == x.fixture.Block.Transactions[443].TxID {
						if name == "unstake" {
							a.Note = "unfreezeBalanceV2"
						} else {
							a.To = calls[0].tx.Owner
						}
						evidence[id], changed = a, true
						break
					}
				}
				if !changed {
					t.Fatal("missing nested control")
				}
			}
			if _, err := sweepGrants(x, calls, ev, evidence); err == nil {
				t.Fatal("accepted changed history")
			}
		})
	}
	for _, kind := range []string{"guard", "missing total", "unobserved", "duplicate", "positive", "absent balance"} {
		t.Run(kind, func(t *testing.T) {
			data := ev
			data.Guards = slices.Clone(ev.Guards)
			known := maps.Clone(balances)
			switch kind {
			case "guard":
				data.Guards = data.Guards[1:]
			case "missing total":
				data.Guards[1].Response.Total = nil
			case "unobserved":
				data.Guards[1].Response.Data = nil
			case "duplicate":
				data.Guards[2] = data.Guards[1]
			case "positive":
				data.Guards[0].Response.Data = nil
			case "absent balance":
				delete(known, calls[0].tx.Owner)
			}
			if _, e := sweepWords(calls, data, known, history); e == nil {
				t.Fatal("unbound guard or amount")
			}
		})
	}
	for _, kind := range []string{"signature", "wire", "identity", "selected"} {
		t.Run(kind, func(t *testing.T) {
			temp := *x.fixture
			temp.Block.Transactions = slices.Clone(temp.Block.Transactions)
			row := &temp.Block.Transactions[calls[0].index]
			switch kind {
			case "signature":
				row.Signatures = nil
			case "wire":
				row.RawDataHex = "00"
			case "identity":
				row.TxID = calls[1].tx.TxID
			case "selected":
				temp.Scope.ContractTxIDs = []string{row.TxID}
			}
			if _, err := signedSweeps(&temp); err == nil {
				t.Fatal("accepted invalid sweep identity")
			}
		})
	}
}

func TestMainnetContractBlockSweepIsolation(t *testing.T) {
	b := verifiedSweepBatch(t)
	const controlFactor = 34000 // only for this state-dependency probe
	for _, i := range []int{0, 30, 61} {
		f := b.modeledManager(t, controlFactor)
		id := b.calls[i].tx.TxID
		f.Scope.ContractTxIDs = slices.DeleteFunc(f.Scope.ContractTxIDs, func(s string) bool { return s == id })
		r, e := node.SignoffContractBlock(&f)
		later := b.calls[i+1:]
		if e != nil || r.Checked != 133 || r.Matched != 133-len(later) || len(r.Divergences) != len(later) {
			t.Fatalf("omit %d: wrong dependent count: %v", i, e)
		}
		for n, d := range r.Divergences {
			if d.TxID != later[n].tx.TxID || d.Field != "storageWrites" {
				t.Fatalf("nonlocal difference: %+v", d)
			}
		}
		t.Logf("omit sweep #%d: exactly %d later recipient-write mismatches", b.calls[i].index, len(later))
	}
	who, _ := hex.DecodeString(b.calls[0].tx.Owner)
	a, _ := address.FromBytes(who)
	for _, slot := range []string{sweepSlot(sweepRecipient), sweepSlot(a.Hex()), blacklistSlot(a)} {
		f := b.modeledManager(t, controlFactor)
		delete(f.PreState.Accounts[historicalUSDT].Storage, slot)
		r, e := node.SignoffContractBlock(&f)
		if e == nil || !strings.Contains(e.Error(), slot) || r == nil || r.Matched != 0 {
			t.Fatalf("missing word %s did not stop verification: %v", slot, e)
		}
	}
}

func TestMainnetContractBlockSweepPrincipal(t *testing.T) {
	addr, _ := hex.DecodeString(sweepSource)
	recv, _ := hex.DecodeString("4152eba937aec1f90cbf618db2d6510961c1f5bdb5")
	for _, resource := range []core.ResourceCode{core.ResourceCode_ENERGY, core.ResourceCode_BANDWIDTH} {
		principal := int64(7593000000)
		if resource == core.ResourceCode_BANDWIDTH {
			principal = 238000000
		}
		for _, delta := range []int64{-1, 0, 1} {
			for _, locked := range []bool{false, true} {
				for _, src := range [][]byte{addr, recv} {
					g := &core.DelegateResourceContract{OwnerAddress: src, ReceiverAddress: recv, Resource: resource, Balance: principal + delta, Lock: locked}
					credits := sweepCredits{map[string]bool{}, map[string]bool{}}
					ok := delta == 0 && !locked && hex.EncodeToString(src) == sweepSource
					if (credits.add(g) == nil) != ok {
						t.Fatalf("incorrect acceptance of %+v", g)
					}
					if ok && credits.add(g) == nil {
						t.Fatal("duplicate grant inflated quota")
					}
				}
			}
		}
	}
}
