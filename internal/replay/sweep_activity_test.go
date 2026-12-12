package replay

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMainnetContractBlockRecoveryPin(t *testing.T) {
	p := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	var raw struct{ EnergyActivitySHA256 string }
	data, e := os.ReadFile(p)
	if e != nil || json.Unmarshal(data, &raw) != nil || raw.EnergyActivitySHA256 != "961543cb152a4c37d2212eeb7cb59ac4658264337259c52524ec8e2a31d8deb6" {
		t.Fatalf("no authenticated recovery window in target: %v", e)
	}
}

func TestMainnetContractBlockRecoveryCoverage(t *testing.T) {
	path := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	f, e := LoadContractBlock(path)
	if e != nil {
		t.Fatal(e)
	}
	r, e := f.AuditEnergyActivity(path)
	if e != nil {
		t.Fatal(e)
	}
	if r == nil || r.First != 86466408 || r.ParentSlot != 596719316 || r.Headers != 28800 || r.NoRecentWriter != 44 || len(r.Payers) != 62 || r.Triggers != 84 || r.Recalls != 85 || r.Grants != r.Recalls+62 || r.Proofs != r.Grants+r.Recalls+r.Triggers {
		t.Fatalf("wrong unfiltered activity: %+v", r)
	}
	totals := map[int]int{253: 4, 305: 33, 406: 1, 394: 5, 413: 12, 378: 7, 383: 6, 265: 3, 276: 1, 267: 3, 329: 1, 273: 1, 274: 2, 247: 1, 227: 1, 306: 1, 360: 1, 399: 1}
	for _, p := range r.Payers {
		if p.Triggers != totals[p.Index] || p.GrantSun != 7593000000 || p.Index == 305 && p.LastRecallSlot != 596718666 || p.Index == 413 && p.LastRecallSlot != 596718648 {
			t.Fatalf("payer %d has incorrect grants or clock", p.Index)
		}
		if p.LastRecallSlot != 0 && p.LastRecallSlot != p.Rounds[len(p.Rounds)-1].RecallSlot {
			t.Fatal("wrong final recall")
		}
	}
	t.Logf("bound %d parent headers, %d grant / %d recall / %d previous call branches; %d without indexed writers; no parent stocks supplied", r.Headers, r.Grants, r.Recalls, r.Triggers, r.NoRecentWriter)
	pin := f.EnergyActivitySHA256
	f.EnergyActivitySHA256 = strings.Repeat("0", 64)
	if _, e = f.AuditEnergyActivity(path); e == nil {
		t.Fatal("unbound companion")
	}
	f.EnergyActivitySHA256 = ""
	if a, e := f.AuditEnergyActivity(path); a != nil || e != nil {
		t.Fatal("legacy inputs should have no coverage")
	}
	f.EnergyActivitySHA256 = pin
	var v energyHistory
	if e := readBoundEvidence(path, ".energy-activity.json.gz", pin, &v); e != nil {
		t.Fatal(e)
	}
	h, e := v.headers(f)
	if e != nil {
		t.Fatal(e)
	}
	for _, test := range []string{"first", "last", "middle", "short", "long", "parent"} {
		t.Run(test, func(t *testing.T) {
			x := v
			x.PackedHeaders = bytes.Clone(v.PackedHeaders)
			switch test {
			case "first":
				x.PackedHeaders[0] ^= 1
			case "last":
				x.PackedHeaders[len(x.PackedHeaders)-1] ^= 1
			case "middle":
				x.PackedHeaders[len(x.PackedHeaders)/2+41] ^= 1
			case "parent":
				x.EarlierParent = strings.Repeat("0", 64)
			case "short":
				x.PackedHeaders = x.PackedHeaders[:len(x.PackedHeaders)-1]
			case "long":
				x.PackedHeaders = append(x.PackedHeaders, 0)
			}
			if _, e := x.headers(f); e == nil {
				t.Fatal("unbound history chain")
			}
		})
	}
	// Use a fresh copy for each mutation, without resealing a modified file.
	original, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	for _, test := range []string{
		"payer count", "duplicate payer", "wrong query", "earlier boundary", "missing cursor",
		"owner", "foreign index", "signature", "raw hash", "omitted payment", "missing usage digest",
		"disagreeing indexes", "hidden energy", "wrong position", "sibling", "count", "ret",
		"missing recall", "missing grant", "missing unused round", "false empty", "missing internal field",
		"activity gap", "activity hash", "substituted event position", "old target", "late time",
		"earlier time", "unfunded trigger",
	} {
		t.Run(test, func(t *testing.T) {
			var x energyHistory
			if err := json.Unmarshal(original, &x); err != nil {
				t.Fatal(err)
			}
			k := slices.IndexFunc(x.Accounts, func(a activityAccount) bool { return a.Index == 305 })
			a := &x.Accounts[k]
			j := slices.IndexFunc(a.Rows, func(r activityRow) bool { return r.Usage != nil })
			c := &a.Rows[j]
			switch test {
			case "payer count":
				x.Accounts = x.Accounts[:61]
			case "duplicate payer":
				x.Accounts[1] = x.Accounts[0]
			case "wrong query":
				a.Query += "&only_to=true"
			case "earlier boundary":
				a.Older.Number = h[0].Number
			case "missing cursor":
				a.HasNext = nil
			case "owner":
				a.Owner = x.Accounts[0].Owner
			case "foreign index":
				a.Index++
			case "signature":
				c.Tx.Signatures = nil
			case "raw hash":
				c.Tx.TxID = strings.Repeat("f", 64)
			case "omitted payment":
				c.Usage = nil
			case "missing usage digest":
				x.Activity[0].ChargesSHA256 = ""
			case "disagreeing indexes":
				*c.Usage.Total++
				*c.Usage.Stake++
			case "hidden energy":
				*c.Usage.Fee = 1
			case "wrong position":
				c.Proof.Position++
			case "sibling":
				c.Proof.Siblings[0] = strings.Repeat("0", 64)
			case "count":
				c.Proof.Count = c.Proof.Position
			case "ret":
				c.Tx.Ret[0].ContractRet = "FAILED"
			case "missing recall", "missing grant", "unfunded trigger":
				ix := -1
				for z, row := range a.Rows {
					if row.Proof == nil || row.Usage != nil {
						continue
					}
					if test == "unfunded trigger" {
						ix = z
						break
					}
					if test == "missing recall" && row.Number == 86494558 {
						ix = z
						break
					}
					if test == "missing grant" && row.Number == 86495201 {
						ix = z
						break
					}
				}
				if ix < 0 {
					t.Fatal("no eligible row to mutate")
				}
				a.Rows = slices.Delete(a.Rows, ix, ix+1)
			case "missing unused round":
				n := len(a.Rows)
				a.Rows = slices.DeleteFunc(a.Rows, func(row activityRow) bool {
					return row.Proof != nil && (row.Number == 86470588 || row.Number == 86470596)
				})
				if len(a.Rows) != n-2 {
					t.Fatal("no uncharged grant pair")
				}
			case "false empty":
				x.Activity[0].Calls = nil
			case "missing internal field":
				x.Activity[0].InternalHits = nil
			case "activity gap":
				x.Activity[1].First++
			case "activity hash":
				x.Activity[0].Calls[0].TxID = strings.Repeat("a", 64)
			case "substituted event position":
				*c.EventPosition++
			case "old target":
				a.TxID = c.Tx.TxID
			case "late time":
				a.Older.Timestamp = h[0].Timestamp
			case "earlier time":
				c.Number--
			}
			if _, e := x.audit(f, h); e == nil {
				t.Fatal("accepted substituted evidence")
			}
		})
	}
}
