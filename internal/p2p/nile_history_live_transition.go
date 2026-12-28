package p2p

import (
	"encoding/hex"
	"time"
)

const (
	NileSourceHeadMatched NileSourceStage = "same_head_awaiting_mode_choice"
	NileStopHeadMatched   NileSourceStop  = "one_peer_head_matched"
)

// NileHeadMatch is a one-shot local choice tied to an existing history
// connection. Agreement with one source says nothing about network-wide
// catch-up, finality advancement, or readiness. The visible fields are a copy.
type NileHeadMatch struct {
	Source   NileSyncSource
	Local    NileChainSnapshot
	Peer     PeerChain
	Deadline time.Time
	proof    *nileHeadMatchProof
}

type nileHeadMatchProof struct {
	source   NileSyncSource
	local    NileChainSnapshot
	peer     PeerChain
	deadline time.Time
}

// NileHistoryHelloResult is either a legacy history summary request or a
// local mode choice; the choice is not sent over the wire.
type NileHistoryHelloResult struct {
	Summary   *NileSummaryRequest
	HeadMatch *NileHeadMatch
}

// ReceiveHistoryHelloForTransition opts this history HELLO into detection
// of exact same head. Ordinary Receive remains history-only. An ahead peer
// still starts the usual summary; only an exact match offers a mode choice.
func (c *NileSourceCoordinator) ReceiveHistoryHelloForTransition(source NileSyncSource, message []byte) (NileHistoryHelloResult, error) {
	if len(message) == 0 || message[0] != nileHelloMessage {
		return NileHistoryHelloResult{}, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "expected a history HELLO for mode selection")
	}
	a, err := c.beforeEvent(source)
	if err != nil {
		return NileHistoryHelloResult{}, err
	}
	stage := nileSourceStage(a.phase)
	out, err := c.sync.receiveHistoryHelloForTransition(source, message)
	if out.HeadMatch != nil {
		c.last = NileSourceOutcome{Kind: NileStopHeadMatched, Source: source, Stage: NileSourceHello}
	}
	return out, c.afterEvent(stage, err)
}

func (s *NileInitialSync) receiveHistoryHelloForTransition(source NileSyncSource, message []byte) (NileHistoryHelloResult, error) {
	a, err := s.claim(source, nileSyncAwaitPeerHello, nileSyncBuilding)
	if err != nil {
		return NileHistoryHelloResult{}, err
	}
	if err := a.recheckView(); err != nil {
		return NileHistoryHelloResult{}, s.finish(a, nileSyncRetired, err)
	}
	net := a.network.withDefaults()
	peer, err := InspectPeerHello(message, net)
	if err != nil {
		return NileHistoryHelloResult{}, s.finish(a, nileSyncRetired, &NileAdmissionError{NileInvalidHello, NileSelectAnotherPeer, err})
	}
	if peer.Head.Number != a.local.Head.Number {
		// Keep the existing P02/P03 admission and P20 claim binding.
		r, err := s.beginSummary(a, message, &a.local)
		return NileHistoryHelloResult{Summary: r}, err
	}
	view, paired := a.view.(NileHelloChainView)
	if !paired {
		err = nileReject(NileInvalidLocalView, NileInspectLocalView, "same-head choice needs the paired local HELLO view")
	} else if local, readErr := snapshotHelloFor(view, net); readErr != nil {
		err = readErr
	} else {
		err = compareNileHeadMatchSnapshot(a.local, local)
		if err == nil {
			err = checkPeerAtHeadFor(*peer, local, view, net)
		}
	}
	if reject, ok := err.(*NileInitialSyncError); ok && reject.Reason == NileAnnouncementUnaligned {
		err = nileReject(NilePeerNotAhead, NileSelectAnotherPeer, "peer head %d/%s does not match the local head %x",
			peer.Head.Number, peer.Head.ID, a.local.Head.ID)
	}
	if viewErr := a.recheckView(); viewErr != nil {
		err = viewErr
	}
	if err != nil {
		return NileHistoryHelloResult{}, s.finish(a, nileSyncRetired, err)
	}
	proof := &nileHeadMatchProof{source: source, local: a.local, peer: *peer, deadline: a.deadline}
	a.headMatch = proof
	if err := s.finish(a, nileSyncHeadMatched, nil); err != nil {
		return NileHistoryHelloResult{}, err
	}
	return NileHistoryHelloResult{HeadMatch: &NileHeadMatch{
		Source: source, Local: proof.local, Peer: proof.peer, Deadline: proof.deadline, proof: proof,
	}}, nil
}

func checkNilePeerAtHead(peer PeerChain, local NileChainSnapshot, view NileChainView) error {
	return checkPeerAtHeadFor(peer, local, view, NileSyncNetwork())
}

// checkPeerAtHeadFor uses facts from an already inspected peer HELLO.
// At exact head, a higher peer solid can be compared to the local tail;
// it remains the peer's claim, never an update to the local solid point.
func checkPeerAtHeadFor(peer PeerChain, local NileChainSnapshot, view NileChainView, net SyncNetwork) error {
	net = net.withDefaults()
	compared, reject := checkPeerHistoryFor(peer, local, view, net)
	if reject != nil {
		return reject
	}
	if peer.Head.Number != local.Head.Number || peer.Head.ID != hex.EncodeToString(local.Head.ID[:]) {
		return nileSyncReject(NileAnnouncementUnaligned, NileVerifyAncestor, "announce only after an exact local head match")
	}
	if compared {
		return nil
	}
	n := peer.Solid.Number
	id := local.Head.ID // snapshotHelloFor has checked the head boundary
	if n != local.Head.Number {
		var found bool
		var err error
		id, found, err = view.CanonicalID(local.Revision, n)
		switch {
		case err != nil:
			return nileReadError("read same-head peer solid height", err)
		case !found:
			return nileReject(NileMissingHistory, NileInspectLocalView, "no canonical ID at peer solid height %d", n)
		case !localIDAtFor(id, n, net.GenesisID):
			return nileReject(NileInvalidLocalView, NileInspectLocalView, "invalid canonical ID at peer solid height %d", n)
		}
	}
	if peer.Solid.ID != hex.EncodeToString(id[:]) {
		return nileReject(NileSolidConflict, NileSelectAnotherPeer, "same-head peer solid %d/%s != local canonical %x", n, peer.Solid.ID, id)
	}
	return nil
}

func compareNileHeadMatchSnapshot(expected, local NileChainSnapshot) error {
	switch {
	case local.Revision != expected.Revision:
		return nileReject(NileStaleLocalView, NileRefreshLocalView, "same-head choice no longer names the current local revision")
	case local != expected:
		return nileReject(NileInvalidLocalView, NileInspectLocalView, "same-head choice snapshot changed without a new revision")
	}
	return nil
}

func (m *nileHeadMatchProof) verify(view NileChainView, local NileChainSnapshot) error {
	err := compareNileHeadMatchSnapshot(m.local, local)
	if err == nil {
		err = checkNilePeerAtHead(m.peer, local, view)
		if reject, ok := err.(*NileAdmissionError); ok && reject.Next == NileSelectAnotherPeer {
			// The peer sent nothing new; a previously compared local
			// row contradicts the proof under the same revision.
			err = nileReject(NileInvalidLocalView, NileInspectLocalView, "local rows no longer support the same-head choice: %v", err)
		}
	}
	if stale := view.CheckRevision(local.Revision); stale != nil {
		return nileReadError("recheck same-head choice revision", stale)
	}
	return err
}

// StartAnnouncementsFromHeadMatch consumes a current choice and opens the
// existing idle-recheck window, not a network connection. The historical
// connection is retired. The matching peer must re-enter on a fresh
// connection and pass its announcement HELLO again before it can send work.
// Resume instead abandons the choice and keeps trying historical sources.
func (c *NileSourceCoordinator) StartAnnouncementsFromHeadMatch(match NileHeadMatch, idleWait time.Duration) error {
	if idleWait <= 0 {
		return nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "same-head transition requires a positive idle observation interval")
	}
	if c.historyHandoff != nil {
		return nileSyncReject(NileHistoryGuardPending, NileIgnoreSyncMessage, "guarded history needs resolution")
	}
	if c.announcements != nil || c.announcementHandoff != nil || c.pending != nil {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "another mode or handoff is active")
	}
	a, err := c.current(match.Source)
	if err != nil {
		return err
	}
	m := a.headMatch
	if a.phase != nileSyncHeadMatched || m == nil || match.proof != m {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "not the current same-head choice")
	}
	if err := c.checkBinding(a); err != nil {
		return err
	}
	view, local, err := c.acquireAnnouncementView()
	if err == nil {
		err = m.verify(view, local)
	}
	if err == nil {
		err = c.helloContinuity.verify(view, local)
	}
	var w *nileAnnouncementWindow
	if err == nil {
		w, err = c.newAnnouncementWindow(view, local, idleWait)
	}
	if err == nil && !c.sync.now().Before(m.deadline) {
		err = nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "same-head choice expired during local recheck")
	}
	if err != nil {
		c.retire(NileSourceHeadMatched, NileStopLocal, err)
		return err
	}
	w.headMatch = m
	w.recheckFirstRound = true
	c.retire(NileSourceHeadMatched, NileStopHeadMatched, nil)
	c.announcements = w
	return nil
}
