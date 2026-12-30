package checkpoint

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestSnapshotTVMProposalAbsence(t *testing.T) {
	for _, name := range []string{"ALLOW_TVM_OSAKA", "ALLOW_TVM_SELFDESTRUCT_RESTRICTION"} {
		t.Run(name, func(t *testing.T) {
			key := []byte(name)
			s := &Snapshot{portable: true, data: newReadSet(Anchor{})}
			s.data.Points[rawKey("properties", key)] = nil
			props := state.New(db.NewDatabase(s)).Properties
			if v, found, err := props.GetInt64(key); err != nil || found || v != 0 || s.Fault() != nil {
				t.Fatalf("known absence: value=%d found=%t err=%v fault=%v", v, found, err, s.Fault())
			}

			unknown := &Snapshot{portable: true, data: newReadSet(Anchor{})}
			props = state.New(db.NewDatabase(unknown)).Properties
			if _, _, err := props.GetInt64(key); err == nil || unknown.Fault() == nil {
				t.Fatalf("uncaptured point: err=%v fault=%v", err, unknown.Fault())
			}
		})
	}
}
