package differential

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/node"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// All twelve payers and twelve recipients have exactly one Transfer touch
// apiece in the signed block. No result or energy bill selects these IDs.
var singleTransfers = []int{9, 169, 213, 215, 225, 260, 297, 386, 424, 521, 523, 549}

// Removing an independent transaction must not affect the remaining
// executions, in contrast to the repeat-sender and shared-recipient cases.
func TestMainnetContractBlockSingleIsolation(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	all := f.Scope.ContractTxIDs
	for _, index := range singleTransfers {
		id := f.Block.Transactions[index].TxID
		pos := slices.Index(all, id)
		if pos < 0 {
			t.Fatalf("independent signed transfer %d missing from Manager scope", index)
		}
		f.Scope.ContractTxIDs = slices.Delete(slices.Clone(all), pos, pos+1)
		r, err := node.SignoffContractBlock(f)
		if err != nil {
			t.Fatal(err)
		}
		if r.Checked != 71 || r.Matched != 71 || len(r.Divergences) != 0 || !slices.Contains(r.SkippedContractTxIDs, id) {
			t.Fatalf("omitting independent transfer %d changed the remaining executions", index)
		}
	}
}

// 386 is a first-day address with an earlier 100 USDT credit. 215 has
// exactly one token base unit. 213 has a known zero. Only crossing zero
// changes the SSTORE price; a lost unit always changes the actual write.
func TestMainnetContractBlockSingleBalances(t *testing.T) {
	const token = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	for _, tc := range []struct {
		index           int
		receiver        string
		initial, amount int64
		probes          []int64
	}{
		{213, "TBZQmcqe3wmteXaH2Q1xuNHn1HKQHdRsLf", 0, 75_300_000, []int64{0, 1}},
		{215, "TS7N1bRFV2VMaopQa93xrnGSNoaQSedTfx", 1, 160_000_000, []int64{0, 1, 2}},
		{386, "TDcBaE9iGB8r6N2vB7kQyDVeD4hLf8nAZs", 100_000_000, 1_415_000_000, []int64{0, 99_999_999, 100_000_000, 100_000_001}},
	} {
		t.Run(fmt.Sprint(tc.index), func(t *testing.T) {
			f, err := replay.LoadContractBlock("testdata/contract_block.json")
			if err != nil {
				t.Fatal(err)
			}
			recipient, err := address.FromBase58(tc.receiver)
			if err != nil {
				t.Fatal(err)
			}
			slot := holderSlot(recipient)
			words := f.PreState.Accounts[token].Storage
			id := f.Block.Transactions[tc.index].TxID
			if words[slot] != fmt.Sprintf("%064x", tc.initial) || f.Receipts[id].StorageWrites[token][slot] != fmt.Sprintf("%064x", tc.initial+tc.amount) {
				t.Fatal("missing pre-target credit or signed addition")
			}
			for _, value := range tc.probes {
				words[slot] = fmt.Sprintf("%064x", value)
				r, err := node.SignoffContractBlock(f)
				if err != nil {
					t.Fatal(err)
				}
				var price, storage bool
				for _, d := range r.Divergences {
					if d.TxID != id {
						t.Fatalf("another transaction depends on the credit: %+v", d)
					}
					switch d.Field {
					case "storageWrites":
						storage = true
					case "baseEnergy":
						if value == 0 && d.Got != "29650" || value != 0 && d.Got != "14650" {
							t.Fatalf("unexpected recipient price: %+v", d)
						}
						price = true
					default:
						t.Fatalf("unexpected effect of changing recipient balance: %+v", d)
					}
				}
				want := 72
				if value != tc.initial {
					want--
				}
				if r.Checked != 72 || r.Matched != want || price != ((value == 0) != (tc.initial == 0)) || storage != (value != tc.initial) {
					t.Fatalf("balance %d: matched %d; pricing mismatch %t; storage mismatch %t", value, r.Matched, price, storage)
				}
				t.Logf("balance %d: %d/72 matched, pricing mismatch=%t storage mismatch=%t", value, r.Matched, price, storage)
			}
			delete(words, slot)
			r, err := node.SignoffContractBlock(f)
			if err == nil || !strings.Contains(err.Error(), slot) || r == nil || r.Matched != 0 {
				t.Fatalf("missing receiver balance was not rejected: %v", err)
			}
		})
	}
}

// A full-day index can close exactly even if it uses a target transaction
// to explain a missing prior balance. Pin the separate, earlier cutoff.
func TestMainnetContractBlockFirstDayCutoff(t *testing.T) {
	raw, err := os.ReadFile("testdata/contract_block_singles_holders.json")
	if err != nil {
		t.Fatal(err)
	}
	var m holderLedger
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	const target int64 = 1790157951000
	var seen int
	for _, s := range m.Holders {
		if s.FirstDay == nil {
			continue
		}
		seen++
		if s.Address != "TDcBaE9iGB8r6N2vB7kQyDVeD4hLf8nAZs" || !s.matchesPrefix(m.Token, target) ||
			len(s.FirstDay.Transfers) != 3 || len(s.BeforeTarget.Transfers) != 1 ||
			s.BeforeTarget.Transfers[0].Amount != "100000000" ||
			s.BeforeTarget.Transfers[0].Timestamp != 1790157366000 {
			t.Fatal("missing independent first-day history")
		}
		if s.matchesPrefix(m.Token, target-1) || s.matchesPrefix(m.Token, target+1) {
			t.Fatal("unbound history cutoff")
		}
		original := s.BeforeTarget
		for _, change := range []func(*holderHistory){
			func(x *holderHistory) { x.HasNext = nil },
			func(x *holderHistory) { more := true; x.HasNext = &more },
			func(x *holderHistory) { x.PageSize = nil },
			func(x *holderHistory) { x.Transfers[0].Amount = "0" },
			func(x *holderHistory) { x.Transfers[0].TxID = s.FirstDay.Transfers[1].TxID },
			func(x *holderHistory) { x.Transfers[0].Timestamp = target },
			func(x *holderHistory) {
				two := 2
				x.PageSize = &two
				x.Transfers = append(x.Transfers, s.FirstDay.Transfers[1])
			},
		} {
			clone := *original
			clone.Transfers = slices.Clone(original.Transfers)
			change(&clone)
			s.BeforeTarget = &clone
			if s.matchesPrefix(m.Token, target) {
				t.Fatal("changed first-day proof accepted")
			}
		}
	}
	if seen != 1 {
		t.Fatalf("unexpected first-day accounts: %d", seen)
	}
}
