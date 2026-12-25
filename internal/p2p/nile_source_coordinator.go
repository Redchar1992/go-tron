package p2p

import (
	"errors"
	"time"
)

const nileMaxStaticSources = 16

type NileSourceStage string

const (
	NileSourceConnecting NileSourceStage = "await_connection"
	NileSourceHello      NileSourceStage = "await_peer_hello"
	NileSourceInventory  NileSourceStage = "await_inventory"
	NileSourceBlocks     NileSourceStage = "await_blocks"
	NileSourceBatch      NileSourceStage = "candidate_batch_available"
	NileSourceConsumer   NileSourceStage = "await_consumer"
	NileSourceCooling    NileSourceStage = "sources_cooling_down"
	NileSourcePaused     NileSourceStage = "paused"
)

type NileSourceStop string

const (
	NileStopSourceTimeout        NileSourceStop = "source_timeout"
	NileStopSourceDisconnected   NileSourceStop = "source_disconnected"
	NileStopSourceRejected       NileSourceStop = "source_rejected"
	NileStopSourceUnsuitable     NileSourceStop = "source_unsuitable"
	NileStopConnectFailed        NileSourceStop = "source_connection_failed"
	NileStopConnectNotAttempted  NileSourceStop = "connection_not_attempted"
	NileStopConnectLocalResource NileSourceStop = "connection_local_resource"
	NileStopConnectUnknown       NileSourceStop = "connection_result_unknown"
	NileStopLocal                NileSourceStop = "local_blocked"
	NileStopConsumer             NileSourceStop = "consumer_blocked"
	NileStopInventoryEnd         NileSourceStop = "checked_inventory_exhausted"
	NileStopCancelled            NileSourceStop = "cancelled"
)

type NileSourceOptions struct {
	Sync     NileSyncPolicy
	Fetch    NileFetchLimits
	Cooldown time.Duration
}

// NileSourceChoice is a local one-time selection, not a connection. The
// caller must bring a credential for a genuinely fresh transport connection.
type NileSourceChoice struct {
	Peer   string
	ticket *nileSourceTicket
}

type nileSourceTicket struct {
	until time.Time
}

type NileConnectionResultKind string

const (
	// NileConnectionSourceFailed requires an actual failed attempt attributable
	// to the selected source, not an unclassified or local failure.
	NileConnectionSourceFailed  NileConnectionResultKind = "source_failed"
	NileConnectionNotAttempted  NileConnectionResultKind = "not_attempted"
	NileConnectionCancelled     NileConnectionResultKind = "cancelled"
	NileConnectionLocalResource NileConnectionResultKind = "local_resource"
	NileConnectionUnknown       NileConnectionResultKind = "unknown"
)

const NileSyncInvalidConnectionResult NileSyncReason = "invalid_connection_result"

// NileConnectionResult describes a caller-observed outcome without an
// established connection. Peer is the target of the reported operation. Err
// is optional diagnostics; only Kind determines whether to cool the source.
// Report successful establishment through Attach instead.
type NileConnectionResult struct {
	Peer string
	Kind NileConnectionResultKind
	Err  error
}

type NileSourceOutcome struct {
	Kind   NileSourceStop
	Source NileSyncSource
	Stage  NileSourceStage
	Err    error
}

// Choice is only returned by the Poll that selects a source. Last is an
// observation, not an instruction to repeat the last action.
type NileSourceReport struct {
	Stage    NileSourceStage
	Peer     string
	Source   NileSyncSource
	Choice   *NileSourceChoice
	Until    time.Time // connection/attempt deadline or earliest retry
	Progress NileFetchProgress
	Last     NileSourceOutcome
}

// NileSourceMessages contains at most one deframed application request.
// History is a local, one-time mode transition, never a wire message.
type NileSourceMessages struct {
	Summary *NileSummaryRequest
	Fetch   *NileFetchRequest
	History *NileAnnouncementRecovery
}

type nileStaticSource struct {
	peer  string
	retry time.Time
}

// NileSourceCoordinator drives a private history exchange or an opt-in
// announcement window, never both. All calls and view providers are
// serial/non-reentrant. It never opens a connection,
// starts a goroutine, executes a block or writes a chain cursor.
type NileSourceCoordinator struct {
	sync                *NileInitialSync
	opts                NileSourceOptions
	acquire             func() (NileHelloChainView, error)
	peers               []nileStaticSource
	next                int
	selected            int
	pending             *nileSourceTicket
	source              NileSyncSource
	credential          uint64
	paused              bool
	last                NileSourceOutcome
	helloContinuity     nileHelloContinuity
	announcements       *nileAnnouncementWindow
	announcedFrom       *NileChainSnapshot // one live handoff per view, no payload or progress
	announcementHandoff *nileAnnouncementHandoff
	guardHistory        bool
	historyHandoff      *nileHistoryHandoff
	historyAnchorPause  NileSyncSource // finalized earlier-anchor pause, not the outward error
}

func NewNileSourceCoordinator(peers []string, opts NileSourceOptions, clock func() time.Time,
	acquire func() (NileHelloChainView, error)) (*NileSourceCoordinator, error) {
	if len(peers) == 0 || len(peers) > nileMaxStaticSources || opts.Sync.Timeout <= 0 ||
		opts.Sync.MaxHeight <= 0 || opts.Cooldown <= 0 || acquire == nil {
		return nil, nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView,
			"require 1..%d static sources, positive timeout/height/cooldown and a local view provider", nileMaxStaticSources)
	}
	c := &NileSourceCoordinator{sync: NewNileInitialSync(clock), opts: opts, acquire: acquire}
	seen := make(map[string]bool, len(peers))
	for _, peer := range peers {
		if peer == "" || seen[peer] {
			return nil, nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "empty or duplicate static source")
		}
		seen[peer] = true
		c.peers = append(c.peers, nileStaticSource{peer: peer})
	}
	return c, nil
}

// Poll advances deadlines even with no inbound bytes. It can emit at most
// one new choice, scans the static list at most once and never retries an
// attempt synchronously.
func (c *NileSourceCoordinator) Poll() NileSourceReport {
	if handoff := c.announcementHandoff; handoff != nil {
		if !c.paused && handoff.canResumeHistory() {
			return c.pollChoice()
		}
		return c.pollAnnouncementConsumer(handoff)
	}
	if c.announcements != nil {
		return c.pollAnnouncements()
	}
	if h := c.historyHandoff; h != nil {
		if !c.paused && h.canResume() {
			return c.pollChoice()
		}
		return c.pollGuardedHistory(h)
	}
	a := c.sync.active // the exchange is private and driven serially here
	if a != nil && c.checkBinding(a) == nil {
		r := NileSourceReport{Stage: nileSourceStage(a.phase), Source: a.source, Peer: a.source.Peer,
			Until: a.deadline, Last: c.last}
		if p, err := c.sync.FetchProgress(a.source); err == nil {
			r.Progress = p
		} else if nileIsTimedOut(err) {
			// A deadline can pass between the binding check and the status read.
			c.stopAtDeadline(a, nileSourceStage(a.phase), err)
			return c.pollChoice()
		}
		return r
	}
	return c.pollChoice()
}

func (c *NileSourceCoordinator) pollChoice() NileSourceReport {
	now := c.sync.now()
	if c.pending != nil {
		if now.Before(c.pending.until) {
			return NileSourceReport{Stage: NileSourceConnecting, Peer: c.peers[c.selected].peer,
				Until: c.pending.until, Last: c.last}
		}
		c.retire(NileSourceConnecting, NileStopLocal, nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection,
			"caller supplied no connection before the selection deadline"))
	}
	if c.paused {
		return NileSourceReport{Stage: NileSourcePaused, Last: c.last}
	}
	var earliest time.Time
	for i := 0; i < len(c.peers); i++ {
		slot := (c.next + i) % len(c.peers)
		p := c.peers[slot]
		if !now.Before(p.retry) {
			c.selected, c.next = slot, (slot+1)%len(c.peers)
			c.pending = &nileSourceTicket{until: now.Add(c.opts.Sync.Timeout)}
			return NileSourceReport{Stage: NileSourceConnecting, Peer: p.peer, Until: c.pending.until,
				Choice: &NileSourceChoice{Peer: p.peer, ticket: c.pending}, Last: c.last}
		}
		if earliest.IsZero() || p.retry.Before(earliest) {
			earliest = p.retry
		}
	}
	return NileSourceReport{Stage: NileSourceCooling, Until: earliest, Last: c.last}
}

func (c *NileSourceCoordinator) matchesSelection(choice NileSourceChoice, peer string) bool {
	return c.pending != nil && choice.ticket == c.pending &&
		choice.Peer == c.peers[c.selected].peer && peer == choice.Peer
}

// ReportConnectionResult consumes only the current unexpired selection.
// A source failure cools that peer; the next Poll may select a backup. Other
// recognized outcomes pause locally. Rejected reports do not affect selection
// or deadlines. Without a report, Poll still handles expiry as a local wait.
func (c *NileSourceCoordinator) ReportConnectionResult(choice NileSourceChoice, result NileConnectionResult) error {
	if !c.matchesSelection(choice, result.Peer) {
		return nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "connection result is not for the current selection")
	}
	if !c.sync.now().Before(c.pending.until) {
		return nileSyncReject(NileSyncTimedOut, NileIgnoreSyncMessage, "connection result arrived after the selection expired")
	}
	var kind NileSourceStop
	switch result.Kind {
	case NileConnectionSourceFailed:
		kind = NileStopConnectFailed
	case NileConnectionNotAttempted:
		kind = NileStopConnectNotAttempted
	case NileConnectionCancelled:
		kind = NileStopCancelled
	case NileConnectionLocalResource:
		kind = NileStopConnectLocalResource
	case NileConnectionUnknown:
		kind = NileStopConnectUnknown
	default:
		return nileSyncReject(NileSyncInvalidConnectionResult, NileIgnoreSyncMessage, "unrecognized pre-connection outcome")
	}
	c.retire(NileSourceConnecting, kind, result.Err)
	return nil
}

// Attach consumes a choice only for its selected peer and a fresh caller-
// supplied connection ID. It then acquires a new canonical view and hands
// off the P06 local HELLO. There is no cached peer head or old candidate input.
func (c *NileSourceCoordinator) Attach(choice NileSourceChoice, source NileSyncSource, endpoint NileHelloEndpoint,
	startedAtMillis int64) (*NileLocalHello, error) {
	if !c.matchesSelection(choice, source.Peer) {
		return nil, nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "connection is not for the current selection")
	}
	now := c.sync.now()
	if !now.Before(c.pending.until) {
		err := nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "connection selection has expired")
		c.retire(NileSourceConnecting, NileStopLocal, err)
		return nil, err
	}
	if source.Connection <= c.credential {
		return nil, nileSyncReject(NileSyncNeedConnection, NileOpenFreshConnection, "caller must supply an independently opened connection")
	}
	c.pending, c.source, c.credential = nil, source, source.Connection
	view, err := c.acquire()
	policy := c.opts.Sync
	policy.Timeout = now.Add(policy.Timeout).Sub(c.sync.now())
	if err != nil {
		err = nileReadError("acquire current canonical view", err)
	} else if policy.Timeout <= 0 {
		err = nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "expired acquiring local view")
	} else {
		err = c.sync.PrepareLocalHello(source, view, endpoint, startedAtMillis, policy)
		if err == nil {
			var hello *NileLocalHello
			hello, err = c.sync.TakeLocalHello(source)
			if err == nil {
				local := c.sync.active.local
				if handoff := c.announcementHandoff; handoff != nil {
					err = handoff.verifyRecovery(view, local, &c.helloContinuity)
					if err == nil && !c.sync.now().Before(hello.Deadline) {
						err = nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "expired rechecking announcement recovery")
					}
				} else if h := c.historyHandoff; h != nil {
					err = h.verifyRecoveryAttach(view, local, &c.helloContinuity)
					if err == nil && !c.sync.now().Before(hello.Deadline) {
						err = nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "expired rechecking guarded history recovery")
					}
				}
				if err == nil {
					err = c.helloContinuity.verify(view, local)
					if err == nil && !c.sync.now().Before(hello.Deadline) {
						err = nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "expired checking local HELLO continuity")
					}
				}
				if err == nil {
					c.helloContinuity.handedOut(local)
					c.announcementHandoff = nil
					c.historyHandoff = nil
					return hello, nil
				}
			}
		}
	}
	if handoff := c.announcementHandoff; handoff != nil && handoff.canResumeHistory() {
		if _, ok := err.(*NileAdmissionError); ok {
			handoff.withdrawRecovery(err)
		}
	}
	if h := c.historyHandoff; h != nil && h.canResume() {
		var viewErr *NileAdmissionError
		if errors.As(err, &viewErr) {
			h.invalidateView()
			h.result.Next = viewErr.Next
		}
	}
	c.retire(NileSourceConnecting, NileStopLocal, err)
	return nil, err
}

// Receive dispatches deframed messages for the current mode only. In history
// mode INVENTORY cannot satisfy a pending summary or fetch.
func (c *NileSourceCoordinator) Receive(source NileSyncSource, message []byte) (NileSourceMessages, error) {
	if c.announcements != nil {
		return c.receiveAnnouncementMessage(source, message)
	}
	a, err := c.beforeEvent(source)
	if err != nil {
		return NileSourceMessages{}, err
	}
	stage := nileSourceStage(a.phase)
	var out NileSourceMessages
	var typ byte
	if len(message) != 0 {
		typ = message[0]
	}
	switch typ {
	case nileHelloMessage:
		out.Summary, err = c.sync.ReceivePeerHello(source, message)
	case nileBlockChainInventory:
		err = c.sync.receiveInventory(source, message, c.guardHistory)
		if err == nil {
			out.Fetch, err = c.sync.BeginBatchedFetch(source, c.opts.Fetch)
		} else if c.guardHistory {
			c.helloContinuity.rememberGuardedTailConflict(err)
			if stop, ok := err.(*NileInitialSyncError); stage == NileSourceInventory && ok &&
				stop.Reason == NileHistoryGuardAnchor && stop.Next == NileVerifyAncestor {
				// The inventory and its final view/deadline checks have returned.
				// Record the pause before handing out the mutable diagnostic.
				err = c.afterEvent(stage, err)
				c.historyAnchorPause = source
				return out, err
			}
		}
	case nileBlockMessage:
		err = c.sync.ReceiveBlock(source, message)
	default:
		return NileSourceMessages{}, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "not a coordinator application message")
	}
	return out, c.afterEvent(stage, err)
}

func (c *NileSourceCoordinator) TakeBatch(source NileSyncSource) (*NileFetchedBatch, error) {
	if c.announcements != nil {
		return c.takeAnnouncedBatch(source)
	}
	if c.guardHistory {
		return nil, nileSyncReject(NileHistoryGuardRequired, NileIgnoreSyncMessage, "use the guarded historical handoff")
	}
	a, err := c.beforeEvent(source)
	if err != nil {
		return nil, err
	}
	stage := nileSourceStage(a.phase)
	batch, err := c.sync.TakeFetchedBlocks(source)
	return batch, c.afterEvent(stage, err)
}

func (c *NileSourceCoordinator) Continue(source NileSyncSource, receipt NileFetchReceipt) (*NileFetchRequest, error) {
	if c.guardHistory && c.announcements == nil {
		return nil, nileSyncReject(NileHistoryGuardRequired, NileIgnoreSyncMessage, "a capacity receipt cannot release guarded history")
	}
	a, err := c.beforeEvent(source)
	if err != nil {
		return nil, err
	}
	stage := nileSourceStage(a.phase)
	req, err := c.sync.ContinueFetch(source, receipt)
	return req, c.afterEvent(stage, err)
}

func (c *NileSourceCoordinator) RejectBatch(source NileSyncSource, receipt NileFetchReceipt) error {
	if c.guardHistory && c.announcements == nil {
		return nileSyncReject(NileHistoryGuardRequired, NileIgnoreSyncMessage, "a capacity receipt cannot reject a guarded handoff")
	}
	a, err := c.beforeEvent(source)
	if err != nil {
		return err
	}
	stage := nileSourceStage(a.phase)
	if err := c.sync.RejectFetchedBatch(source, receipt); err != nil {
		return c.afterEvent(stage, err)
	}
	c.retire(stage, NileStopConsumer, nil)
	return nil
}

// Disconnect records a connection loss, not an operator cancellation.
func (c *NileSourceCoordinator) Disconnect(source NileSyncSource) error {
	return c.disconnectSource(source, nil)
}

func (c *NileSourceCoordinator) disconnectSource(source NileSyncSource, cause error) error {
	if c.announcements != nil {
		return c.removeAnnouncer(source, NileStopSourceDisconnected, cause)
	}
	a, err := c.beforeEvent(source)
	if err != nil {
		return err
	}
	stage := nileSourceStage(a.phase)
	if stage == NileSourceBatch || stage == NileSourceConsumer {
		if cause == nil {
			cause = errors.New("connection closed while awaiting consumer")
		}
		c.retire(stage, NileStopConsumer, cause)
	} else {
		c.retire(stage, NileStopSourceDisconnected, cause)
	}
	return nil
}

func (c *NileSourceCoordinator) Cancel(source NileSyncSource) error {
	if c.announcements != nil {
		return c.removeAnnouncer(source, NileStopCancelled, nil)
	}
	a, err := c.current(source)
	if err != nil {
		return err
	}
	c.retire(nileSourceStage(a.phase), NileStopCancelled, nil)
	return nil
}

// Resume permits another selection after a pause. An unresolved live or
// guarded history handoff needs a recheck; Resume cannot authorize replay.
// Resume also declines a pending same-head choice in favor of trying more
// history sources. It does not clear cooldowns or reuse a connection.
func (c *NileSourceCoordinator) Resume() {
	if h := c.historyHandoff; h != nil && !h.canResume() {
		return
	}
	if h := c.announcementHandoff; h == nil || h.canResumeHistory() {
		if a := c.sync.active; a != nil && a.phase == nileSyncHeadMatched {
			c.retire(NileSourceHeadMatched, NileStopHeadMatched, nil)
		}
		c.historyAnchorPause = NileSyncSource{}
		c.paused = false
	}
}

func (c *NileSourceCoordinator) current(source NileSyncSource) (*nileSyncAttempt, error) {
	a := c.sync.active
	if a == nil || c.source != source || source != a.source {
		return nil, nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "event is from an inactive connection")
	}
	return a, nil
}

func (c *NileSourceCoordinator) beforeEvent(source NileSyncSource) (*nileSyncAttempt, error) {
	a, err := c.current(source)
	if err == nil && !c.sync.now().Before(a.deadline) {
		err = c.checkBinding(a)
	}
	return a, err
}

func (c *NileSourceCoordinator) checkBinding(a *nileSyncAttempt) error {
	stage := nileSourceStage(a.phase)
	if err := a.recheckView(); err != nil {
		c.retire(stage, NileStopLocal, err)
		return err
	}
	if c.sync.now().Before(a.deadline) {
		return nil
	}
	err := nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "selected exchange reached its deadline")
	c.retireForTimeout(stage, err)
	return err
}

func (c *NileSourceCoordinator) stopAtDeadline(a *nileSyncAttempt, stage NileSourceStage, err error) {
	if stale := a.recheckView(); stale != nil {
		c.retire(stage, NileStopLocal, stale)
	} else {
		c.retireForTimeout(stage, err)
	}
}

func (c *NileSourceCoordinator) retireForTimeout(stage NileSourceStage, err error) {
	kind := NileStopLocal
	switch stage {
	case NileSourceHello, NileSourceInventory, NileSourceBlocks:
		kind = NileStopSourceTimeout
	case NileSourceBatch, NileSourceConsumer:
		kind = NileStopConsumer
	}
	c.retire(stage, kind, err)
}

func (c *NileSourceCoordinator) afterEvent(stage NileSourceStage, err error) error {
	if err == nil {
		return nil
	}
	kind := NileStopLocal
	var rejected *NileInitialSyncError
	var viewErr *NileAdmissionError
	switch {
	case errors.As(err, &rejected):
		switch {
		case rejected.Next == NileIgnoreSyncMessage || rejected.Next == NileWaitForBlocks:
			return err
		case rejected.Reason == NileFetchInventoryExhausted:
			kind = NileStopInventoryEnd
		case rejected.Reason == NileSyncNoProgress || rejected.Reason == NileSyncHeightLimit ||
			rejected.Reason == NileSyncInventorySamplesInconsistent || rejected.Reason == NileSyncGuardedTailMismatch:
			kind = NileStopSourceUnsuitable
		case rejected.Reason == NileSyncTimedOut && (stage == NileSourceBatch || stage == NileSourceConsumer):
			kind = NileStopConsumer
		case rejected.Next == NileSelectAnotherPeer:
			kind = NileStopSourceRejected
		}
	case errors.As(err, &viewErr) && viewErr.Next == NileSelectAnotherPeer:
		switch viewErr.Reason {
		case NilePeerNotAhead, NileMissingHistory, NilePeerCannotBridge:
			kind = NileStopSourceUnsuitable
		default:
			kind = NileStopSourceRejected
		}
	}
	// A response was admitted before its deadline by beforeEvent. If
	// decoding/reading then took too long, this is not a silent-peer timeout.
	c.retire(stage, kind, err)
	return err
}

func (c *NileSourceCoordinator) retire(stage NileSourceStage, kind NileSourceStop, err error) {
	source := c.source
	if h := c.historyHandoff; h != nil && h.result.Source == source && h.result.Status == NileHistoryAwaitingResult {
		h.result.Status = NileHistoryNeedsRecheck
	}
	if source.Connection != 0 {
		c.sync.Abandon(source)
	} else {
		source.Peer = c.peers[c.selected].peer
	}
	c.pending, c.source = nil, NileSyncSource{}
	c.historyAnchorPause = NileSyncSource{}
	c.last = NileSourceOutcome{Kind: kind, Source: source, Stage: stage, Err: err}
	switch kind {
	case NileStopConnectFailed, NileStopSourceTimeout, NileStopSourceDisconnected, NileStopSourceRejected, NileStopSourceUnsuitable:
		c.peers[c.selected].retry = c.sync.now().Add(c.opts.Cooldown)
	case NileStopHeadMatched:
		c.paused = true // keep the next history source eligible; this is not a peer failure
	default:
		c.paused, c.next = true, c.selected // no penalty for a local stop
	}
}

func nileIsTimedOut(err error) bool {
	var rejected *NileInitialSyncError
	return errors.As(err, &rejected) && rejected.Reason == NileSyncTimedOut
}

func nileSourceStage(phase nileSyncPhase) NileSourceStage {
	switch phase {
	case nileSyncAwaitPeerHello:
		return NileSourceHello
	case nileSyncHeadMatched:
		return NileSourceHeadMatched
	case nileSyncWaiting:
		return NileSourceInventory
	case nileSyncFetching:
		return NileSourceBlocks
	case nileSyncBlocksReady:
		return NileSourceBatch
	case nileSyncAwaitingConsumer:
		return NileSourceConsumer
	default:
		return NileSourcePaused
	}
}
