package p2p

import (
	"fmt"
	"time"
)

const NileObserveAnnouncementFollowUp NileSourceStop = "later_announcement_deferred"

// NileAnnouncementFollowUpHint is a read-only observation in Poll().Last.
// The higher ID has no known parent here. It is not a saved offer, proof,
// or permission to fetch. The next window needs new admission and evidence.
type NileAnnouncementFollowUpHint struct {
	Source       NileSyncSource
	ViewRevision uint64
	LocalHead    NileChainPoint
	Pending      NileChainPoint
	Announced    NileChainPoint
	Deadline     time.Time
}

func (h NileAnnouncementFollowUpHint) Error() string {
	return fmt.Sprintf("announcement %d/%x deferred while checking direct successor %d/%x", h.Announced.Number, h.Announced.ID, h.Pending.Number, h.Pending.ID)
}

// At most one unverified hint, identified by its original admitted
// generation. It lives only as long as this particular fetch/body slot.
type nileAnnouncementFollowUp struct {
	source NileSyncSource
	point  NileChainPoint
}

func (w *nileAnnouncementWindow) protectedAnnouncedSuccessor(now time.Time) *nileAnnouncedFetch {
	f := w.fetch
	if !w.recheckFirstRound || f == nil || f.batch == nil || f.point.Number-w.local.Head.Number != 1 ||
		f.batch.anchor != w.local.Head || !now.Before(f.until) {
		return nil
	}
	if peer, ok := w.peers[f.source.Peer]; !ok || peer.source != f.source || !peer.helloDue.IsZero() {
		return nil
	}
	return f
}

func (w *nileAnnouncementWindow) followUpObservation(now time.Time) (NileAnnouncementFollowUpHint, bool) {
	f := w.protectedAnnouncedSuccessor(now)
	if f == nil || f.followUp.point.Number == 0 {
		return NileAnnouncementFollowUpHint{}, false
	}
	h := f.followUp
	if peer, ok := w.peers[h.source.Peer]; !ok || peer.source != h.source || !peer.helloDue.IsZero() {
		return NileAnnouncementFollowUpHint{}, false
	}
	return NileAnnouncementFollowUpHint{Source: h.source, ViewRevision: w.local.Revision,
		LocalHead: w.local.Head, Pending: f.point, Announced: h.point, Deadline: f.until}, true
}
