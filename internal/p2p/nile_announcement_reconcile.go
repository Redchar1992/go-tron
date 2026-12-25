package p2p

// RecheckAnnouncementResult obtains a fresh, read-only canonical view. No
// consumer ticket is needed: the handoff's private binding, not a caller's
// candidate or success claim, determines which heights and IDs to verify.
// Losing permission to resume does not discard already checked solid IDs or
// revision identities. The same operation is safe after a lost report or timeout.
func (c *NileSourceCoordinator) RecheckAnnouncementResult() (NileAnnouncementResolution, error) {
	h := c.announcementHandoff
	if h == nil {
		return NileAnnouncementResolution{}, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no announcement handoff to reconcile")
	}
	if c.pending != nil {
		c.pending, c.paused = nil, true // rechecking invalidates a not-yet-attached history choice
	}
	c.expireAnnouncementConsumer(h)
	h.invalidateView()
	view, err := c.acquire()
	if err != nil {
		err = nileReadError("acquire canonical announcement result view", err)
		h.withdrawRecovery(err)
	} else if view == nil {
		err = nileReject(NileInvalidLocalView, NileInspectLocalView, "no canonical announcement result view")
		h.withdrawRecovery(err)
	} else {
		err = h.recheckView(view, &c.helloContinuity)
	}
	r := h.resolution

	switch {
	case h.canResumeHistory():
		h.closed = true // a verified decision makes even an unused receipt obsolete
		kind := NileStopAnnouncementHistory
		if r.Status == NileAnnouncementCanonicalIncluded {
			kind = NileStopAnnouncementVerified
		}
		c.leaveAnnouncements(r.Source, kind, nil)
	case r.Status == NileAnnouncementWaitingResult:
		// An unchanged head does not settle an unreported in-flight handoff.
	default:
		if r.Reported == NileAnnouncementReportedUnknown {
			h.closed = true
		}
		c.leaveAnnouncements(r.Source, NileStopConsumer, err)
	}
	return r, err
}

func (h *nileAnnouncementHandoff) recheckView(view NileChainView, trust *nileHelloContinuity) error {
	local, err := view.Snapshot()
	if err != nil {
		err = nileReadError("read announcement result snapshot", err)
		h.withdrawRecovery(err)
		return err
	}
	check, err := h.inspectView(view, local, trust)
	if err == nil {
		if _, known := h.checkedSnapshot(local.Revision); !known {
			if len(h.checked) == nileAnnouncementCheckedViewLimit {
				err = nileReject(nileAnnouncementEvidenceFull, NileInspectLocalView, "cannot retain another checked revision for this announcement handoff")
				h.withdrawRecovery(err)
				return err
			}
			h.checked = append(h.checked, local)
		}
	}
	h.applyViewCheck(local, check, err)
	return err
}

func (h *nileAnnouncementHandoff) checkedSnapshot(revision uint64) (NileChainSnapshot, bool) {
	if revision == h.from.Revision {
		return h.from, true
	}
	for _, local := range h.checked {
		if revision == local.Revision {
			return local, true
		}
	}
	return NileChainSnapshot{}, false
}

type nileAnnouncementViewCheck struct {
	status   NileAnnouncementStatus
	conflict bool
}

// No observations are retained until the rows and the final revision
// check agree. A failed read cannot either raise or erase the solid floor.
func (h *nileAnnouncementHandoff) inspectView(view NileChainView, local NileChainSnapshot, trust *nileHelloContinuity) (nileAnnouncementViewCheck, error) {
	unchecked := nileAnnouncementViewCheck{status: NileAnnouncementViewUnverified}
	if err := trust.checkHandoffEvidenceRevision(view, local.Revision); err != nil {
		return unchecked, err
	}
	if prior, known := h.checkedSnapshot(local.Revision); known && prior != local {
		if err := view.CheckRevision(local.Revision); err != nil {
			return unchecked, nileReadError("recheck reused announcement revision", err)
		}
		unchecked.conflict = true
		return unchecked, nileReject(NileInvalidLocalView, NileInspectLocalView, "revision %d names a different checked snapshot", local.Revision)
	}
	if err := local.validate(); err != nil {
		return unchecked, &NileAdmissionError{NileInvalidLocalView, NileInspectLocalView, err}
	}

	status, err := checkNileAnnouncementChain(h, view, local)
	if revErr := view.CheckRevision(local.Revision); revErr != nil {
		return unchecked, nileReadError("recheck announcement result revision", revErr)
	}
	check := nileAnnouncementViewCheck{status: status, conflict: status == NileAnnouncementFinalityConflict}
	if reject, ok := err.(*NileAdmissionError); ok && reject.Reason == NileInvalidLocalView {
		check.conflict = true // a version-bound index row contradicts the snapshot
	}
	return check, err
}

func (h *nileAnnouncementHandoff) applyViewCheck(local NileChainSnapshot, check nileAnnouncementViewCheck, err error) {
	h.invalidateView()
	if check.conflict {
		h.closed = true // only independent reconciliation may resolve this contradiction
	}
	r := &h.resolution
	if check.status != NileAnnouncementViewUnverified {
		r.Status, r.Local, r.ViewChecked = check.status, local, true
	}
	if reject, ok := err.(*NileAdmissionError); ok {
		r.Next = reject.Next
		return
	}
	switch check.status {
	case NileAnnouncementCanonicalIncluded:
		r.Next = NileOpenAnnouncementWindow
	case NileAnnouncementNotSubmitted:
		r.Next = NileVerifyAncestor
	case NileAnnouncementFork:
		if r.Reported == NileAnnouncementReportedNotSubmitted {
			r.Next = NileVerifyAncestor
		}
	}
}

func (h *nileAnnouncementHandoff) withdrawRecovery(err error) {
	h.applyViewCheck(NileChainSnapshot{}, nileAnnouncementViewCheck{status: NileAnnouncementViewUnverified}, err)
}

// A window or HELLO may bind to an already verified decision, never replace
// it with new evidence on its own. Re-read the rows even on the same token.
func (h *nileAnnouncementHandoff) verifyRecovery(view NileChainView, local NileChainSnapshot, trust *nileHelloContinuity) error {
	check, err := h.inspectView(view, local, trust)
	if err != nil {
		h.applyViewCheck(local, check, err)
		return err
	}
	if !h.canResumeHistory() || local != h.resolution.Local {
		err = nileReject(NileStaleLocalView, NileRefreshLocalView, "new exchange does not match the verified announcement recovery view")
	} else if check.status != h.resolution.Status {
		err = nileReject(NileInvalidLocalView, NileInspectLocalView, "canonical announcement evidence changed under the checked revision")
	}
	if err != nil {
		h.withdrawRecovery(err)
	}
	return err
}

// Check earlier solid IDs, the exact parent and the candidate against one
// snapshot. Only solid points carry across distinct revisions; a prior
// unfinalized head can move without rewriting a checked solid.
func checkNileAnnouncementChain(h *nileAnnouncementHandoff, view NileChainView,
	local NileChainSnapshot) (NileAnnouncementStatus, error) {
	seen := make(map[int64]NileChainPoint, len(h.checked)+4)
	read := func(number int64) (NileChainPoint, *NileAdmissionError) {
		if p, ok := seen[number]; ok {
			return p, nil
		}
		if number < local.Lowest || number > local.Head.Number {
			return NileChainPoint{}, nileReject(NileMissingHistory, NileInspectLocalView, "canonical height %d outside retained view", number)
		}
		id, found, err := view.CanonicalID(local.Revision, number)
		if err != nil {
			return NileChainPoint{}, nileReadError("read canonical announcement result ID", err)
		}
		if !found {
			return NileChainPoint{}, nileReject(NileMissingHistory, NileInspectLocalView, "canonical ID at %d is unavailable", number)
		}
		p := NileChainPoint{Number: number, ID: id}
		if !nileLocalIDAt(id, number) || (number == local.Head.Number && p != local.Head) ||
			(number == local.Solid.Number && p != local.Solid) {
			return NileChainPoint{}, nileReject(NileInvalidLocalView, NileInspectLocalView, "canonical ID at %d contradicts the snapshot", number)
		}
		seen[number] = p
		return p, nil
	}
	blocked := func(err *NileAdmissionError) (NileAnnouncementStatus, error) {
		switch err.Reason {
		case NileMissingHistory:
			return NileAnnouncementHistoryMissing, err
		case NileSolidConflict:
			return NileAnnouncementFinalityConflict, err
		default:
			return NileAnnouncementViewUnverified, err
		}
	}
	floor := h.from.Solid
	if n := len(h.checked); n != 0 {
		floor = h.checked[n-1].Solid
	}
	if local.Solid.Number < floor.Number {
		if _, err := read(local.Solid.Number); err != nil {
			return blocked(err)
		}
		return blocked(nileReject(NileSolidConflict, NileInspectLocalView, "solid height %d regressed below checked solid %d", local.Solid.Number, floor.Number))
	}
	checkSolid := func(want NileChainPoint) *NileAdmissionError {
		got, err := read(want.Number)
		if err != nil {
			return err
		}
		if got != want {
			return nileReject(NileSolidConflict, NileInspectLocalView, "checked solid %d: %x != canonical %x", want.Number, want.ID, got.ID)
		}
		return nil
	}
	if err := checkSolid(h.from.Solid); err != nil {
		return blocked(err)
	}
	for _, prior := range h.checked {
		if err := checkSolid(prior.Solid); err != nil {
			return blocked(err)
		}
	}
	parent, err := read(h.resolution.Parent.Number)
	if err != nil {
		return blocked(err)
	}
	solidMismatch := func(detail string) (NileAnnouncementStatus, error) {
		if _, err := read(local.Solid.Number); err != nil {
			return blocked(err)
		}
		return blocked(nileReject(NileSolidConflict, NileInspectLocalView, "%s", detail))
	}
	status := NileAnnouncementUncertain
	if parent != h.resolution.Parent {
		if parent.Number <= local.Solid.Number {
			return solidMismatch("candidate parent conflicts with local solid history")
		}
		status = NileAnnouncementFork
	} else if candidate := h.resolution.Candidate; candidate.Number <= local.Head.Number {
		canonical, err := read(candidate.Number)
		if err != nil {
			return blocked(err)
		}
		if canonical == candidate {
			status = NileAnnouncementCanonicalIncluded
		} else if candidate.Number <= local.Solid.Number {
			return solidMismatch("candidate ID conflicts with local solid history")
		} else {
			status = NileAnnouncementFork
		}
	} else if h.resolution.Reported == NileAnnouncementReportedNotSubmitted {
		status = NileAnnouncementNotSubmitted
	} else if !h.closed {
		switch h.resolution.Reported {
		case "":
			status = NileAnnouncementWaitingResult
		case NileAnnouncementReportedCommitted:
			status = NileAnnouncementWaitingView
		}
	}
	// An unresolved result can still establish a new solid checkpoint. Its
	// snapshot boundaries must be supported by rows, just like a resolution.
	for _, height := range [...]int64{local.Solid.Number, local.Head.Number} {
		if _, err := read(height); err != nil {
			return blocked(err)
		}
	}
	return status, nil
}
