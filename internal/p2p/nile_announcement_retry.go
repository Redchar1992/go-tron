package p2p

import (
	"encoding/hex"
	"time"
)

const (
	// Poll reports this stage, with a proposed Source, when the caller may
	// take a saved retry. Requested is still zero; no message was issued.
	NileSourceAnnouncementRetry NileSourceStage = "announcement_retry_ready"

	NileAnnouncementRetryNoEvidence NileSyncReason      = "announcement_retry_no_evidence"
	NileAnnouncementRetryExpired    NileSyncReason      = "announcement_retry_expired"
	NileAnnouncementRetryExhausted  NileSyncReason      = "announcement_retry_sources_exhausted"
	NileWaitForFreshAnnouncement    NileAdmissionAction = "wait_for_fresh_announcement"
)

type nileAnnouncementOffer struct {
	source NileSyncSource
	used   bool
}

// One complete block ID on the window's pinned view. Each configured peer
// has at most one bit of evidence (its admitted generation) or a spent slot.
// The cutoff is local policy, not a statement about any peer's cache TTL.
type nileAnnouncementRound struct {
	point  NileChainPoint
	until  time.Time
	offers map[string]nileAnnouncementOffer
}

func (r *nileAnnouncementRound) remember(source NileSyncSource) {
	if !r.offers[source.Peer].used {
		r.offers[source.Peer] = nileAnnouncementOffer{source: source}
	}
}

func (r *nileAnnouncementRound) spent() int {
	n := 0
	for _, offer := range r.offers {
		if offer.used {
			n++
		}
	}
	return n
}

// storedAnnouncer is non-consuming and has a deterministic configured order.
// An old ticket for a different generation is never sufficient to send.
func (c *NileSourceCoordinator) storedAnnouncer(w *nileAnnouncementWindow, now time.Time) NileSyncSource {
	r := w.round
	if r == nil || !now.Before(r.until) {
		return NileSyncSource{}
	}
	for _, configured := range c.peers {
		offer, ok := r.offers[configured.peer]
		if !ok || offer.used {
			continue
		}
		peer, attached := w.peers[configured.peer]
		if attached && peer.source == offer.source && peer.helloDue.IsZero() {
			return offer.source
		}
	}
	return NileSyncSource{}
}

// TakeAnnouncementRetry consumes at most one eligible saved offer after the
// live request times out or its source disconnects. It may be called after
// Poll, or directly to advance the request deadline without an inbound
// packet. The returned request has its own deadline, within the fixed round
// cutoff. Recheck source, revision and deadline before sending queued bytes.
// This also explains why there is no retry. In the legacy path, on expiry
// or exhaustion the caller can StopAnnouncements and Resume history. In a
// limited history handoff, Poll also schedules and stops the failed round.
func (c *NileSourceCoordinator) TakeAnnouncementRetry() (*NileFetchRequest, error) {
	w := c.announcements
	if w == nil || c.announcementHandoff != nil {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no announcement window eligible for retries")
	}
	if err := c.checkAnnouncementView(w); err != nil {
		return nil, err
	}
	now := c.sync.now()
	if err := c.advanceBoundedAnnouncementRound(w, now); err != nil {
		return nil, err
	}
	if f := w.fetch; f != nil {
		if f.batch == nil || now.Before(f.until) {
			return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "announcement request or handoff already exists")
		}
		if err := c.expireAnnouncer(f.source); c.announcements != w {
			return nil, err // buffered limited candidate stopped locally, not a retry
		}
	}
	round := w.round
	if round == nil {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no failed announcement request eligible for retry")
	}
	if !now.Before(round.until) {
		return nil, nileSyncReject(NileAnnouncementRetryExpired, NileVerifyAncestor, "the same-block announcement round has expired")
	}
	if source := c.storedAnnouncer(w, now); source.Connection != 0 {
		return c.issueAnnouncedFetch(w, source, round.point, now)
	}
	if round.spent() == len(c.peers) {
		return nil, nileSyncReject(NileAnnouncementRetryExhausted, NileVerifyAncestor, "all configured sources were tried in this announcement round")
	}
	return nil, nileSyncReject(NileAnnouncementRetryNoEvidence, NileWaitForFreshAnnouncement, "no still-admitted source offered this complete block ID")
}

func (c *NileSourceCoordinator) issueAnnouncedFetch(w *nileAnnouncementWindow, source NileSyncSource,
	p NileChainPoint, now time.Time) (*NileFetchRequest, error) {
	deadline := now.Add(c.opts.Sync.Timeout)
	if w.round != nil && w.round.until.Before(deadline) {
		deadline = w.round.until
	}
	plan := &NileInitialFetchPlan{Source: source, ViewRevision: w.local.Revision, Anchor: w.local.Head,
		IDs: []PeerBlock{{Number: p.Number, ID: hex.EncodeToString(p.ID[:])}}}
	batch, wire, err := newNileFetchBatch(plan, c.opts.Fetch)
	if err != nil {
		c.leaveAnnouncements(source, NileStopLocal, err)
		return nil, err
	}
	if err := c.checkAnnouncementView(w); err != nil {
		return nil, err
	}
	checkedAt := c.sync.now()
	if err := c.checkBoundedRoundCutoff(w, checkedAt); err != nil {
		return nil, err
	}
	if !checkedAt.Before(deadline) {
		return nil, c.expireAnnouncementWork(source)
	}
	if err := w.checkIdleCutoff(checkedAt); err != nil {
		return nil, err
	}
	if w.round == nil {
		// One additional local timeout beyond the original deadline. New
		// packet copies and retries can never slide this absolute cutoff.
		w.round = &nileAnnouncementRound{point: p, until: deadline.Add(c.opts.Sync.Timeout),
			offers: make(map[string]nileAnnouncementOffer)}
	}
	w.round.offers[source.Peer] = nileAnnouncementOffer{source: source, used: true}
	w.fetch = &nileAnnouncedFetch{source: source, point: p, until: deadline, batch: batch}
	w.idle = nil // only the initial observation ends, not validation or recovery
	return &NileFetchRequest{Source: source, ViewRevision: w.local.Revision, Deadline: deadline,
		Requested: 1, Message: wire}, nil
}
