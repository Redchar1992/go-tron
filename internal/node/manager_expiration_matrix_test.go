package node

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
)

func TestLocalBlockExpirationMatrix(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		opt, maintenance, exp int64
		valid                 bool
	}{
		{"legacy-zero", 0, 0, 0, false},
		{"legacy-parent", 0, 0, 3000, false},
		{"legacy-p1", 0, 0, 3001, true},
		{"legacy-day", 0, 0, 86403000, true},
		{"legacy-over", 0, 0, 86403001, false},
		{"normal-slot-1", 1, 0, 5999, false},
		{"normal-slot", 1, 0, 6000, true},
		{"normal-day", 1, 0, 86403000, true},
		{"normal-over", 1, 0, 86403001, false},
		{"maint-slot-1", 1, 1, 11999, false},
		{"maint-slot", 1, 1, 12000, true},
		{"negative", 1, 0, -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, root, r := indexManager(t)
			if err := m.PushBlock(mkBlock(t, 1, root, 3000)); err != nil {
				t.Fatal(err)
			}
			parent := m.Head().ID
			putMemoTestProperty(t, m.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", tc.opt)
			putMemoTestProperty(t, m.state.Properties, "state_flag", tc.maintenance)
			tx := indexTransfer(t, 2750)
			tx.RawData.Expiration = tc.exp
			oracle := block.InclusionPolicy{ParentMS: 3000, Optimized: tc.opt == 1, AfterMaintenance: tc.maintenance == 1}
			if (oracle.CheckCommon(tx) == nil) != tc.valid {
				t.Fatal("common inclusion policy disagrees with the fixture")
			}
			child := mkBlock(t, 2, parent, 15000, tx)
			childID := localBlockID(t, child)
			snapshot, wire := trcState(t, m), enc(t, child)
			err := m.PushBlock(child)
			unchanged := reflect.DeepEqual(snapshot, trcState(t, m))
			t.Logf("matrix=%s opt=%d maint=%d exp=%d valid=%t parent=%x child=%x unchanged=%t %s err=%v",
				tc.name, tc.opt, tc.maintenance, tc.exp, tc.valid, parent, childID, unchanged, indexTrace(t, m, r, tx), err)
			if !bytes.Equal(wire, enc(t, child)) {
				t.Fatal("execution edited the block or transaction")
			}
			if tc.valid {
				if err != nil || !bytes.Equal(m.Head().ID, childID) || bal(t, m, addrA) != 2_999_960 || bal(t, m, addrC) != 47 ||
					len(r.fees) != 1 || len(r.vm) != 0 || indexRaw(t, m, tx) != "0000000000000002" {
					t.Fatalf("valid inclusion failed: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "block 2 tx 0: transaction expiration") ||
				!bytes.Equal(m.Head().ID, parent) || !unchanged || m.khaos.Contains(childID) ||
				len(r.fees) != 0 || len(r.vm) != 0 || indexRaw(t, m, tx) != "-" {
				t.Fatalf("outside inclusion window applied, or rejected with wrong cause: %v", err)
			}
		})
	}
}
