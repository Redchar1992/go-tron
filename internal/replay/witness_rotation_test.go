package replay

import (
	"encoding/hex"
	"testing"
)

func TestMainnetContractBlockWitnessRotation(t *testing.T) {
	f, e := LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.SignedBlock()
	if e != nil {
		t.Fatal(e)
	}
	a, e := f.AuditHeaderAdmission(b)
	if e != nil {
		t.Fatal(e)
	}
	if a == nil || a.Rotation == nil {
		t.Fatal("no independently inferred rotation")
	}
	r := a.Rotation
	raw, e := hex.DecodeString(r.RawHex)
	if e != nil || len(raw) != 567 || r.FirstCalibration != 86494080 || r.LastCalibration != 86494106 || r.HeldOut != 1102 || r.TargetIndex != 12 || hex.EncodeToString(raw[12*21:13*21]) != f.Block.WitnessAddress {
		t.Fatal("wrong historical rotation", r)
	}
	t.Logf("first 27 producers fix 27 seats; %d held-out headers including target match; target seat %d", r.HeldOut, r.TargetIndex)
	rows := make([]BlockFixture, 0, len(f.headers.Headers)+1)
	for i := len(f.headers.Headers) - 1; i >= 0; i-- {
		rows = append(rows, f.headers.Headers[i])
	}
	rows = append(rows, f.Block)
	for _, n := range []int{54, 55, 56} {
		got, e := inferWitnessRotation(rows[:n])
		if (n == 54 && e == nil) || (n >= 55 && (e != nil || got.HeldOut != n-28)) {
			t.Fatalf("rotation of %d headers: %+v %v", n, got, e)
		}
	}
	for _, tc := range []struct {
		name string
		edit func([]BlockFixture)
	}{
		{"duplicate training witness", func(x []BlockFixture) { x[2].WitnessAddress = x[1].WitnessAddress }},
		{"rotated held-out witness", func(x []BlockFixture) { x[28].WitnessAddress = x[27].WitnessAddress }},
		{"missed production slot", func(x []BlockFixture) { x[38].Timestamp += 3000 }},
		{"target is never training", func(x []BlockFixture) { x[len(x)-1].WitnessAddress = x[len(x)-2].WitnessAddress }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := append([]BlockFixture(nil), rows...)
			tc.edit(bad)
			if _, e := inferWitnessRotation(bad); e == nil {
				t.Fatal("accepted invalid rotation")
			}
		})
	}
}
