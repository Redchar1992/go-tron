package p2p

import "time"

const (
	// These describe stored scheduler state, not source availability.
	NileSourceUnscheduled      NileSourceStage = "not_dispatched"
	NileSourceCooldownRecorded NileSourceStage = "source_cooldowns_recorded"
)

// NileObservedSourceOutcome describes the last recorded stop, not a current
// condition, an error, or a recovery instruction. It may still describe a
// previous window after a resume or mode change.
type NileObservedSourceOutcome struct {
	Kind   NileSourceStop
	Source NileSyncSource
	Stage  NileSourceStage

	// Only set for a recorded idle recheck. These are facts from the retired
	// window at that stop, not the observation's current connection counts.
	IdleReason           NileAnnouncementIdleReason
	IdleAdmitted         int
	IdleAwaitingHello    int
	IdlePingSeen         bool
	IdleOldInventorySeen bool
}

// NileSourceObservation is a value snapshot of recorded local state. A
// deadline or retry may already have elapsed; this is not a fresh check of
// source eligibility, the canonical view, or readiness. Peer alone can name
// a pending selection; Source names a bound exchange or its retained handoff,
// not permission to use that connection. ViewHead and Anchor describe that
// original binding, not a newer handoff resolution or committed progress.
type NileSourceObservation struct {
	Stage                 NileSourceStage
	Peer                  string
	Source                NileSyncSource
	Deadline              time.Time // recorded cutoff of the work being observed
	EarliestRecordedRetry time.Time // minimum retained retry timestamp, not a predicted choice
	RetryRecords          int       // includes elapsed timestamps not cleared by the driver
	Progress              NileFetchProgress
	ViewKnown             bool
	ViewRevision          uint64
	ViewHead              NileChainPoint
	AnchorKnown           bool
	Anchor                NileChainPoint
	Announcement          bool
	LiveConnections       int // attached entries in the recorded announcement window
	PendingHellos         int // those entries still awaiting the peer's HELLO
	Last                  NileObservedSourceOutcome
}

// Observe copies recorded state under the coordinator's existing serial,
// non-reentrant usage contract. Unlike Poll, it never reads the clock or the
// chain, advances a deadline, or issues a selection. HandoffStatus queries
// remain the source of the more detailed recorded consumer decisions.
func (c *NileSourceCoordinator) Observe() NileSourceObservation {
	r := NileSourceObservation{
		Stage: NileSourceUnscheduled,
		Last:  observeNileSourceOutcome(c.last),
	}
	for _, peer := range c.peers {
		if !peer.retry.IsZero() {
			r.RetryRecords++
			r.EarliestRecordedRetry = earlierRecordedTime(r.EarliestRecordedRetry, peer.retry)
		}
	}
	var soleAnnouncer NileSyncSource
	var helloDeadline time.Time
	if w := c.announcements; w != nil {
		r.LiveConnections = len(w.peers)
		for _, peer := range w.peers {
			if r.LiveConnections == 1 { // not a prediction of which source could retry
				soleAnnouncer = peer.source
			}
			if !peer.helloDue.IsZero() {
				r.PendingHellos++
				helloDeadline = earlierRecordedTime(helloDeadline, peer.helloDue)
			}
		}
	}
	switch {
	case c.pending != nil:
		r.Stage, r.Peer, r.Deadline = NileSourceConnecting, c.peers[c.selected].peer, c.pending.until
	case c.announcementHandoff != nil && (c.paused || !c.announcementHandoff.canResumeHistory()):
		r.observeAnnouncementHandoff(c.announcementHandoff)
	case c.announcements != nil:
		r.observeAnnouncementWindow(c.announcements, soleAnnouncer, helloDeadline)
	case c.historyHandoff != nil && (c.paused || !c.historyHandoff.canResume()):
		r.observeHistoryHandoff(c.historyHandoff, c.sync.active)
	case c.sync.active != nil:
		a := c.sync.active
		r.Stage, r.Deadline = nileSourceStage(a.phase), a.deadline
		r.bindView(a.source, a.local)
		if a.fetch != nil {
			r.observeFetch(a.fetch)
		} else if a.phase == nileSyncAwaitingConsumer {
			r.Progress.AwaitingConsumer = true
		}
	case c.paused:
		r.Stage = NileSourcePaused
	case r.RetryRecords != 0 && r.RetryRecords == len(c.peers):
		r.Stage = NileSourceCooldownRecorded
	}
	return r
}

func observeNileSourceOutcome(last NileSourceOutcome) NileObservedSourceOutcome {
	r := NileObservedSourceOutcome{Kind: last.Kind, Source: last.Source, Stage: last.Stage}
	if last.Kind == NileStopAnnouncementIdleRecheck {
		// The idle driver records this concrete local value. Do not traverse
		// error chains or invoke any diagnostic methods from an observation.
		if idle, ok := last.Err.(NileAnnouncementIdleRecheck); ok {
			r.IdleReason = idle.Reason
			r.IdleAdmitted, r.IdleAwaitingHello = idle.Admitted, idle.AwaitingHello
			r.IdlePingSeen, r.IdleOldInventorySeen = idle.PingSeen, idle.OldInventorySeen
		}
	}
	return r
}

func earlierRecordedTime(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func (r *NileSourceObservation) bindView(source NileSyncSource, local NileChainSnapshot) {
	r.Source, r.Peer = source, source.Peer
	r.ViewKnown, r.ViewRevision, r.ViewHead = true, local.Revision, local.Head
}

func (r *NileSourceObservation) observeFetch(batch *nileFetchBatch) {
	r.AnchorKnown, r.Anchor = true, batch.anchor
	r.Progress = NileFetchProgress{Requested: len(batch.slots), Received: batch.received, BufferedBytes: batch.bufferedBytes}
}

func (r *NileSourceObservation) observeHistoryHandoff(h *nileHistoryHandoff, a *nileSyncAttempt) {
	r.Stage = NileSourceHistoryGuardReview
	r.bindView(h.result.Source, h.from)
	r.AnchorKnown, r.Anchor = true, h.result.Anchor
	if h.canResume() {
		r.Stage = NileSourcePaused
		return
	}
	if !h.closed && h.result.Reported == "" {
		r.Deadline = h.result.ResultDue
	}
	if a != nil && a.source == h.result.Source && a.phase == nileSyncAwaitingConsumer {
		r.Stage, r.Deadline = NileSourceConsumer, earlierRecordedTime(r.Deadline, a.deadline)
		r.Progress.AwaitingConsumer = true
	}
}

func (r *NileSourceObservation) observeAnnouncementHandoff(h *nileAnnouncementHandoff) {
	r.Announcement, r.Stage = true, NileSourceAnnouncementReview
	r.bindView(h.resolution.Source, h.from)
	r.AnchorKnown, r.Anchor = true, h.resolution.Parent
	if h.canResumeHistory() {
		r.Stage = NileSourcePaused
	} else if !h.closed {
		r.Deadline = h.due
		if h.resolution.Status == NileAnnouncementWaitingResult {
			r.Stage = NileSourceConsumer
			r.Progress.AwaitingConsumer = true
		}
	}
}

func (r *NileSourceObservation) observeAnnouncementWindow(w *nileAnnouncementWindow, soleSource NileSyncSource, helloDeadline time.Time) {
	r.Announcement, r.Stage, r.Deadline = true, NileSourceAnnouncements, helloDeadline
	r.bindView(soleSource, w.local)
	switch {
	case w.fetch != nil && w.fetch.batch != nil:
		f := w.fetch
		r.Source, r.Peer, r.Deadline = f.source, f.source.Peer, f.until
		r.Stage = NileSourceBlocks
		if f.batch.received != 0 {
			r.Stage = NileSourceBatch
		}
		r.observeFetch(f.batch)
	case w.round != nil:
		// A retained round is not proof that a retry is due or available.
		r.Stage = NileSourceAnnouncementEvidenceWait
		r.Deadline = earlierRecordedTime(r.Deadline, w.round.until)
	default:
		if r.PendingHellos != 0 && r.PendingHellos == r.LiveConnections {
			r.Stage = NileSourceHello
		}
		if w.idle != nil {
			r.Deadline = earlierRecordedTime(r.Deadline, w.idle.at)
		}
	}
}
