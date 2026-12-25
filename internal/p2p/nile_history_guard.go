package p2p

import (
	"slices"
	"time"
)

const (
	NileSourceHistoryGuardReview NileSourceStage = "recheck_guarded_history_consumer"
	NileStopHistoryGuardReview   NileSourceStop  = "guarded_history_recheck_required"
	NileStopHistoryGuardVerified NileSourceStop  = "guarded_history_recovery_verified"

	NileHistoryGuardRequired   NileSyncReason = "guarded_history_required"
	NileHistoryGuardPending    NileSyncReason = "guarded_history_handoff_pending"
	NileHistoryGuardAnchor     NileSyncReason = "guarded_history_requires_head_anchor"
	NileHistoryGuardBadReceipt NileSyncReason = "incorrect_history_consumer_receipt"
	NileHistoryGuardBadResult  NileSyncReason = "invalid_history_consumer_result"
)

type NileHistoryConsumerResult string

const (
	NileHistoryReportedCommitted    NileHistoryConsumerResult = "reported_committed"
	NileHistoryReportedNotSubmitted NileHistoryConsumerResult = "reported_not_submitted"
	NileHistoryReportedUnknown      NileHistoryConsumerResult = "reported_unknown"
)

type NileHistoryHandoffStatus string

const (
	NileHistoryAwaitingResult NileHistoryHandoffStatus = "waiting_for_history_consumer"
	NileHistoryNeedsRecheck   NileHistoryHandoffStatus = "history_result_unresolved"
	NileHistoryNotSubmitted   NileHistoryHandoffStatus = "history_not_submitted"
	NileHistoryIncluded       NileHistoryHandoffStatus = "entire_history_batch_canonical"
	NileHistoryPartial        NileHistoryHandoffStatus = "only_history_prefix_canonical"
	NileHistoryMissing        NileHistoryHandoffStatus = "history_evidence_missing"
	NileHistoryFork           NileHistoryHandoffStatus = "history_canonical_id_differs"
	NileHistorySolidConflict  NileHistoryHandoffStatus = "history_solid_conflict"
	NileHistoryViewUnverified NileHistoryHandoffStatus = "history_view_unverified"
)

// Keep checked revision identities until this handoff is resolved. Stop
// rather than evict an earlier observation that a later view must satisfy.
const nileHistoryCheckedViewLimit = 16

// NileHistoryEvidenceLimit means another revision cannot be stored without
// discarding evidence for the unresolved handoff.
const NileHistoryEvidenceLimit NileAdmissionReason = "guarded_history_evidence_limit"

// NileHistoryHandoffReceipt is a one-report local token, not a P05 capacity
// receipt or proof of execution. Only the holder for this batch may report
// NotSubmitted, and only when no submission can still occur for the batch.
type NileHistoryHandoffReceipt struct {
	ticket *nileHistoryHandoffTicket
}

type nileHistoryHandoffTicket struct {
	connection uint64 // nonzero-sized, unique ticket for this handoff
}

type NileGuardedHistoryBatch struct {
	Batch     *NileFetchedBatch // its legacy capacity Receipt is zero
	Receipt   NileHistoryHandoffReceipt
	ResultDue time.Time
}

// NileHistoryGuardResolution carries a copy of the ordered candidate IDs,
// never their bodies. ViewChecked means Local was checked at one current
// revision; it does not mean the batch or even an entire prefix was present.
type NileHistoryGuardResolution struct {
	Status       NileHistoryHandoffStatus
	Reported     NileHistoryConsumerResult
	Source       NileSyncSource
	FromRevision uint64
	BatchNumber  int
	Anchor       NileChainPoint
	Points       []NileChainPoint
	ResultDue    time.Time
	Matched      int
	Local        NileChainSnapshot
	ViewChecked  bool
	Next         NileAdmissionAction
}

type nileHistoryHandoff struct {
	ticket  *nileHistoryHandoffTicket
	from    NileChainSnapshot
	closed  bool
	result  NileHistoryGuardResolution
	checked []NileChainSnapshot // verified after handoff, in observation order (not revision order)
}

// NewNileGuardedHistoryCoordinator permanently selects a serial local
// history handoff for this coordinator's lifetime. Only batches extending
// the exact trusted head are eligible. Each resolution requires a fresh
// historical exchange; no original inventory suffix or capacity token
// is reused. This protection is in memory, not a restart guarantee.
func NewNileGuardedHistoryCoordinator(peers []string, opts NileSourceOptions, clock func() time.Time,
	acquire func() (NileHelloChainView, error)) (*NileSourceCoordinator, error) {
	c, err := NewNileSourceCoordinator(peers, opts, clock, acquire)
	if err == nil {
		c.guardHistory = true
	}
	return c, err
}

func (h *nileHistoryHandoff) canResume() bool {
	return h.result.ViewChecked && (h.result.Status == NileHistoryIncluded || h.result.Status == NileHistoryNotSubmitted)
}

func (h *nileHistoryHandoff) invalidateView() {
	h.result.Status, h.result.Next = NileHistoryViewUnverified, NileRefreshLocalView
	h.result.Local, h.result.ViewChecked, h.result.Matched = NileChainSnapshot{}, false, 0
}

func (h *nileHistoryHandoff) observation() NileHistoryGuardResolution {
	r := h.result
	r.Points = slices.Clone(r.Points)
	return r
}

func (h *nileHistoryHandoff) expireReceipt(now time.Time) {
	if !h.closed && !now.Before(h.result.ResultDue) {
		h.closed = true
		if h.result.Status == NileHistoryAwaitingResult {
			h.result.Status = NileHistoryNeedsRecheck
		}
	}
}

// GuardedHistoryStatus observes the current local handoff without reading
// the chain, processing a deadline, or opening a connection.
func (c *NileSourceCoordinator) GuardedHistoryStatus() (NileHistoryGuardResolution, bool) {
	if h := c.historyHandoff; h != nil {
		return h.observation(), true
	}
	return NileHistoryGuardResolution{}, false
}

// TakeGuardedHistoryBatch transfers one complete checked candidate batch and
// pins only its metadata before returning. Transport loss, Cancel and timeout
// retire the exchange, not this local decision. The local report deadline
// is independent of transport loss. Expired reports need read-only
// reconciliation; old tickets never survive a release.
func (c *NileSourceCoordinator) TakeGuardedHistoryBatch(source NileSyncSource) (*NileGuardedHistoryBatch, error) {
	if !c.guardHistory || c.announcements != nil {
		return nil, nileSyncReject(NileHistoryGuardRequired, NileIgnoreSyncMessage, "not in guarded historical mode")
	}
	if c.historyHandoff != nil {
		return nil, nileSyncReject(NileHistoryGuardPending, NileIgnoreSyncMessage, "the preceding historical candidate is still bound to its local decision")
	}
	a, err := c.beforeEvent(source)
	if err != nil {
		return nil, err
	}
	stage := nileSourceStage(a.phase)
	batch, err := c.sync.TakeFetchedBlocks(source)
	if err != nil {
		return nil, c.afterEvent(stage, err)
	}
	if batch.Anchor != a.local.Head {
		err := nileSyncReject(NileHistoryGuardAnchor, NileVerifyAncestor, "guarded historical handoff must extend the trusted head")
		c.retire(NileSourceConsumer, NileStopLocal, err)
		return nil, err
	}
	points := make([]NileChainPoint, len(batch.Blocks))
	for i, block := range batch.Blocks {
		points[i] = NileChainPoint{Number: block.Number, ID: block.ID}
	}
	h := &nileHistoryHandoff{ticket: &nileHistoryHandoffTicket{connection: source.Connection}, from: a.local,
		result: NileHistoryGuardResolution{Status: NileHistoryAwaitingResult, Source: source, FromRevision: batch.ViewRevision,
			BatchNumber: batch.BatchNumber, Anchor: batch.Anchor, Points: points,
			ResultDue: c.sync.now().Add(c.opts.Sync.Timeout), Next: NileRefreshLocalView}}
	c.historyHandoff = h
	batch.Receipt = NileFetchReceipt{}
	return &NileGuardedHistoryBatch{Batch: batch, Receipt: NileHistoryHandoffReceipt{ticket: h.ticket}, ResultDue: h.result.ResultDue}, nil
}

func (c *NileSourceCoordinator) pollGuardedHistory(h *nileHistoryHandoff) NileSourceReport {
	h.expireReceipt(c.sync.now())
	if a := c.sync.active; a != nil && a.source == h.result.Source && c.checkBinding(a) == nil {
		return NileSourceReport{Stage: NileSourceConsumer, Source: a.source, Peer: a.source.Peer,
			Until: a.deadline, Last: c.last, Progress: NileFetchProgress{AwaitingConsumer: true}}
	}
	stage := NileSourceHistoryGuardReview
	if h.canResume() {
		stage = NileSourcePaused
	}
	r := NileSourceReport{Stage: stage, Source: h.result.Source, Peer: h.result.Source.Peer, Last: c.last}
	if !h.closed && h.result.Reported == "" {
		r.Until = h.result.ResultDue
	}
	return r
}
