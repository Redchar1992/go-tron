package p2p

import (
	"fmt"
	"time"
)

// NileDeferredHelloRecheck is a local Pause diagnostic. Last.Source and
// Last.Kind still describe the lost pending connection; Hint describes a
// different, already retired connection's HELLO claim, not a proven block
// or ancestor. Resume requires an independent historical exchange.
type NileDeferredHelloRecheck struct {
	Hint       NileAnnouncementRecovery
	ObservedAt time.Time
	Next       NileAdmissionAction
	cause      error
}

func (d NileDeferredHelloRecheck) Error() string {
	return fmt.Sprintf("no pending announcement HELLOs remain; recheck history after earlier head claim %d/%x",
		d.Hint.Announced.Number, d.Hint.Announced.ID)
}

func (d NileDeferredHelloRecheck) Unwrap() error { return d.cause }

func (w *nileAnnouncementWindow) initialLimitedAdmission() bool {
	return w.recheckFirstRound && w.idle != nil && !w.admittedOnce && w.fetch == nil && w.round == nil
}

// An unaligned HELLO must still be rejected while another peer is pending.
// Checking it as a possible later hint cannot change that rejection, retire
// another source, or move either deadline. A checked hint lives at most until
// this window's original idle cutoff, not until a new deadline on that peer.
func (c *NileSourceCoordinator) deferredAheadHello(w *nileAnnouncementWindow, peer nileAnnouncer,
	claims *PeerChain, rejection error, now time.Time) *NileAnnouncementRecovery {
	reject, ok := rejection.(*NileInitialSyncError)
	if !ok || reject.Reason != NileAnnouncementUnaligned || claims == nil || claims.Head.Number <= w.local.Head.Number ||
		!w.initialLimitedAdmission() || len(w.peers) < 2 || w.deferredHello != nil || !now.Before(w.idle.at) {
		return nil
	}
	head, err := w.checkAheadHello(*claims, c.opts.Sync.MaxHeight)
	if err != nil || w.view.CheckRevision(w.local.Revision) != nil {
		return nil
	}
	now = c.sync.now()
	if !now.Before(peer.helloDue) || !now.Before(w.idle.at) {
		return nil
	}
	return &NileAnnouncementRecovery{Source: peer.source, ViewRevision: w.local.Revision,
		LocalHead: w.local.Head, Announced: head, Reason: NileAnnouncementHelloAhead}
}

func isPendingHelloLoss(kind NileSourceStop) bool {
	return kind == NileStopSourceTimeout || kind == NileStopSourceDisconnected
}

// Called only after Poll has checked the view, retired due HELLOs and
// honored the original idle deadline. Do not pick a source or open a
// connection. The last loss retains its existing attribution and cause.
func (c *NileSourceCoordinator) stopAfterPendingHelloLoss(w *nileAnnouncementWindow, now time.Time) bool {
	hint, loss := w.deferredHello, c.last
	if hint == nil || len(w.peers) != 0 || !w.initialLimitedAdmission() || !isPendingHelloLoss(loss.Kind) {
		return false
	}
	d := NileDeferredHelloRecheck{Hint: *hint, ObservedAt: now, Next: NileVerifyAncestor, cause: loss.Err}
	c.leaveAnnouncements(loss.Source, loss.Kind, d)
	return true
}
