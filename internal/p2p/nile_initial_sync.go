package p2p

import (
	"fmt"
	"sync"
	"time"
)

// NileSyncSource is assigned locally by the transport, not taken from HELLO
// or sent on the wire. Connection must increase on each actual new connection
// selected by a tracker, even when reconnecting to the same peer.
type NileSyncSource struct {
	Peer       string
	Connection uint64
}

// NileSyncPolicy supplies a local height ceiling for the first exchange. It
// must come from trusted local policy, not from the peer's advertised head.
type NileSyncPolicy struct {
	MaxHeight int64
	Timeout   time.Duration
}

type NileSummaryRequest struct {
	Source       NileSyncSource
	ViewRevision uint64
	Message      []byte // Only this field is the deframed application message.
}

// NileInitialFetchPlan binds the checked local anchor and the peer's list of
// unverified IDs to the source and revision. It is not a block/parent-chain
// check, cursor, or permission to roll back. Later consumers must use the
// same connection and local revision, or discard it and screen again.
type NileInitialFetchPlan struct {
	Source       NileSyncSource
	ViewRevision uint64
	Anchor       NileChainPoint
	IDs          []PeerBlock
	Remaining    int64
}

type NileSyncReason string

const (
	NileSyncNeedConnection NileSyncReason = "fresh_connection_required"
	NileSyncWrongSource    NileSyncReason = "wrong_source"
	NileSyncNoRequest      NileSyncReason = "no_matching_request"
	NileSyncTimedOut       NileSyncReason = "request_timed_out"
	NileSyncInvalidPolicy  NileSyncReason = "invalid_local_policy"
	NileSyncBadInventory   NileSyncReason = "invalid_chain_inventory"
	NileSyncBadAnchor      NileSyncReason = "unlinked_anchor"
	NileSyncHeightLimit    NileSyncReason = "height_limit"
	NileSyncNoProgress     NileSyncReason = "no_progress"
)

const (
	NileOpenFreshConnection NileAdmissionAction = "open_fresh_connection"
	NileIgnoreSyncMessage   NileAdmissionAction = "discard_sync_message"
)

// NileInitialSyncError describes a protocol or exchange rejection. HELLO and
// local view failures still use NileAdmissionError.
type NileInitialSyncError struct {
	Reason NileSyncReason
	Next   NileAdmissionAction
	detail string
}

func (e *NileInitialSyncError) Error() string {
	return fmt.Sprintf("nile initial sync: %s: %s", e.Reason, e.detail)
}

func nileSyncReject(reason NileSyncReason, next NileAdmissionAction, format string, args ...any) error {
	return &NileInitialSyncError{reason, next, fmt.Sprintf(format, args...)}
}

type nileSyncPhase uint8

const (
	nileSyncBuilding nileSyncPhase = iota
	nileSyncLocalHelloReady
	nileSyncTakingLocalHello
	nileSyncAwaitPeerHello
	nileSyncHeadMatched
	nileSyncWaiting
	nileSyncChecking
	nileSyncReady
	nileSyncTaking
	nileSyncFetching
	nileSyncCheckingBlock
	nileSyncBlocksReady
	nileSyncTakingBlocks
	nileSyncAwaitingConsumer
	nileSyncRetired
)

type nileSyncAttempt struct {
	network   SyncNetwork
	source    NileSyncSource
	view      NileChainView
	policy    NileSyncPolicy
	deadline  time.Time
	phase     nileSyncPhase
	local     NileChainSnapshot
	hello     []byte
	peerSolid PeerBlock // this connection's HELLO claim, not local chain evidence
	headMatch *nileHeadMatchProof
	summary   []NileChainPoint
	plan      *NileInitialFetchPlan
	fetch     *nileFetchBatch
	series    *nileFetchSeries
}

// NileInitialSync owns one initial exchange at a time. Keep it across source
// changes. The protocol has no request ID, so a connection can never be
// re-armed for another summary: on retry or timeout use a genuinely new
// connection, not a new number on the old connection. Batched fetches may
// request only disjoint prefixes of this one summary's checked inventory.
// No chain-view calls are made with the state mutex held.
type NileInitialSync struct {
	mu         sync.Mutex
	active     *nileSyncAttempt
	generation uint64
	clock      func() time.Time
	network    SyncNetwork
}

// NewNileInitialSync accepts a local monotonic clock for deadline checks;
// nil uses time.Now. The zero value also uses time.Now and defaults to Nile.
func NewNileInitialSync(clock func() time.Time) *NileInitialSync {
	return NewInitialSyncForNetwork(clock, NileSyncNetwork())
}

// NewInitialSyncForNetwork creates an initial-sync state machine bound to the
// supplied TRON network parameters (Mainnet or Nile).
func NewInitialSyncForNetwork(clock func() time.Time, net SyncNetwork) *NileInitialSync {
	return &NileInitialSync{clock: clock, network: net.withDefaults()}
}

func (s *NileInitialSync) net() SyncNetwork {
	return s.network.withDefaults()
}

func (s *NileInitialSync) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

// Begin is the inbound-only diagnostic entry, taking an actual deframed
// peer HELLO, not a caller-supplied candidate. For the paired application
// exchange use PrepareLocalHello, TakeLocalHello, then ReceivePeerHello.
// The view's CanonicalID must read both the retained solid prefix and the
// *unfinalized* tail at one revision; a tail ID is not a finality claim.
func (s *NileInitialSync) Begin(source NileSyncSource, hello []byte, view NileChainView, policy NileSyncPolicy) (*NileSummaryRequest, error) {
	a, err := s.reserveInitial(source, view, policy)
	if err != nil {
		return nil, err
	}
	return s.beginSummary(a, hello, nil)
}

func (s *NileInitialSync) reserveInitial(source NileSyncSource, view NileChainView, policy NileSyncPolicy) (*nileSyncAttempt, error) {
	attempt := &nileSyncAttempt{
		network: s.net(), source: source, view: view, policy: policy, deadline: s.now().Add(policy.Timeout),
		phase: nileSyncBuilding,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if source.Peer == "" || source.Connection <= s.generation {
		return nil, nileSyncReject(NileSyncNeedConnection, NileOpenFreshConnection, "use a fresh local connection generation")
	}
	s.generation = source.Connection
	s.active = nil
	if policy.Timeout <= 0 || policy.MaxHeight <= 0 {
		return nil, nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "require positive timeout and local height ceiling")
	}
	if view == nil {
		return nil, nileReject(NileInvalidLocalView, NileInspectLocalView, "no local chain view")
	}
	s.active = attempt
	return attempt, nil
}

func (s *NileInitialSync) beginSummary(a *nileSyncAttempt, hello []byte, pinned *NileChainSnapshot) (*NileSummaryRequest, error) {
	message, err := a.makeSummary(hello, pinned)
	if err == nil {
		err = a.recheckView()
	}
	if err := s.finish(a, nileSyncWaiting, err); err != nil {
		return nil, err
	}
	return &NileSummaryRequest{Source: a.source, ViewRevision: a.local.Revision, Message: message}, nil
}

// ReceiveInventory consumes one response for the waiting connection. A
// duplicate or an event from another connection cannot replace a plan.
// Even a valid response releases no IDs until TakePlan rechecks the binding.
func (s *NileInitialSync) ReceiveInventory(source NileSyncSource, message []byte) error {
	return s.receiveInventory(source, message, false)
}

// The guarded coordinator requires the current-head anchor before treating
// an otherwise valid candidate as temporarily unsuitable.
func (s *NileInitialSync) receiveInventory(source NileSyncSource, message []byte, requireHead bool) error {
	a, err := s.claim(source, nileSyncWaiting, nileSyncChecking)
	if err != nil {
		return err
	}
	a.plan, err = a.checkInventory(message, requireHead)
	// Do not attribute a contradictory reply to the peer on a stale or
	// unreadable local view.
	if viewErr := a.recheckView(); viewErr != nil {
		err = viewErr
	}
	return s.finish(a, nileSyncReady, err)
}

// TakePlan is the one-time handoff. The caller must not cache a returned
// plan across a chain or connection change. Diagnostic callers that take the
// plan consume the exchange; BeginFetch instead uses the private plan directly.
func (s *NileInitialSync) TakePlan(source NileSyncSource) (*NileInitialFetchPlan, error) {
	a, err := s.claim(source, nileSyncReady, nileSyncTaking)
	if err != nil {
		return nil, err
	}
	if err := s.finish(a, nileSyncRetired, a.recheckView()); err != nil {
		return nil, err
	}
	return a.plan, nil
}

// Abandon retires the active generation on disconnect or cancellation.
// A late cancellation must not affect a newly selected source.
func (s *NileInitialSync) Abandon(source NileSyncSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.source == source {
		s.active = nil
	}
}

func (s *NileInitialSync) claim(source NileSyncSource, want, next nileSyncPhase) (*nileSyncAttempt, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(source, now)
	if err != nil {
		return nil, err
	}
	if a.phase != want {
		if want == nileSyncBlocksReady && (a.phase == nileSyncFetching || a.phase == nileSyncCheckingBlock) {
			return nil, nileSyncReject(NileFetchIncomplete, NileWaitForBlocks,
				"received %d of %d requested blocks", a.fetch.received, len(a.fetch.slots))
		}
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no exchange waiting for this event")
	}
	a.phase = next
	return a, nil
}

// find requires mu. A mismatched event must not retire another connection.
func (s *NileInitialSync) find(source NileSyncSource, now time.Time) (*nileSyncAttempt, error) {
	a := s.active
	switch {
	case a == nil:
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no active exchange")
	case a.source != source:
		return nil, nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "event is not from the selected connection")
	case !now.Before(a.deadline):
		s.active = nil
		return nil, nileSyncReject(NileSyncTimedOut, NileOpenFreshConnection, "initial exchange deadline expired")
	default:
		return a, nil
	}
}

func (s *NileInitialSync) finish(a *nileSyncAttempt, next nileSyncPhase, err error) error {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	// A connection generation is never reused, so only this attempt can
	// be found by its source. Don't publish a result of an old read.
	if _, stateErr := s.find(a.source, now); stateErr != nil {
		return stateErr
	}
	if err != nil || next == nileSyncRetired {
		s.active = nil
	} else {
		if next == nileSyncAwaitingConsumer {
			a.fetch = nil // handoff transfers all block payloads to the caller
		}
		a.phase = next
	}
	return err
}

func (a *nileSyncAttempt) recheckView() error {
	if err := a.view.CheckRevision(a.local.Revision); err != nil {
		return nileReadError("recheck initial sync revision", err)
	}
	return nil
}
