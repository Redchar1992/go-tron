package p2p

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

type nileHandoffEvidenceRevisionView struct {
	NileChainView // the revision gate must not call Snapshot or CanonicalID
	err           error
	calls         []uint64
}

func (v *nileHandoffEvidenceRevisionView) CheckRevision(revision uint64) error {
	v.calls = append(v.calls, revision)
	return v.err
}

func TestNileHandoffEvidenceOverflowBlocksUnknownRevision(t *testing.T) {
	var trust nileHelloContinuity
	sampled := NileChainPoint{Number: 3}
	sampled.ID[7] = 3
	later := sampled.ID
	later[31] ^= 1
	for i := 0; i <= nileHelloConflictRevisionLimit; i++ {
		trust.rememberGuardedTailConflict(nileGuardedTailConflict{revision: uint64(i + 40), sampled: sampled, reread: later})
	}
	for _, tc := range []struct {
		name   string
		err    error
		reason NileAdmissionReason
		action NileAdmissionAction
	}{
		{"current", nil, NileInvalidLocalView, NileInspectLocalView},
		{"expired", ErrNileViewStale, NileStaleLocalView, NileRefreshLocalView},
		{"revision_read_failed", errors.New("fixture revision check unavailable"), NileLocalReadFailed, NileInspectLocalView},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &nileHandoffEvidenceRevisionView{err: tc.err}
			err := trust.checkHandoffEvidenceRevision(v, 7)
			var admission *NileAdmissionError
			if !errors.As(err, &admission) || admission.Reason != tc.reason || admission.Next != tc.action ||
				!slices.Equal(v.calls, []uint64{7}) {
				t.Fatalf("guard result for unknown revision 7: %v, checks=%v", err, v.calls)
			}
			if strings.Contains(err.Error(), "guarded tail conflict revision limit") != (tc.err == nil) {
				t.Fatalf("overflow masked an expired/unreadable view or lost its reason: %v", err)
			}
			t.Logf("unknown_revision=7 rejected=%s next=%s checks=%v", admission.Reason, admission.Next, v.calls)
		})
	}
}
