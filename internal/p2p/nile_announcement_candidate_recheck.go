package p2p

import (
	"errors"
	"fmt"
	"time"
)

const NileStopAnnouncementCandidateRecheck NileSourceStop = "unhanded_announcement_candidate_recheck"

type NileAnnouncementCandidateReason string

const (
	NileAnnouncementCandidateExpired      NileAnnouncementCandidateReason = "take_deadline_expired"
	NileAnnouncementCandidateDisconnected NileAnnouncementCandidateReason = "connection_lost_before_take"
	NileAnnouncementCandidateCancelled    NileAnnouncementCandidateReason = "operator_cancelled_before_take"
	NileAnnouncementCandidateViewInvalid  NileAnnouncementCandidateReason = "view_unavailable_before_take"
	NileAnnouncementCandidateInterrupted  NileAnnouncementCandidateReason = "stopped_before_take"
)

// NileAnnouncementCandidateRecheck describes a local stop before the body
// left the window. Local is the original pinned snapshot; it need not still
// be current. Source identifies the owner of the released bytes, not a
// fault attribution. Resume acquires a new history view; no receipt exists.
type NileAnnouncementCandidateRecheck struct {
	Reason          NileAnnouncementCandidateReason
	Local           NileChainSnapshot
	Candidate       NileChainPoint
	Source          NileSyncSource
	Deadline        time.Time
	ObservedAt      time.Time
	ReleasedBytes   int
	DroppedFollowUp bool
	Next            NileAdmissionAction
	cause           error
}

func (r NileAnnouncementCandidateRecheck) Error() string {
	return fmt.Sprintf("released unhanded announcement %d/%x (%s); recheck history from a current view", r.Candidate.Number, r.Candidate.ID, r.Reason)
}

func (r NileAnnouncementCandidateRecheck) Unwrap() error { return r.cause }

func (w *nileAnnouncementWindow) bufferedLimitedAnnouncement() *nileAnnouncedFetch {
	if w != nil && w.recheckFirstRound && w.fetch != nil && w.fetch.batch != nil && w.fetch.batch.received != 0 {
		return w.fetch
	}
	return nil
}

func (c *NileSourceCoordinator) checkBufferedAnnouncementDeadline(w *nileAnnouncementWindow, now time.Time) error {
	if f := w.bufferedLimitedAnnouncement(); f != nil && c.announcementHandoff == nil && !now.Before(f.until) {
		return c.expireAnnouncer(f.source)
	}
	return nil
}

func releaseBufferedAnnouncement(w *nileAnnouncementWindow, f *nileAnnouncedFetch, kind NileSourceStop,
	cause error, now time.Time) NileAnnouncementCandidateRecheck {
	var viewErr *NileAdmissionError
	reason := NileAnnouncementCandidateInterrupted
	switch {
	case kind == NileStopCancelled:
		reason = NileAnnouncementCandidateCancelled // explicit cancellation is not timeout
	case errors.As(cause, &viewErr) && (viewErr.Next == NileInspectLocalView || viewErr.Next == NileRefreshLocalView):
		reason = NileAnnouncementCandidateViewInvalid
	case !now.Before(f.until):
		reason = NileAnnouncementCandidateExpired
	case kind == NileStopSourceDisconnected:
		reason = NileAnnouncementCandidateDisconnected
	}
	r := NileAnnouncementCandidateRecheck{Reason: reason, Local: w.local, Candidate: f.point, Source: f.source,
		Deadline: f.until, ObservedAt: now, ReleasedBytes: f.batch.bufferedBytes,
		DroppedFollowUp: f.followUp.point.Number != 0, Next: NileVerifyAncestor, cause: cause}
	w.fetch, w.round = nil, nil // neither the body nor its hint survives the stop
	return r
}
