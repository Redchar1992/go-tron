package p2p

import (
	"encoding/hex"
	"time"
)

const (
	NileSourceAnnouncements     NileSourceStage = "listening_for_block_announcements"
	NileStopAnnouncementHistory NileSourceStop  = "announcement_needs_history"
	NileAnnouncementUnaligned   NileSyncReason  = "announcement_peer_head_unaligned"
	NileAnnouncementHelloAhead  NileSyncReason  = "announcement_hello_ahead"
)

// NileAnnouncementRecovery is emitted once, instead of a block request. All
// live connections from that window are now retired. Resume, select/attach
// a fresh connection and use the historical HELLO/summary path to verify
// ancestry again. Announced is a claim, not an anchor or a rollback target;
// for NileAnnouncementHelloAhead it is the peer's HELLO head.
type NileAnnouncementRecovery struct {
	Source       NileSyncSource
	ViewRevision uint64
	LocalHead    NileChainPoint
	Announced    NileChainPoint
	Reason       NileSyncReason
}

type nileAnnouncer struct {
	source   NileSyncSource
	helloDue time.Time // zero only after admission
}

type nileAnnouncedFetch struct {
	source   NileSyncSource
	point    NileChainPoint
	until    time.Time
	batch    *nileFetchBatch // owned until handoff or retirement
	followUp nileAnnouncementFollowUp
}

type nileAnnouncementWindow struct {
	view  NileHelloChainView
	local NileChainSnapshot
	peers map[string]nileAnnouncer
	fetch *nileAnnouncedFetch    // one global request/body slot
	round *nileAnnouncementRound // only same-ID source metadata behind it
	idle  *nileAnnouncementIdleWatch
	// Opening a window is provisional until its first fresh HELLO is handed
	// out. If the view changes before then, retain the original handoff.
	recovery  *nileAnnouncementHandoff
	headMatch *nileHeadMatchProof // provisional until the first fresh local HELLO
	// A history-to-limited-live window or its explicitly timed, verified
	// continuation owns the unsuccessful first-round cutoff.
	recheckFirstRound bool
	admittedOnce      bool                      // do not redirect a window that already admitted a source
	deferredHello     *NileAnnouncementRecovery // at most one hint from a retired, unaligned connection
}

// StartAnnouncements opens an explicit, read-only window on the current
// trusted local head. It cannot interrupt history or assume that any received
// candidate has been applied. A new local revision requires a new window and
// freshly admitted connections; an already handed-off view is not re-armed.
// The legacy entry does not opt into an idle recheck.
func (c *NileSourceCoordinator) StartAnnouncements() error {
	return c.startAnnouncements(0)
}

func (c *NileSourceCoordinator) startAnnouncements(idleWait time.Duration) error {
	if c.maintenancePaused() {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "resume from maintenance before opening an announcement window")
	}
	if c.historyHandoff != nil {
		return nileSyncReject(NileHistoryGuardPending, NileIgnoreSyncMessage, "guarded history must be reconciled and reopened through fresh historical admission")
	}
	if c.announcements != nil || c.pending != nil || c.sync.active != nil || c.source.Connection != 0 {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "another sync mode or selection is active")
	}
	handoff := c.announcementHandoff
	if handoff != nil && (!handoff.canResumeHistory() || handoff.resolution.Status != NileAnnouncementCanonicalIncluded) {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "live handoff has not been verified as included")
	}
	view, local, err := c.acquireAnnouncementView()
	if err == nil && handoff != nil {
		err = handoff.verifyRecovery(view, local, &c.helloContinuity)
	}
	if err == nil {
		err = c.helloContinuity.verify(view, local)
	}
	if err != nil {
		var source NileSyncSource
		if handoff != nil {
			if handoff.canResumeHistory() {
				handoff.withdrawRecovery(err)
			}
			source = handoff.resolution.Source
		}
		c.leaveAnnouncements(source, NileStopLocal, err)
		return err
	}
	w, err := c.newAnnouncementWindow(view, local, idleWait)
	if err != nil {
		return err
	}
	w.recovery = handoff
	w.recheckFirstRound = idleWait > 0 && handoff != nil && handoff.boundedWindow
	c.announcements = w
	c.announcementHandoff = nil
	return nil
}

func (c *NileSourceCoordinator) newAnnouncementWindow(view NileHelloChainView, local NileChainSnapshot, idleWait time.Duration) (*nileAnnouncementWindow, error) {
	if c.announcedFrom != nil && c.announcedFrom.Revision == local.Revision {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "this view already handed off an announced candidate")
	}
	if local.Head.Number >= c.opts.Sync.MaxHeight {
		return nil, nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "announcement height ceiling leaves no room above local head")
	}
	w := &nileAnnouncementWindow{view: view, local: local, peers: make(map[string]nileAnnouncer)}
	if idleWait > 0 {
		now := c.sync.now()
		w.idle = &nileAnnouncementIdleWatch{started: now, at: now.Add(idleWait)}
	}
	return w, nil
}

func (c *NileSourceCoordinator) acquireAnnouncementView() (NileHelloChainView, NileChainSnapshot, error) {
	view, err := c.acquire()
	if err != nil {
		return nil, NileChainSnapshot{}, nileReadError("acquire announcement view", err)
	}
	if view == nil {
		return nil, NileChainSnapshot{}, nileReject(NileInvalidLocalView, NileInspectLocalView, "no local announcement view")
	}
	local, err := snapshotNileHello(view)
	return view, local, err
}

// AttachAnnouncer hands off a P06-style local HELLO once on a fresh caller-
// supplied connection. A configured peer still cannot announce until its own
// HELLO passes the comparable-solid and exact canonical-head checks.
func (c *NileSourceCoordinator) AttachAnnouncer(source NileSyncSource, endpoint NileHelloEndpoint,
	startedAtMillis int64) (*NileLocalHello, error) {
	if c.announcementHandoff != nil {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "announcement consumer needs resolution")
	}
	w := c.announcements
	slot := c.announcementSourceSlot(source.Peer)
	if w == nil || slot < 0 {
		return nil, nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "not in the configured announcement window")
	}
	if m := w.headMatch; m != nil && source.Peer != m.source.Peer {
		return nil, nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "first connection must be a fresh connection to the matched peer")
	}
	now := c.sync.now()
	if err := w.checkIdleCutoff(now); err != nil {
		return nil, err
	}
	if _, attached := w.peers[source.Peer]; attached || source.Connection <= c.credential ||
		now.Before(c.peers[slot].retry) {
		return nil, nileSyncReject(NileSyncNeedConnection, NileOpenFreshConnection, "require an unused connection for an eligible announcer")
	}
	c.credential = source.Connection
	from, err := makeNileHelloEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	if startedAtMillis <= 0 {
		return nil, nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "require positive local connection start time in milliseconds")
	}
	view := w.view
	var local NileChainSnapshot
	if h := w.recovery; h != nil {
		view, local, err = c.acquireAnnouncementView()
		if err == nil {
			err = h.verifyRecovery(view, local, &c.helloContinuity)
		}
	} else if m := w.headMatch; m != nil {
		view, local, err = c.acquireAnnouncementView()
		if err == nil {
			err = m.verify(view, local)
		}
	} else {
		local, err = snapshotNileHello(view)
	}
	if err == nil {
		err = c.helloContinuity.verify(view, local)
	}
	if err == nil && local != w.local {
		if local.Revision == w.local.Revision {
			err = nileReject(NileInvalidLocalView, NileInspectLocalView, "announcement window snapshot changed without a new revision")
		} else {
			err = nileReject(NileStaleLocalView, NileRefreshLocalView, "announcement window no longer matches the current view")
		}
	}
	if err != nil {
		c.leaveAnnouncements(source, NileStopLocal, err)
		return nil, err
	}
	message, err := marshalNileLocalHello(local, from, startedAtMillis)
	if err != nil {
		return nil, err
	}
	due := now.Add(c.opts.Sync.Timeout)
	now = c.sync.now()
	if err := c.checkBufferedAnnouncementDeadline(w, now); err != nil {
		return nil, err
	}
	if err := c.advanceBoundedAnnouncementRound(w, now); err != nil {
		return nil, err
	}
	if !now.Before(due) {
		return nil, c.expireAnnouncementWork(source)
	}
	if err := w.checkIdleCutoff(now); err != nil {
		return nil, err
	}
	w.view = view
	w.peers[source.Peer] = nileAnnouncer{source: source, helloDue: due}
	if w.deferredHello != nil && w.deferredHello.Source.Peer == source.Peer {
		w.deferredHello = nil // a fresh generation supersedes its old claim
	}
	w.recovery = nil
	w.headMatch = nil
	if w.idle != nil {
		w.idle.attached = true
	}
	c.helloContinuity.handedOut(local)
	return &NileLocalHello{Source: source, ViewRevision: local.Revision, Deadline: due, Message: message}, nil
}

func (c *NileSourceCoordinator) announcementSourceSlot(peer string) int {
	for i := range c.peers {
		if c.peers[i].peer == peer {
			return i
		}
	}
	return -1
}

func (c *NileSourceCoordinator) checkAnnouncementView(w *nileAnnouncementWindow) error {
	if err := w.view.CheckRevision(w.local.Revision); err != nil {
		err := nileReadError("recheck announcement view", err)
		c.leaveAnnouncements(NileSyncSource{}, NileStopLocal, err)
		return err
	}
	// View validity takes priority. Once a limited candidate is buffered,
	// a late frame must not replace its local expiry with a new mode choice.
	if w.bufferedLimitedAnnouncement() != nil {
		return c.checkBufferedAnnouncementDeadline(w, c.sync.now())
	}
	return nil
}

// A leading HELLO is only a reason to check history, not permission to
// announce or an ancestor proof. Before suggesting history, require its
// solid claim to be comparable even if it is in the local unfinalized tail.
func (w *nileAnnouncementWindow) checkAheadHello(claims PeerChain, ceiling int64) (NileChainPoint, error) {
	compared, reject := checkNilePeerHistory(claims, w.local, w.view)
	if reject != nil {
		return NileChainPoint{}, reject
	}
	if claims.Head.Number > ceiling {
		return NileChainPoint{}, nileSyncReject(NileSyncHeightLimit, NileSelectAnotherPeer, "advertised head exceeds local height ceiling")
	}
	if !compared {
		if claims.Solid.Number > w.local.Head.Number {
			return NileChainPoint{}, nileSyncReject(NileAnnouncementUnaligned, NileVerifyAncestor, "peer solid is above the local head and cannot be compared")
		}
		id, err := w.canonicalID(claims.Solid.Number)
		if err != nil {
			return NileChainPoint{}, err
		}
		if claims.Solid.ID != hex.EncodeToString(id[:]) {
			return NileChainPoint{}, nileReject(NileSolidConflict, NileSelectAnotherPeer,
				"peer solid %d/%s != local canonical %x", claims.Solid.Number, claims.Solid.ID, id)
		}
	}
	raw, err := hex.DecodeString(claims.Head.ID)
	if err != nil || len(raw) != len(w.local.Head.ID) {
		return NileChainPoint{}, nileReject(NileInvalidHello, NileSelectAnotherPeer, "invalid advertised head ID")
	}
	return NileChainPoint{Number: claims.Head.Number, ID: [32]byte(raw)}, nil
}

func (c *NileSourceCoordinator) admitAnnouncer(w *nileAnnouncementWindow, peer nileAnnouncer, message []byte) (NileSourceMessages, error) {
	var ahead NileChainPoint
	out := NileSourceMessages{}
	claims, err := InspectNileHello(message)
	kind := NileStopSourceRejected
	if err != nil {
		err = &NileAdmissionError{NileInvalidHello, NileSelectAnotherPeer, err}
	} else if w.initialLimitedAdmission() && len(w.peers) == 1 &&
		claims.Head.Number > w.local.Head.Number {
		// Only during the first admission, with no other pending
		// connection. The idle timer has not yielded to a block request.
		ahead, err = w.checkAheadHello(*claims, c.opts.Sync.MaxHeight)
	} else {
		err = checkNilePeerAtHead(*claims, w.local, w.view)
	}
	if reject, ok := err.(*NileAdmissionError); ok && (reject.Next == NileInspectLocalView || reject.Next == NileRefreshLocalView) {
		kind = NileStopLocal
	}
	if viewErr := c.checkAnnouncementView(w); viewErr != nil {
		return out, viewErr
	}
	now := c.sync.now()
	if err := c.checkBoundedRoundCutoff(w, now); err != nil {
		return out, err
	}
	if !now.Before(peer.helloDue) {
		return out, c.expireAnnouncementWork(peer.source)
	}
	if err != nil {
		if kind == NileStopLocal {
			c.leaveAnnouncements(peer.source, kind, err)
		} else {
			hint := c.deferredAheadHello(w, peer, claims, err, now)
			_ = c.removeAnnouncer(peer.source, kind, err)
			if hint != nil && c.announcements == w {
				w.deferredHello = hint // retain only after the hint's own connection is retired
			}
		}
		return out, err
	}
	if err := w.checkIdleCutoff(now); err != nil {
		return out, err
	}
	if ahead.Number != 0 {
		return c.announcementHistory(w, peer.source, ahead, NileAnnouncementHelloAhead), nil
	}
	peer.helloDue = time.Time{}
	w.peers[peer.source.Peer] = peer
	w.admittedOnce = true
	w.deferredHello = nil
	return out, nil
}

func (c *NileSourceCoordinator) lookupAnnouncer(w *nileAnnouncementWindow, source NileSyncSource) (nileAnnouncer, error) {
	peer, ok := w.peers[source.Peer]
	if !ok || source != peer.source {
		return nileAnnouncer{}, nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "not this window's connection generation")
	}
	return peer, nil
}

func (c *NileSourceCoordinator) removeAnnouncer(source NileSyncSource, kind NileSourceStop, cause error) error {
	w := c.announcements
	if _, err := c.lookupAnnouncer(w, source); err != nil {
		return err
	}
	if f := w.bufferedLimitedAnnouncement(); f != nil && f.source == source && c.announcementHandoff == nil {
		c.leaveAnnouncements(source, kind, cause)
		return nil
	}
	delete(w.peers, source.Peer)
	if !isPendingHelloLoss(kind) {
		w.deferredHello = nil // cancellation or rejection is not loss of a pending HELLO
	}
	if c.announcementHandoff != nil {
		return nil // connection lifetime no longer decides the local outcome
	}
	if f := w.fetch; f != nil && f.followUp.source == source {
		f.followUp = nileAnnouncementFollowUp{}
	}
	if round := w.round; round != nil {
		if offer, ok := round.offers[source.Peer]; ok && offer.source == source && !offer.used {
			delete(round.offers, source.Peer)
		}
	}
	if w.fetch != nil && w.fetch.source == source && w.fetch.batch != nil {
		if w.fetch.batch.received != 0 && kind == NileStopSourceDisconnected {
			kind = NileStopConsumer
		}
		if kind != NileStopSourceTimeout && kind != NileStopSourceDisconnected {
			if w.unfinishedBoundedRound() != nil {
				// A cancellation or rejected response is not an eligible
				// silent-source retry. Do not forget the fixed round and
				// start over on another packet in the limited window.
				_ = c.stopBoundedAnnouncementRound(w, c.sync.now(), NileAnnouncementRetryAborted)
				return nil
			}
			w.round = nil // cancellation, rejection and local wait are not silent-source failover
		}
		w.fetch = nil
	}
	c.last = NileSourceOutcome{Kind: kind, Source: source, Stage: NileSourceAnnouncements, Err: cause}
	return nil
}

func (c *NileSourceCoordinator) expireAnnouncer(source NileSyncSource) error {
	err := nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "announcement HELLO or block deadline expired")
	kind := NileStopSourceTimeout
	if f := c.announcements.fetch; f != nil && f.source == source && f.batch != nil && f.batch.received != 0 {
		kind = NileStopConsumer
	}
	_ = c.removeAnnouncer(source, kind, err)
	return err
}

func (c *NileSourceCoordinator) expireAnnouncementWork(source NileSyncSource) error {
	err := nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "deadline passed during local announcement processing")
	c.leaveAnnouncements(source, NileStopLocal, err)
	return err
}

// StopAnnouncements discards the current window without resuming history.
// It closes the report window without claiming that the consumer stopped
// applying anything, even if a recheck already retired the peers.
func (c *NileSourceCoordinator) StopAnnouncements() {
	handoff := c.announcementHandoff
	if c.announcements == nil && (handoff == nil || handoff.closed) {
		return
	}
	var source NileSyncSource
	if handoff != nil {
		handoff.closeUnresolved()
		source = handoff.resolution.Source
	}
	c.leaveAnnouncements(source, NileStopCancelled, nil)
}

func (c *NileSourceCoordinator) leaveAnnouncements(source NileSyncSource, kind NileSourceStop, cause error) {
	w := c.announcements
	stage := NileSourceAnnouncements
	if f := w.bufferedLimitedAnnouncement(); f != nil && c.announcementHandoff == nil && kind != NileStopAnnouncementHistory {
		// A validated body that never left the coordinator is not a
		// consumer outcome. Keep only a local recovery diagnostic.
		cause = releaseBufferedAnnouncement(w, f, kind, cause, c.sync.now())
		source, kind, stage = NileSyncSource{}, NileStopAnnouncementCandidateRecheck, NileSourceBatch
	}
	if w != nil && w.recovery != nil {
		h := w.recovery
		if h.canResumeHistory() {
			h.withdrawRecovery(cause)
		}
		c.announcementHandoff = h
	}
	c.announcements, c.paused = nil, true
	c.last = NileSourceOutcome{Kind: kind, Source: source, Stage: stage, Err: cause}
}

func (c *NileSourceCoordinator) pollAnnouncements() NileSourceReport {
	w := c.announcements
	if c.checkAnnouncementView(w) != nil {
		return c.Poll() // window retired; any provisional recovery is back under review
	}
	now := c.sync.now()
	if c.advanceBoundedAnnouncementRound(w, now) != nil {
		return c.Poll() // local stop; leave it to the caller to resume history
	}
	r := NileSourceReport{Stage: NileSourceAnnouncements}
	for _, configured := range c.peers {
		p, ok := w.peers[configured.peer]
		if !ok || p.helloDue.IsZero() {
			continue
		}
		if !now.Before(p.helloDue) {
			_ = c.expireAnnouncer(p.source)
		} else if r.Until.IsZero() || p.helloDue.Before(r.Until) {
			r.Until = p.helloDue
		}
	}
	if f := w.fetch; f != nil {
		switch {
		case !now.Before(f.until):
			_ = c.expireAnnouncer(f.source)
			if c.announcements != w {
				return c.Poll() // unhanded candidate retired the limited window
			}
		default:
			r.Stage = NileSourceBlocks
			if f.batch.received != 0 {
				r.Stage = NileSourceBatch
			}
			r.Source, r.Peer = f.source, f.source.Peer
			r.Progress = NileFetchProgress{Requested: 1, Received: f.batch.received, BufferedBytes: f.batch.bufferedBytes}
			if r.Until.IsZero() || f.until.Before(r.Until) {
				r.Until = f.until
			}
		}
	}
	if w.fetch == nil {
		if round := w.unfinishedBoundedRound(); round != nil {
			r.Stage = NileSourceAnnouncementEvidenceWait
			if r.Until.IsZero() || round.until.Before(r.Until) {
				r.Until = round.until
			}
		}
		if source := c.storedAnnouncer(w, now); source.Connection != 0 {
			r.Stage, r.Source, r.Peer = NileSourceAnnouncementRetry, source, source.Peer
			if r.Until.IsZero() || w.round.until.Before(r.Until) {
				r.Until = w.round.until
			}
		}
	}
	// The initial observation timer ends at the first request. A limited
	// history handoff uses the fixed round cutoff, never a new idle timer.
	if watch := w.idle; watch != nil && w.fetch == nil && w.round == nil {
		if !now.Before(watch.at) {
			c.stopIdleAnnouncementWindow(w, now)
			return c.Poll() // retired and paused, never an automatic connection selection
		}
		if c.stopAfterPendingHelloLoss(w, now) {
			return c.Poll()
		}
		if r.Until.IsZero() || watch.at.Before(r.Until) {
			r.Until = watch.at
		}
	}
	r.Last = c.last
	if hint, ok := w.followUpObservation(now); ok {
		r.Last = NileSourceOutcome{Kind: NileObserveAnnouncementFollowUp, Source: hint.Source, Stage: r.Stage, Err: hint}
	}
	return r
}
