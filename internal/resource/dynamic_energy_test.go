package resource

import "testing"

func TestContractEnergyCatchUp(t *testing.T) {
	p := DynamicEnergyParams{CurrentCycle: 7, Threshold: 10, IncreaseFactor: 2000, MaxFactor: 34000}
	for _, tc := range []struct {
		name        string
		state, want ContractEnergyState
	}{
		{"same cycle", ContractEnergyState{11, 10000, 7}, ContractEnergyState{11, 10000, 7}},
		{"uninitialized", ContractEnergyState{11, 10000, 0}, ContractEnergyState{0, 0, 7}},
		{"future cycle", ContractEnergyState{11, 10000, 8}, ContractEnergyState{0, 0, 7}},
		{"below threshold", ContractEnergyState{9, 10000, 6}, ContractEnergyState{0, 9000, 7}},
		{"at threshold", ContractEnergyState{10, 10000, 6}, ContractEnergyState{0, 9000, 7}},
		{"above threshold", ContractEnergyState{11, 10000, 6}, ContractEnergyState{0, 14000, 7}},
		{"increase then decay", ContractEnergyState{11, 10000, 5}, ContractEnergyState{0, 12800, 7}},
		{"cap", ContractEnergyState{11, 33999, 6}, ContractEnergyState{0, 34000, 7}},
		{"floor", ContractEnergyState{10, 1, 6}, ContractEnergyState{0, 0, 7}},
	} {
		got, err := p.Advance(tc.state)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %+v err=%v want %+v", tc.name, got, err, tc.want)
		}
	}
}

// A skipped-cycle power can lie within an ulp of an integer bill. A partial
// client must reject ambiguous JVM rounding, never silently choose a fork.
func TestDynamicEnergyAmbiguousDecay(t *testing.T) {
	p := DynamicEnergyParams{CurrentCycle: 10, Threshold: 10, IncreaseFactor: 2000, MaxFactor: 34000}
	s := ContractEnergyState{EnergyFactor: 14000, UpdateCycle: 7}
	if _, err := p.Advance(s); err == nil {
		t.Fatal("accepted an unresolved positive integer rounding boundary")
	}
	s.EnergyFactor = 14001
	got, err := p.Advance(s)
	if err != nil || got.EnergyFactor != 10577 {
		t.Fatalf("unambiguous neighbour: %+v %v", got, err)
	}
	p.CurrentCycle = 100010
	if got, err := p.Advance(s); err != nil || got.EnergyFactor != 0 {
		t.Fatalf("long inactivity: %+v %v", got, err)
	}
	p.IncreaseFactor = 0
	if got, err := p.Advance(s); err != nil || got.EnergyFactor != s.EnergyFactor {
		t.Fatal("zero decrease must be exact")
	}
}

func TestContractEnergyParameterRanges(t *testing.T) {
	for _, n := range []int64{-1, 0, 1, maxDynamicThreshold - 1, maxDynamicThreshold, maxDynamicThreshold + 1} {
		p := DynamicEnergyParams{Threshold: n}
		if (p.Validate() == nil) != (n >= 0 && n <= maxDynamicThreshold) {
			t.Fatalf("threshold boundary %d", n)
		}
	}
	for _, v := range []struct {
		inc, max int64
		ok       bool
	}{
		{-1, 0, false}, {0, 0, true}, {1, 1, true}, {9999, 99999, true}, {10000, 100000, true}, {10001, 100000, false}, {10000, 100001, false}, {1, -1, false},
	} {
		p := DynamicEnergyParams{CurrentCycle: 1, Threshold: 0, IncreaseFactor: v.inc, MaxFactor: v.max}
		if (p.Validate() == nil) != v.ok {
			t.Fatalf("bad parameter acceptance: %+v", v)
		}
	}
}
