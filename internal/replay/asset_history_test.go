package replay

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/resource"
)

// These assertions bind only the historical sponsorship lane. They do not read
// a TransferAsset receipt to decide whether an issuer or ordinary payer paid.
func TestMainnetContractBlockAssetHistory(t *testing.T) {
	path := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	f, err := LoadContractBlock(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.Block.Build()
	if err != nil {
		t.Fatal(err)
	}
	audit, p, _, err := f.AuditBandwidth(b)
	if err != nil {
		t.Fatal(err)
	}
	a := audit.AssetSponsorship
	if p.AssetIDActivationMS != 1546668000000 || a == nil || a.Transfers != 50 || a.SponsorExcluded != 50 || a.HistoricalLimitsDisabled != 37 || len(a.Assets) != 6 {
		t.Fatalf("scope/activation: %+v %d", a, p.AssetIDActivationMS)
	}
	counts := map[string]int{"1005118": 11, "1005127": 2, "1005163": 1, "1005190": 26, "1005193": 8, "1005200": 2}
	for _, r := range a.Assets {
		complete := r.AssetID != "1005118" && r.AssetID != "1005127"
		if counts[r.AssetID] != r.Transfers || r.CompleteIssuerHistory != complete || r.DisabledByHistoricalLimits != complete || !r.ExcludedByLaterSponsorClock {
			t.Fatal(r)
		}
	}
	type mutate func(*assetHistory)
	record := func(h *assetHistory, set func(*assetObservation)) {
		m := h.SolidViews[1].Records
		v := m["1005118"]
		set(&v)
		m["1005118"] = v
	}
	for name, m := range map[string]mutate{
		"absent observation":         func(h *assetHistory) { record(h, func(v *assetObservation) { v.Last = nil }) },
		"unrelated issue":            func(h *assetHistory) { record(h, func(v *assetObservation) { v.Start++ }) },
		"single source":              func(h *assetHistory) { h.SolidViews[1].Source = h.SolidViews[0].Source },
		"later fork":                 func(h *assetHistory) { h.SolidViews[1].Target.BlockID = h.Parent },
		"changed signed leaf":        func(h *assetHistory) { h.Issues[0].Tx.Ret[0].ContractRet = "REVERT" },
		"changed root path":          func(h *assetHistory) { h.Issues[0].Siblings[0] = strings.Repeat("00", 32) },
		"foreign ID":                 func(h *assetHistory) { h.Issues[0].Allocation[0].AssetIssueID = h.Issues[1].ID },
		"silently closed pagination": func(h *assetHistory) { *h.Issues[0].HasNext = false },
		"lost signed issuer call":    func(h *assetHistory) { s := &h.Issues[4]; s.CompleteRows = s.CompleteRows[1:] },
	} {
		t.Run(name, func(t *testing.T) {
			g, err := LoadContractBlock(path)
			if err != nil {
				t.Fatal(err)
			}
			m(g.assetEvidence)
			if _, err = g.auditAssetSponsorship(b, p); err == nil {
				t.Fatal("accepted damaged evidence")
			}
		})
	}
	for _, ahead := range []int64{0, 1} {
		slot := resource.HeadSlot(f.ParentHeader.Timestamp, 0) + ahead
		record(f.assetEvidence, func(v *assetObservation) { v.Last = &slot })
		weaker, err := f.auditAssetSponsorship(b, p)
		if err != nil || weaker.SponsorExcluded != 39 || weaker.HistoricalLimitsDisabled != 37 {
			t.Fatalf("crossed clock failed to withdraw 11 unsupported exclusions: %+v %v", weaker, err)
		}
	}
}
