package replay

import (
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func TestMainnetContractBlockHeaderAdmission(t *testing.T) {
	f, err := LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.SignedBlock()
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.AuditHeaderAdmission(b)
	if err != nil {
		t.Fatal(err)
	}
	if a == nil || a.TAPOSMatched != 556 || a.AncestorHeaders != 1129 || a.DistinctReferences != 27 || a.OldestHeight != 86494079 || !a.SignatureMatchesDeclaredWitness || a.WitnessDigest != "13f496ff70c27cc0b6a608a53f567089b3792c7124280028ca61273a5c7a4eeb" {
		t.Fatalf("wrong archive coverage: %+v", a)
	}
	id, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}
	if crypto.VerifyTransactionSignature(id, b.BlockHeader.WitnessSignature, b.BlockHeader.RawData.WitnessAddress) {
		t.Fatal("lookup ID verified as signing digest")
	}
	p, err := f.ParentHeader.CapturedHeader()
	if err != nil {
		t.Fatal(err)
	}
	rules := consensus.Rules{RequireSignature: true, VerifySignature: crypto.VerifyTransactionSignature}
	if err = rules.ValidateChild(&core.Block{BlockHeader: p}, b, time.Time{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		change func(*headerEvidence, *core.Block)
	}{
		{"stale branch", func(h *headerEvidence, _ *core.Block) { h.Headers[415].BlockID = h.Headers[416].BlockID }},
		{"unreferenced interior header data", func(h *headerEvidence, _ *core.Block) { h.Headers[415].Timestamp-- }},
		{"truncated", func(h *headerEvidence, _ *core.Block) { h.Headers = h.Headers[:len(h.Headers)-1] }},
		{"extra", func(h *headerEvidence, _ *core.Block) { h.Headers = append(h.Headers, h.Headers[len(h.Headers)-1]) }},
		{"unrelated witness bytes", func(_ *headerEvidence, b *core.Block) { b.BlockHeader.WitnessSignature[0] ^= 1 }},
		{"body changed but references intact", func(_ *headerEvidence, b *core.Block) { b.Transactions[1].Signature[0][1] ^= 1 }},
		{"wrong source", func(h *headerEvidence, _ *core.Block) { h.Signatures[1].Source = h.Signatures[0].Source }},
		{"disagreeing solid capture", func(h *headerEvidence, _ *core.Block) { h.Signatures[1].Signature = strings.Repeat("00", 65) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := *f
			h := *f.headers
			h.Headers = append([]BlockFixture(nil), h.Headers...)
			h.Signatures = append(h.Signatures[:0:0], h.Signatures...)
			g.headers = &h
			copyB := proto.Clone(b).(*core.Block)
			c.change(&h, copyB)
			if _, err := g.AuditHeaderAdmission(copyB); err == nil {
				t.Fatal("inconsistent admission evidence accepted")
			}
		})
	}
}
