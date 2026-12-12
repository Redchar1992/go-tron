package replay

import (
	"slices"
	"strings"
	"testing"
)

func TestMainnetContractBlockHistoryWindow(t *testing.T) {
	f, e := LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.SignedBlock()
	if e != nil {
		t.Fatal(e)
	}
	a, e := f.AuditHeaderAdmission(b)
	if e != nil || a == nil || a.HashHistory == nil {
		t.Fatalf("no rehashed history interval: %v", e)
	}
	h := a.HashHistory
	// Digests pinned from the original v37 writer with controlled backing rows.
	if h.First != 86487016 || h.Last != 86495207 || h.Headers != 8192 || h.Slot != 6438 || h.WrittenID != f.ParentHeader.BlockID ||
		h.PreviousID != "000000000527afe883aa25c01c32a3bd49e74938e699bf07d9ac3a4482710170" ||
		h.ParentDigest != "5764efd65daf006d957becb6981a6fe7680c269e6c752ec0e2c17a6761df3f6f" ||
		h.ChildDigest != "04b55b917070967ab4b6805f8e57d20e84fefbb58402609fa9c0a9a34cb63998" {
		t.Fatalf("wrong history ring %+v", h)
	}
	t.Logf("TIP-2935: %d headers; overwrite %s -> %s at %d (conditional on native installation)", h.Headers, h.PreviousID, h.WrittenID, h.Slot)
	for _, tc := range []struct {
		name string
		edit func(*hashHistoryEvidence)
	}{
		{"one short", func(x *hashHistoryEvidence) { x.Headers = x.Headers[:len(x.Headers)-1] }},
		{"one extra", func(x *hashHistoryEvidence) { x.Headers = append(x.Headers, x.Headers[0]) }},
		{"disconnected page", func(x *hashHistoryEvidence) { x.Headers[50].BlockID = x.Headers[51].BlockID }},
		{"altered interior", func(x *hashHistoryEvidence) { x.Headers[4010].WitnessAddress = "41" + strings.Repeat("aa", 20) }},
		{"altered timestamp", func(x *hashHistoryEvidence) { x.Headers[3].Timestamp = x.Headers[2].Timestamp }},
		{"altered root", func(x *hashHistoryEvidence) { x.Headers[5].TxTrieRoot = strings.Repeat("00", 32) }},
		{"foreign parent", func(x *hashHistoryEvidence) { x.Parent = x.Target }},
		{"foreign target", func(x *hashHistoryEvidence) { x.Target = x.Parent }},
		{"foreign contract", func(x *hashHistoryEvidence) {
			x.LaterObservations[0].Contract.Address = x.LaterObservations[0].Contract.Origin
		}},
		{"foreign source", func(x *hashHistoryEvidence) { x.Source = "file:///tmp" }},
		{"conflicting identity", func(x *hashHistoryEvidence) { x.LaterObservations[1].Runtime = "00" }},
		{"duplicate node", func(x *hashHistoryEvidence) { x.LaterObservations[1].Source = x.LaterObservations[0].Source }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := *f.hashHistory
			x.Headers = slices.Clone(x.Headers)
			x.LaterObservations = slices.Clone(x.LaterObservations)
			tc.edit(&x)
			g := *f
			g.hashHistory = &x
			if _, err := g.AuditHeaderAdmission(b); err == nil {
				t.Fatal("changed history was accepted")
			}
		})
	}

	// A valid deployment observation cannot enable an unapproved feature.
	for _, id := range []int{89, 107} {
		g, wire := *f, *f.wire
		wire.Proposals = slices.Clone(wire.Proposals)
		proposal := &wire.Proposals[id-1]
		if proposal.ID != id || proposal.State != "APPROVED" {
			t.Fatalf("expected active proposal %d", id)
		}
		proposal.State = "DISAPPROVED"
		g.wire = &wire
		if _, err := g.AuditHeaderAdmission(b); err == nil || !strings.Contains(err.Error(), "required governance") {
			t.Fatalf("inactive proposal %d: %v", id, err)
		}
	}
}
