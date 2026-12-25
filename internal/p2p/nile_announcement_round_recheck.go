package p2p

import (
	"fmt"
	"time"
)

const (
	NileSourceAnnouncementEvidenceWait NileSourceStage = "awaiting_same_block_announcement_evidence"
	NileStopAnnouncementRoundRecheck   NileSourceStop  = "first_announcement_round_recheck"
	NileAnnouncementRetryAborted       NileSyncReason  = "first_announcement_round_aborted"
)

// NileAnnouncementRoundRecheck is a local stop, not evidence of peer fault
// or readiness. Resume explicitly to reacquire the trusted history view.
type NileAnnouncementRoundRecheck struct {
	Reason       NileSyncReason
	Local        NileChainSnapshot
	Announced    NileChainPoint
	Cutoff       time.Time
	ObservedAt   time.Time
	SourcesTried int
	Next         NileAdmissionAction
}

func (r NileAnnouncementRoundRecheck) Error() string {
	return fmt.Sprintf("first announcement round for %d/%x ended (%s); recheck history", r.Announced.Number, r.Announced.ID, r.Reason)
}

func (r NileAnnouncementRoundRecheck) Unwrap() error {
	return nileSyncReject(r.Reason, r.Next, "%s", r.Error())
}

func (w *nileAnnouncementWindow) unfinishedBoundedRound() *nileAnnouncementRound {
	if !w.recheckFirstRound {
		return nil
	}
	if f := w.fetch; f != nil && (f.batch == nil || f.batch.received != 0) {
		return nil // the buffered candidate belongs to the consumer, not the retry round
	}
	return w.round
}

func (w *nileAnnouncementWindow) atBoundedRoundCutoff(now time.Time) bool {
	r := w.unfinishedBoundedRound()
	return r != nil && !now.Before(r.until)
}

func (c *NileSourceCoordinator) stopBoundedAnnouncementRound(w *nileAnnouncementWindow, now time.Time, reason NileSyncReason) error {
	r := w.round
	d := NileAnnouncementRoundRecheck{Reason: reason, Local: w.local, Announced: r.point, Cutoff: r.until,
		ObservedAt: now, SourcesTried: r.spent(), Next: NileVerifyAncestor}
	c.leaveAnnouncements(NileSyncSource{}, NileStopAnnouncementRoundRecheck, d)
	return d
}

func (c *NileSourceCoordinator) checkBoundedRoundCutoff(w *nileAnnouncementWindow, now time.Time) error {
	if c.announcementHandoff == nil && w.atBoundedRoundCutoff(now) {
		return c.stopBoundedAnnouncementRound(w, now, NileAnnouncementRetryExpired)
	}
	return nil
}

// Honor the round cutoff before expiring any individual request. A retry's
// request deadline can be clipped to that local cutoff, not a separate peer
// timeout. No new request is made here, even when an offer is ready.
func (c *NileSourceCoordinator) advanceBoundedAnnouncementRound(w *nileAnnouncementWindow, now time.Time) error {
	r := w.unfinishedBoundedRound()
	if r == nil || c.announcementHandoff != nil {
		return nil
	}
	if err := c.checkBoundedRoundCutoff(w, now); err != nil {
		return err
	}
	if f := w.fetch; f != nil && !now.Before(f.until) {
		_ = c.expireAnnouncer(f.source)
	}
	if w.fetch == nil && r.spent() == len(c.peers) {
		return c.stopBoundedAnnouncementRound(w, now, NileAnnouncementRetryExhausted)
	}
	return nil
}

func (c *NileSourceCoordinator) advanceBoundedRoundForSource(w *nileAnnouncementWindow, source NileSyncSource, now time.Time) error {
	if w.unfinishedBoundedRound() == nil {
		return nil
	}
	if err := c.advanceBoundedAnnouncementRound(w, now); err != nil {
		return err
	}
	_, err := c.lookupAnnouncer(w, source) // advancing may have retired this generation
	return err
}
