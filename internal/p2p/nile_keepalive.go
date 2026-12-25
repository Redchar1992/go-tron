package p2p

const (
	nilePingMessage      byte = 0x22
	nilePongMessage      byte = 0x23
	nileKeepalivePayload byte = 0xc0

	NileSyncInvalidKeepalive NileSyncReason = "invalid_nile_keepalive"
)

// NileKeepaliveReply is a one-event handoff to the named connection only.
// Message is the owned, deframed PONG. There is no challenge, liveness
// proof or request ID, and no permission to queue it across retirement.
type NileKeepaliveReply struct {
	Source  NileSyncSource
	Message []byte
}

// NileSessionMessages combines the existing sync dispatch with its
// optional passive control response or local departure disposition without
// changing NileSourceMessages.
type NileSessionMessages struct {
	NileSourceMessages
	Pong      *NileKeepaliveReply
	Departure *NilePeerDeparture
}

// ReceiveWithKeepalive is the deframed session entry for callers that can
// hand off a passive PONG or retire a departed connection. Non-control
// frames go through Receive. The local control validation is not a claim
// about Java's receive policy or about outer framing.
func (c *NileSourceCoordinator) ReceiveWithKeepalive(source NileSyncSource, message []byte) (NileSessionMessages, error) {
	if len(message) != 0 && message[0] == nileDepartureMessage {
		return c.receiveDeparture(source, message)
	}
	if len(message) == 0 || (message[0] != nilePingMessage && message[0] != nilePongMessage) {
		sync, err := c.Receive(source, message)
		return NileSessionMessages{NileSourceMessages: sync}, err
	}
	if len(message) != 2 || message[1] != nileKeepalivePayload {
		return NileSessionMessages{}, nileSyncReject(NileSyncInvalidKeepalive, NileIgnoreSyncMessage, "expected the fixed one-byte keepalive payload")
	}
	if err := c.checkKeepaliveSource(source); err != nil {
		return NileSessionMessages{}, err
	}
	if message[0] == nilePongMessage {
		return NileSessionMessages{}, nil // no active ping or RTT to acknowledge here
	}
	if w := c.announcements; w != nil && w.idle != nil {
		w.idle.pingSeen = true // a diagnostic observation only, not a liveness proof
	}
	return NileSessionMessages{Pong: &NileKeepaliveReply{Source: source, Message: []byte{nilePongMessage, nileKeepalivePayload}}}, nil
}

// Check eligibility without reviving, retiring or penalizing anything.
// In particular, Poll (not control packets) still drives timeout recovery.
func (c *NileSourceCoordinator) checkKeepaliveSource(source NileSyncSource) error {
	if w := c.announcements; w != nil {
		peer, err := c.lookupAnnouncer(w, source)
		if err != nil {
			return err
		}
		if !peer.helloDue.IsZero() {
			return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "announcer has not passed HELLO admission")
		}
		if err := w.view.CheckRevision(w.local.Revision); err != nil {
			return nileReadError("recheck keepalive announcement view", err)
		}
		now := c.sync.now()
		if err := w.checkIdleCutoff(now); err != nil {
			return err
		}
		if w.atBoundedRoundCutoff(now) {
			return nileSyncReject(NileAnnouncementRetryExpired, NileIgnoreSyncMessage, "limited first announcement round has ended; poll for history recheck")
		}
		if h := c.announcementHandoff; h != nil && (h.closed || !now.Before(h.due)) {
			return nileSyncReject(NileSyncTimedOut, NileIgnoreSyncMessage, "announcement handoff window is no longer active")
		}
		if f := w.fetch; f != nil && f.source == source && !now.Before(f.until) {
			return nileSyncReject(NileSyncTimedOut, NileIgnoreSyncMessage, "announced block request has expired")
		}
		return nil
	}
	a, err := c.current(source)
	if err != nil {
		return err
	}
	switch a.phase {
	case nileSyncWaiting, nileSyncFetching, nileSyncBlocksReady, nileSyncAwaitingConsumer:
		// These stable coordinator phases follow successful peer HELLO.
	case nileSyncHeadMatched:
		// P21 has admitted this HELLO without starting a summary.
		// Only the proof still bound to this attempt permits control traffic.
		m := a.headMatch
		if m == nil || m.source != a.source || m.local != a.local || !m.deadline.Equal(a.deadline) {
			return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "history source has no current same-head choice")
		}
	default:
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "history source has not reached an admitted phase")
	}
	if err := a.recheckView(); err != nil {
		return err
	}
	if !c.sync.now().Before(a.deadline) {
		return nileSyncReject(NileSyncTimedOut, NileIgnoreSyncMessage, "history exchange has expired")
	}
	return nil
}
