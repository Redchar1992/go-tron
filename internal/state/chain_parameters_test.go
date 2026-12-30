package state

import "testing"

func TestChainParametersEnergyLimits(t *testing.T) {
	for _, tc := range []struct {
		name            string
		stored          map[string]int64
		current, target int64
	}{
		{"genesis", nil, DefaultTotalEnergyLimit, DefaultTotalEnergyLimit / 14_400},
		{"stored total", map[string]int64{"TOTAL_ENERGY_LIMIT": 43_201, "ADAPTIVE_RESOURCE_LIMIT_TARGET_RATIO": 2880}, 43_201, 3},
		{"stored current", map[string]int64{"TOTAL_ENERGY_LIMIT": 43_201, "TOTAL_ENERGY_CURRENT_LIMIT": 0}, 0, 3},
		{"stored target", map[string]int64{"TOTAL_ENERGY_LIMIT": 43_201, "TOTAL_ENERGY_TARGET_LIMIT": 0}, 43_201, 0},
		{"explicit limits", map[string]int64{"TOTAL_ENERGY_LIMIT": 0, "TOTAL_ENERGY_CURRENT_LIMIT": 100, "TOTAL_ENERGY_TARGET_LIMIT": 7}, 100, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProperties(t)
			for key, value := range tc.stored {
				if err := p.PutInt64([]byte(key), value); err != nil {
					t.Fatal(err)
				}
			}
			params, err := p.ChainParameters()
			if err != nil {
				t.Fatal(err)
			}
			values := make(map[string]int64)
			for _, param := range params.ChainParameter {
				values[param.Key] = param.Value
			}
			for key, want := range map[string]int64{"getTotalEnergyCurrentLimit": tc.current, "getTotalEnergyTargetLimit": tc.target} {
				if got, ok := values[key]; !ok || got != want {
					t.Errorf("%s = %d, present=%v, want %d", key, got, ok, want)
				}
			}
		})
	}
}
