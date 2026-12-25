package p2p

// ReportGuardedHistoryResult accepts one report for the current local
// handoff, regardless of its old transport's lifetime. A claimed commit
// still needs exact canonical evidence. A lost report can be reconciled
// without a caller-supplied ID or receipt.
func (c *NileSourceCoordinator) ReportGuardedHistoryResult(receipt NileHistoryHandoffReceipt,
	result NileHistoryConsumerResult) (NileHistoryGuardResolution, error) {
	h := c.historyHandoff
	if h == nil || receipt.ticket != h.ticket || h.closed || h.result.Reported != "" {
		return NileHistoryGuardResolution{}, nileSyncReject(NileHistoryGuardBadReceipt, NileIgnoreSyncMessage, "not the current unused guarded history receipt")
	}
	h.expireReceipt(c.sync.now())
	if h.closed {
		return h.observation(), nileSyncReject(NileSyncTimedOut, NileIgnoreSyncMessage, "guarded history report deadline passed")
	}
	switch result {
	case NileHistoryReportedCommitted, NileHistoryReportedNotSubmitted, NileHistoryReportedUnknown:
		h.result.Reported = result
	default:
		return NileHistoryGuardResolution{}, nileSyncReject(NileHistoryGuardBadResult, NileIgnoreSyncMessage, "unrecognized historical consumer result")
	}
	return c.RecheckGuardedHistoryResult()
}

// RecheckGuardedHistoryResult reads a fresh canonical view, checking the
// candidate IDs, anchor, and all previously checked solids for this handoff.
// A failed read withdraws permission to resume, not the earlier evidence.
func (c *NileSourceCoordinator) RecheckGuardedHistoryResult() (NileHistoryGuardResolution, error) {
	h := c.historyHandoff
	if h == nil {
		return NileHistoryGuardResolution{}, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no guarded history handoff to reconcile")
	}
	if a := c.sync.active; a != nil && a.source == h.result.Source {
		c.retire(NileSourceConsumer, NileStopConsumer, nil)
	}
	c.pending, c.paused = nil, true
	h.expireReceipt(c.sync.now())
	h.invalidateView()
	view, err := c.acquire()
	switch {
	case err != nil:
		err = nileReadError("acquire guarded history result view", err)
	case view == nil:
		err = nileReject(NileInvalidLocalView, NileInspectLocalView, "no guarded history result view")
	default:
		err = h.verifyView(view, &c.helloContinuity)
	}
	if v, ok := err.(*NileAdmissionError); ok {
		h.result.Next = v.Next
	}
	kind := NileStopHistoryGuardReview
	if h.canResume() {
		h.closed = true
		kind = NileStopHistoryGuardVerified
	}
	c.last = NileSourceOutcome{Kind: kind, Source: h.result.Source, Stage: NileSourceHistoryGuardReview, Err: err}
	return h.observation(), err
}

func (h *nileHistoryHandoff) verifyView(view NileChainView, trust *nileHelloContinuity) error {
	local, err := view.Snapshot()
	if err != nil {
		return nileReadError("read guarded history result snapshot", err)
	}
	check, err := h.inspectView(view, local, trust)
	if check.conflict {
		// Even an unused, unexpired receipt cannot resolve a contradiction.
		// Independent canonical checks remain available.
		h.closed = true
	}
	if err == nil {
		if _, known := h.checkedSnapshot(local.Revision); !known {
			if len(h.checked) == nileHistoryCheckedViewLimit {
				return nileReject(NileHistoryEvidenceLimit, NileInspectLocalView, "cannot retain another checked revision for this history handoff")
			}
			h.checked = append(h.checked, local)
		}
	}
	if check.status != NileHistoryViewUnverified {
		h.result.Status, h.result.Matched = check.status, check.matched
		h.result.Local, h.result.ViewChecked = local, true
	}
	if h.canResume() {
		h.result.Next = NileVerifyAncestor
	}
	return err
}

func (h *nileHistoryHandoff) checkedSnapshot(revision uint64) (NileChainSnapshot, bool) {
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

type nileHistoryViewCheck struct {
	status   NileHistoryHandoffStatus
	matched  int
	conflict bool
}

// inspectView never updates the handoff. A rejected or stale view cannot
// add checkpoints. Revision tokens identify snapshots; they are not ordered.
func (h *nileHistoryHandoff) inspectView(view NileChainView, local NileChainSnapshot, trust *nileHelloContinuity) (nileHistoryViewCheck, error) {
	unchecked := nileHistoryViewCheck{status: NileHistoryViewUnverified}
	if err := trust.checkHandoffEvidenceRevision(view, local.Revision); err != nil {
		return unchecked, err
	}
	if prior, known := h.checkedSnapshot(local.Revision); known && prior != local {
		if err := view.CheckRevision(local.Revision); err != nil {
			return unchecked, nileReadError("recheck reused guarded history revision", err)
		}
		unchecked.conflict = true
		return unchecked, nileReject(NileInvalidLocalView, NileInspectLocalView, "revision %d names a different checked snapshot", local.Revision)
	}
	if err := local.validate(); err != nil {
		return unchecked, &NileAdmissionError{NileInvalidLocalView, NileInspectLocalView, err}
	}
	status, matched, err := h.checkChain(view, local)
	if stale := view.CheckRevision(local.Revision); stale != nil {
		return unchecked, nileReadError("recheck guarded history result revision", stale)
	}
	check := nileHistoryViewCheck{status: status, matched: matched, conflict: status == NileHistorySolidConflict}
	if reject, ok := err.(*NileAdmissionError); ok && reject.Reason == NileInvalidLocalView {
		// A version-bound row contradicted the snapshot. This is not
		// missing or stale data and cannot be cleared by a late report.
		check.conflict = true
	}
	return check, err
}

// verifyRecoveryAttach repeats the proof before releasing the handoff and
// its HELLO. A new view can report a contradiction but cannot replace the
// recovery proof; only an explicit recheck may authorize another attempt.
func (h *nileHistoryHandoff) verifyRecoveryAttach(view NileChainView, local NileChainSnapshot, trust *nileHelloContinuity) error {
	check, err := h.inspectView(view, local, trust)
	if err != nil {
		return err
	}
	if !h.canResume() || local != h.result.Local || check.status != h.result.Status || check.matched != h.result.Matched {
		return nileReject(NileStaleLocalView, NileRefreshLocalView, "new historical HELLO no longer matches the checked handoff recovery view")
	}
	return nil
}

func (h *nileHistoryHandoff) checkChain(view NileChainView, local NileChainSnapshot) (NileHistoryHandoffStatus, int, error) {
	seen := make(map[int64]NileChainPoint, len(h.result.Points)+len(h.checked)+4)
	read := func(number int64) (NileChainPoint, *NileAdmissionError) {
		if p, ok := seen[number]; ok {
			return p, nil
		}
		if number < local.Lowest || number > local.Head.Number {
			return NileChainPoint{}, nileReject(NileMissingHistory, NileInspectLocalView, "canonical height %d is outside the retained history", number)
		}
		id, found, err := view.CanonicalID(local.Revision, number)
		if err != nil {
			return NileChainPoint{}, nileReadError("read guarded history canonical ID", err)
		}
		if !found {
			return NileChainPoint{}, nileReject(NileMissingHistory, NileInspectLocalView, "no retained canonical ID at %d", number)
		}
		p := NileChainPoint{Number: number, ID: id}
		if !nileLocalIDAt(id, number) || (number == local.Head.Number && p != local.Head) ||
			(number == local.Solid.Number && p != local.Solid) {
			return NileChainPoint{}, nileReject(NileInvalidLocalView, NileInspectLocalView, "canonical ID at %d contradicts the snapshot", number)
		}
		seen[number] = p
		return p, nil
	}
	matched := 0
	blocked := func(err *NileAdmissionError) (NileHistoryHandoffStatus, int, error) {
		switch err.Reason {
		case NileMissingHistory:
			return NileHistoryMissing, matched, err
		case NileSolidConflict:
			return NileHistorySolidConflict, matched, err
		default:
			return NileHistoryViewUnverified, 0, err
		}
	}
	withBoundaries := func(status NileHistoryHandoffStatus) (NileHistoryHandoffStatus, int, error) {
		for _, height := range [...]int64{local.Solid.Number, local.Head.Number} {
			if _, err := read(height); err != nil {
				return blocked(err)
			}
		}
		return status, matched, nil
	}
	diverged := func(number int64) (NileHistoryHandoffStatus, int, error) {
		if number <= local.Solid.Number {
			if _, err := read(local.Solid.Number); err != nil {
				return blocked(err)
			}
			return NileHistorySolidConflict, matched, nileReject(NileSolidConflict, NileInspectLocalView,
				"guarded historical ID at %d differs from the local solid chain", number)
		}
		return withBoundaries(NileHistoryFork)
	}
	// Each successfully observed solid must remain canonical. Prior head
	// IDs are not checkpoints: an unfinalized fork can change at a new revision.
	floor := h.from.Solid
	if n := len(h.checked); n != 0 {
		floor = h.checked[n-1].Solid
	}
	if local.Solid.Number < floor.Number {
		if _, err := read(local.Solid.Number); err != nil {
			return blocked(err)
		}
		return NileHistorySolidConflict, 0, nileReject(NileSolidConflict, NileInspectLocalView,
			"solid height %d regressed below checked solid %d", local.Solid.Number, floor.Number)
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
	anchor, err := read(h.result.Anchor.Number)
	if err != nil {
		return blocked(err)
	}
	if anchor != h.result.Anchor {
		return diverged(anchor.Number)
	}
	for _, want := range h.result.Points {
		if want.Number > local.Head.Number {
			break
		}
		p, err := read(want.Number)
		if err != nil {
			return blocked(err)
		}
		if p != want {
			return diverged(p.Number)
		}
		matched++
	}
	switch {
	case matched == len(h.result.Points):
		return withBoundaries(NileHistoryIncluded)
	case matched != 0:
		return withBoundaries(NileHistoryPartial)
	case h.result.Reported == NileHistoryReportedNotSubmitted:
		// None visible, parent still matches, and the local consumer says
		// this handoff cannot submit later. Height alone would not suffice.
		return withBoundaries(NileHistoryNotSubmitted)
	default:
		return withBoundaries(NileHistoryNeedsRecheck)
	}
}
