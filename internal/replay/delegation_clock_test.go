package replay

import (
	"path/filepath"
	"testing"
)

func TestMainnetContractBlockDelegationClocks(t *testing.T) {
	path := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	load := func() *ContractBlockFixture {
		f, e := LoadContractBlock(path)
		if e != nil {
			t.Fatal(e)
		}
		return f
	}
	f := load()
	b, e := f.Block.Build()
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Block.Check(b); e != nil {
		t.Fatal(e)
	}
	a, e := f.AuditDelegations(b)
	if e != nil {
		t.Fatal(e)
	}
	if a.Grants != 95 || a.Recalls != 64 || a.EnergyRecalls != 52 || a.BandwidthRecalls != 12 || a.Receivers != 57 || a.Lanes != 64 || len(a.Retained) != 5 {
		t.Fatalf("incorrect historical coverage: %+v", a)
	}
	for i, n := range []int{20, 115, 353, 435, 473} {
		q := a.Retained[i]
		if q.Resource != "ENERGY" || len(q.Indices) != 1 || q.Indices[0] != n || q.Slot != 596719316 {
			t.Fatal(q)
		}
	}
	who := a.Retained[0].Address
	for name, damage := range map[string]func(*recallHistory){
		"lost primary":         func(h *recallHistory) { delete(h.Views[0].Accounts, who) },
		"omitted second exact": func(h *recallHistory) { delete(h.Views[1].Accounts, who) },
		"same endpoint":        func(h *recallHistory) { h.Views[1].Source = h.Views[0].Source },
		"changed anchor":       func(h *recallHistory) { h.Views[0].Before.Timestamp++ },
		"older clock":          func(h *recallHistory) { *h.Views[1].Accounts[who].EnergyLastMS -= 3000 },
		"partial row": func(h *recallHistory) {
			r := h.Views[0].Accounts[who]
			r.BandwidthLastMS = nil
			h.Views[0].Accounts[who] = r
		},
		"wrong units":              func(h *recallHistory) { *h.Views[1].Accounts[who].EnergyLastMS /= 3000 },
		"changed account identity": func(h *recallHistory) { *h.Views[1].Accounts[who].CreateTime += 3000 },
	} {
		t.Run(name, func(t *testing.T) {
			g := load()
			damage(g.delegations)
			if _, e := g.AuditDelegations(b); e == nil {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
	// A newer second observation can advance legitimately. It is not evidence
	// of the historical value and must be counted as inconclusive, NOT matched.
	*f.delegations.Views[1].Accounts[who].EnergyLastMS += 3000
	a, e = f.AuditDelegations(b)
	if e != nil || len(a.Retained) != 4 {
		t.Fatalf("advanced clock promoted to exact: %+v %v", a, e)
	}
}
