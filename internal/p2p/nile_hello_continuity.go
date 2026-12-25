package p2p

import "errors"

const nileHelloConflictRevisionLimit = 16

// The last HELLO handed out is the only continuity checkpoint. Separately
// retain confirmed local contradictions (not solid points) for the
// coordinator's lifetime, across history attempts and announcement windows.
type nileHelloContinuity struct {
	last NileChainSnapshot
	set  bool

	tailConflicts []nileGuardedTailConflict
	tailOverflow  *nileGuardedTailConflict
}

// Call with the final inventory result, after the revision and connection
// checks. An old or unreadable view must not discredit any revision.
func (h *nileHelloContinuity) rememberGuardedTailConflict(err error) {
	var conflict nileGuardedTailConflict
	if h.tailOverflow != nil || !errors.As(err, &conflict) {
		return
	}
	for _, prior := range h.tailConflicts {
		if prior.revision == conflict.revision {
			return
		}
	}
	if len(h.tailConflicts) == nileHelloConflictRevisionLimit {
		// Do not evict a discredited identity or allow an unknown one when
		// the evidence cannot be retained. Keep the first overflow reason.
		h.tailOverflow = &conflict
		return
	}
	h.tailConflicts = append(h.tailConflicts, conflict)
}

func (h *nileHelloContinuity) checkGuardedTailRevision(revision uint64, use string) error {
	for _, conflict := range h.tailConflicts {
		if conflict.revision == revision {
			return nileReject(NileInvalidLocalView, NileInspectLocalView, "%s blocked by prior local evidence: %v", use, conflict)
		}
	}
	if overflow := h.tailOverflow; overflow != nil {
		return nileReject(NileInvalidLocalView, NileInspectLocalView,
			"%s blocked for revision %d: guarded tail conflict revision limit %d reached; %v",
			use, revision, nileHelloConflictRevisionLimit, *overflow)
	}
	return nil
}

// Reject a discredited snapshot before using any of its rows as handoff
// evidence. An expired snapshot takes priority over the recorded reason.
// Successful handoff checks still need their own final revision check.
func (h *nileHelloContinuity) checkHandoffEvidenceRevision(view NileChainView, revision uint64) error {
	err := h.checkGuardedTailRevision(revision, "handoff result verification")
	if err != nil {
		if stale := view.CheckRevision(revision); stale != nil {
			return nileReadError("recheck handoff result revision", stale)
		}
	}
	return err
}

// local's boundaries must have been checked in this same view by
// snapshotNileHello. Recheck the revision after reading the old solid point
// so an expired read can neither approve nor report a canonical conflict.
func (h *nileHelloContinuity) verify(view NileChainView, local NileChainSnapshot) error {
	err := h.checkGuardedTailRevision(local.Revision, "local HELLO")
	if err == nil && h.set {
		err = h.compare(view, local)
	}
	if stale := view.CheckRevision(local.Revision); stale != nil {
		return nileReadError("recheck local HELLO continuity revision", stale)
	}
	return err
}

func (h *nileHelloContinuity) compare(view NileChainView, local NileChainSnapshot) error {
	if local.Revision == h.last.Revision && local != h.last {
		return nileReject(NileInvalidLocalView, NileInspectLocalView, "revision %d differs from the last handed-out local HELLO snapshot", local.Revision)
	}
	prior := h.last.Solid
	switch {
	case local.Solid.Number < prior.Number:
		return nileReject(NileSolidConflict, NileInspectLocalView,
			"local solid height %d regressed below last advertised solid %d", local.Solid.Number, prior.Number)
	case prior.Number < local.Lowest:
		return nileReject(NileMissingHistory, NileInspectLocalView,
			"last advertised solid %d is below the retained history floor %d", prior.Number, local.Lowest)
	}
	// When the height did not advance, the current solid boundary read
	// already witnessed this row. Otherwise check the now-interior point.
	got := local.Solid.ID
	if prior.Number != local.Solid.Number {
		id, found, err := view.CanonicalID(local.Revision, prior.Number)
		switch {
		case err != nil:
			return nileReadError("read last advertised solid ID", err)
		case !found:
			return nileReject(NileMissingHistory, NileInspectLocalView, "canonical ID for last advertised solid %d is missing", prior.Number)
		case !nileLocalIDAt(id, prior.Number):
			return nileReject(NileInvalidLocalView, NileInspectLocalView, "canonical row at last advertised solid %d has an invalid ID", prior.Number)
		}
		got = id
	}
	if got != prior.ID {
		return nileReject(NileSolidConflict, NileInspectLocalView, "last advertised solid %d: %x != canonical %x", prior.Number, prior.ID, got)
	}
	return nil
}

// Call only at the actual handoff, after all local checks and deadlines.
func (h *nileHelloContinuity) handedOut(local NileChainSnapshot) {
	h.last, h.set = local, true
}
