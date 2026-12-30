package checkpoint

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestResourceSwitchReadSet(t *testing.T) {
	for _, name := range []string{"ALLOW_HARDEN_RESOURCE_CALCULATION", "ALLOW_TVM_RESOURCE_OPTIMIZATION"} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name                     string
				value                    []byte
				observed, enabled, fault bool
			}{
				{"missing before fork", nil, true, false, false},
				{"disabled", be(0), true, false, false},
				{"enabled", be(1), true, true, false},
				{"uncaptured", nil, false, false, true},
				{"malformed", []byte{1}, true, false, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := &Snapshot{portable: true, data: newReadSet(Anchor{})}
					s.data.Points[rawKey("properties", []byte("UNFREEZE_DELAY_DAYS"))] = be(0)
					if tc.observed {
						s.data.Points[rawKey("properties", []byte(name))] = tc.value
					}
					props := state.New(db.NewDatabase(s)).Properties
					var enabled bool
					var err error
					if name == "ALLOW_HARDEN_RESOURCE_CALCULATION" {
						policy, e := props.ResourceWindowPolicy()
						enabled, err = policy.Harden, e
					} else {
						enabled, err = props.AllowTVMResourceOptimization()
					}
					if enabled != tc.enabled || (err != nil) != tc.fault || (s.Fault() != nil) != tc.fault {
						t.Fatalf("enabled=%t err=%v snapshot fault=%v", enabled, err, s.Fault())
					}
				})
			}
		})
	}
}
