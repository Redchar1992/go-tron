package p2p

import "time"

const (
	NileSourceAnnouncementReview NileSourceStage = "recheck_announcement_consumer"
	NileStopAnnouncementVerified NileSourceStop  = "announcement_verified_in_canonical_chain"
	NileAnnouncementBadReceipt   NileSyncReason  = "incorrect_announcement_receipt"
	NileAnnouncementBadResult    NileSyncReason  = "invalid_announcement_consumer_result"

	NileOpenAnnouncementWindow NileAdmissionAction = "open_fresh_announcement_window"
)

type NileAnnouncementResult string

const (
	// These are local reports, not proof of inclusion or finality.
	NileAnnouncementReportedCommitted    NileAnnouncementResult = "reported_committed"
	NileAnnouncementReportedNotSubmitted NileAnnouncementResult = "reported_not_submitted"
	NileAnnouncementReportedUnknown      NileAnnouncementResult = "reported_unknown"
)

type NileAnnouncementStatus string

const (
	NileAnnouncementWaitingResult     NileAnnouncementStatus = "waiting_for_consumer_result"
	NileAnnouncementWaitingView       NileAnnouncementStatus = "waiting_for_canonical_evidence"
	NileAnnouncementUncertain         NileAnnouncementStatus = "consumer_result_unresolved"
	NileAnnouncementCanonicalIncluded NileAnnouncementStatus = "canonical_id_verified"
	NileAnnouncementNotSubmitted      NileAnnouncementStatus = "not_submitted_recheck_history"
	NileAnnouncementFork              NileAnnouncementStatus = "different_canonical_id"
	NileAnnouncementHistoryMissing    NileAnnouncementStatus = "canonical_history_missing"
	NileAnnouncementFinalityConflict  NileAnnouncementStatus = "canonical_solid_conflict"
	NileAnnouncementViewUnverified    NileAnnouncementStatus = "canonical_view_unverified"
)

// Keep every checked revision identity for this handoff. Stop rather than
// evict one that a later observation would still need to satisfy.
const nileAnnouncementCheckedViewLimit = 16

const nileAnnouncementEvidenceFull NileAdmissionReason = "announcement_evidence_limit"

// NileAnnouncementReceipt is an opaque local token, independent of the
// historical fetch receipt. It cannot be sent to a peer or used as proof
// that a candidate was applied.
type NileAnnouncementReceipt struct {
	ticket *nileAnnouncementTicket
}

type nileAnnouncementTicket struct {
	source NileSyncSource // a non-zero-sized token, not a caller-supplied identity
}

// NileAnnouncedCandidate transfers the body once. Only the receiving local
// consumer may report NotSubmitted, and only if no commit is in flight or
// can still occur for its handoff. Otherwise report Unknown.
type NileAnnouncedCandidate struct {
	Batch     *NileFetchedBatch
	Receipt   NileAnnouncementReceipt
	ResultDue time.Time
}

type NileAnnouncementResolution struct {
	Status       NileAnnouncementStatus
	Reported     NileAnnouncementResult
	Source       NileSyncSource
	FromRevision uint64
	Parent       NileChainPoint
	Candidate    NileChainPoint
	Local        NileChainSnapshot
	ViewChecked  bool // Local was read at one current revision, not necessarily complete history
	Next         NileAdmissionAction
}

type nileAnnouncementHandoff struct {
	ticket        *nileAnnouncementTicket
	from          NileChainSnapshot
	due           time.Time
	boundedWindow bool // the window that actually handed off this candidate
	closed        bool // no more consumer reports; independent rechecks remain available
	resolution    NileAnnouncementResolution
	checked       []NileChainSnapshot // bounded; observation order, not revision order
}

func newNileAnnouncementHandoff(from NileChainSnapshot, source NileSyncSource, point NileChainPoint,
	due time.Time, boundedWindow bool) *nileAnnouncementHandoff {
	return &nileAnnouncementHandoff{ticket: &nileAnnouncementTicket{source: source}, from: from, due: due,
		boundedWindow: boundedWindow,
		resolution: NileAnnouncementResolution{Status: NileAnnouncementWaitingResult, Source: source,
			FromRevision: from.Revision, Parent: from.Head, Candidate: point, Next: NileRefreshLocalView}}
}

func (h *nileAnnouncementHandoff) canResumeHistory() bool {
	r := h.resolution
	return r.ViewChecked && (r.Status == NileAnnouncementCanonicalIncluded ||
		r.Status == NileAnnouncementNotSubmitted ||
		(r.Status == NileAnnouncementFork && r.Reported == NileAnnouncementReportedNotSubmitted))
}

func (h *nileAnnouncementHandoff) invalidateView() {
	h.resolution.Status, h.resolution.Next = NileAnnouncementViewUnverified, NileRefreshLocalView
	h.resolution.Local, h.resolution.ViewChecked = NileChainSnapshot{}, false
}

func (h *nileAnnouncementHandoff) closeUnresolved() {
	h.closed = true
	switch h.resolution.Status {
	case NileAnnouncementWaitingResult, NileAnnouncementWaitingView:
		h.resolution.Status, h.resolution.Next = NileAnnouncementUncertain, NileRefreshLocalView
	}
}

// TakeAnnouncedCandidate is the live, receipt-bearing variant of TakeBatch.
// Both methods consume the same slot. The legacy TakeBatch path also
// withholds further work until independently reconciled.
func (c *NileSourceCoordinator) TakeAnnouncedCandidate(source NileSyncSource) (*NileAnnouncedCandidate, error) {
	if c.announcements == nil {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no live announcement window")
	}
	batch, err := c.takeAnnouncedBatch(source)
	if err != nil {
		return nil, err
	}
	h := c.announcementHandoff
	return &NileAnnouncedCandidate{Batch: batch, Receipt: NileAnnouncementReceipt{ticket: h.ticket}, ResultDue: h.due}, nil
}

// AnnouncementHandoffStatus copies the recorded resolution of the retained
// live handoff. It does not read the chain or clock, process a deadline, or
// consume a receipt or source choice. Local and ViewChecked describe the
// recorded check, not the current chain or proof of execution or finality.
// A provisional continuation still shows the original handoff; binding a
// fresh local HELLO releases it. If recovery is withdrawn, the existing
// reconciliation state determines what remains visible.
func (c *NileSourceCoordinator) AnnouncementHandoffStatus() (NileAnnouncementResolution, bool) {
	h := c.announcementHandoff
	if h == nil && c.announcements != nil {
		h = c.announcements.recovery
	}
	if h == nil {
		return NileAnnouncementResolution{}, false
	}
	return h.resolution, true
}

// ReportAnnouncementResult consumes exactly one current, timely receipt.
// Even a committed report requires exact evidence from the canonical view.
// A stale, repeated or invalid report cannot modify another handoff.
func (c *NileSourceCoordinator) ReportAnnouncementResult(receipt NileAnnouncementReceipt,
	result NileAnnouncementResult) (NileAnnouncementResolution, error) {
	h := c.announcementHandoff
	if h == nil || receipt.ticket != h.ticket || h.closed || h.resolution.Reported != "" {
		return NileAnnouncementResolution{}, nileSyncReject(NileAnnouncementBadReceipt, NileIgnoreSyncMessage, "not the current unused announcement receipt")
	}
	if !c.sync.now().Before(h.due) {
		c.expireAnnouncementConsumer(h)
		return h.resolution, nileSyncReject(NileSyncTimedOut, NileIgnoreSyncMessage, "announcement result arrived after its deadline")
	}
	switch result {
	case NileAnnouncementReportedCommitted, NileAnnouncementReportedNotSubmitted, NileAnnouncementReportedUnknown:
		h.resolution.Reported = result
	default:
		return NileAnnouncementResolution{}, nileSyncReject(NileAnnouncementBadResult, NileIgnoreSyncMessage, "unrecognized local announcement result")
	}
	return c.RecheckAnnouncementResult()
}

func (c *NileSourceCoordinator) expireAnnouncementConsumer(h *nileAnnouncementHandoff) {
	if !h.closed && !c.sync.now().Before(h.due) {
		h.closeUnresolved()
		c.leaveAnnouncements(h.resolution.Source, NileStopConsumer,
			nileSyncReject(NileSyncTimedOut, NileRefreshLocalView, "no canonical resolution by the local consumer deadline"))
	}
}

func (c *NileSourceCoordinator) pollAnnouncementConsumer(h *nileAnnouncementHandoff) NileSourceReport {
	c.expireAnnouncementConsumer(h)
	r := NileSourceReport{Stage: NileSourceAnnouncementReview, Source: h.resolution.Source,
		Peer: h.resolution.Source.Peer, Last: c.last}
	if h.canResumeHistory() {
		r.Stage = NileSourcePaused
	} else if !h.closed {
		r.Until = h.due
		if h.resolution.Status == NileAnnouncementWaitingResult {
			r.Stage, r.Progress.AwaitingConsumer = NileSourceConsumer, true
		}
	}
	return r
}
