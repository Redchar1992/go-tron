package p2p

import (
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
)

// ErrNileViewStale distinguishes a changed view from an I/O failure.
var ErrNileViewStale = errors.New("local Nile chain view changed")

// NileChainPoint is a local canonical height and its complete block ID.
type NileChainPoint struct {
	Number int64
	ID     [block.HashLen]byte
}

// NileChainSnapshot describes one revision of the trusted local canonical
// chain. GenesisID remains available as a network anchor after pruning.
type NileChainSnapshot struct {
	Revision  uint64
	GenesisID [block.HashLen]byte
	Lowest    int64
	Solid     NileChainPoint
	Head      NileChainPoint
}

// NileChainView is read-only. The provider must pin Snapshot and CanonicalID
// to the same revision, not collect independent live head, solid and index reads.
// A revision must change (and not be reused) on any change to the chain or
// its retained history. CanonicalID returns found=false for a missing row;
// it must return ErrNileViewStale rather than reading a different revision.
// CheckRevision must fail with ErrNileViewStale if revision is no longer current.
type NileChainView interface {
	Snapshot() (NileChainSnapshot, error)
	CanonicalID(revision uint64, height int64) (id [block.HashLen]byte, found bool, err error)
	CheckRevision(revision uint64) error
}

type NileAdmissionReason string

const (
	NileInvalidHello     NileAdmissionReason = "invalid_hello"
	NileInvalidLocalView NileAdmissionReason = "invalid_local_view"
	NileLocalReadFailed  NileAdmissionReason = "local_read_failed"
	NileStaleLocalView   NileAdmissionReason = "stale_local_view"
	NilePeerCannotBridge NileAdmissionReason = "peer_cannot_bridge"
	NileMissingHistory   NileAdmissionReason = "missing_local_history"
	NileSolidConflict    NileAdmissionReason = "solid_conflict"
	NilePeerNotAhead     NileAdmissionReason = "peer_not_ahead"
)

type NileAdmissionAction string

const (
	NileSelectAnotherPeer NileAdmissionAction = "select_another_peer"
	NileInspectLocalView  NileAdmissionAction = "inspect_local_view"
	NileRefreshLocalView  NileAdmissionAction = "refresh_local_view"
	NileVerifyAncestor    NileAdmissionAction = "verify_common_ancestor"
)

// NileAdmissionError explains why there is no candidate and what to do next.
// A local error must not be taken as evidence of a misbehaving peer.
type NileAdmissionError struct {
	Reason NileAdmissionReason
	Next   NileAdmissionAction
	cause  error
}

func (e *NileAdmissionError) Error() string {
	return fmt.Sprintf("nile admission: %s: %v", e.Reason, e.cause)
}

func (e *NileAdmissionError) Unwrap() error { return e.cause }

// NileSyncCandidate is provisional. The anchor bounds are inclusive possible
// search bounds, not proof of an ancestor, availability or finality. A solid
// match proves only the advertised ID at that height. If not matched, the
// peer's solid is ahead of the local solid and has not been compared.
//
// Recheck ViewRevision on the same source before using this result, and
// establish a common ancestor no lower than local solid before syncing.
type NileSyncCandidate struct {
	Claims           PeerChain
	ViewRevision     uint64
	PeerSolidMatched bool
	MinAnchor        int64
	MaxAnchor        int64
	Next             NileAdmissionAction
}

// AdmitNileHello screens one deframed HELLO for catch-up against Nile. It authenticates
// neither the peer nor the chain it will actually serve. It stores nothing:
// every rejected call returns a nil candidate, and another peer starts afresh.
func AdmitNileHello(message []byte, view NileChainView) (*NileSyncCandidate, error) {
	return AdmitPeerHello(message, view, NileSyncNetwork())
}

// AdmitPeerHello screens one deframed P2P_HELLO against the specified network.
func AdmitPeerHello(message []byte, view NileChainView, net SyncNetwork) (*NileSyncCandidate, error) {
	net = net.withDefaults()
	peer, err := InspectPeerHello(message, net)
	if err != nil {
		return nil, &NileAdmissionError{NileInvalidHello, NileSelectAnotherPeer, err}
	}
	if view == nil {
		return nil, nileReject(NileInvalidLocalView, NileInspectLocalView, "no local chain view")
	}
	local, err := view.Snapshot()
	if err != nil {
		return nil, nileReadError("read snapshot", err)
	}
	if err := local.validateFor(net); err != nil {
		return nil, &NileAdmissionError{NileInvalidLocalView, NileInspectLocalView, err}
	}

	candidate, reject := admitSnapshotFor(*peer, local, view, net)
	if reject != nil && (reject.Reason == NileStaleLocalView || reject.Reason == NileLocalReadFailed) {
		return nil, reject
	}
	// Do not publish a view-dependent decision (including a rejection)
	// if the view changed while it was being checked.
	if err := view.CheckRevision(local.Revision); err != nil {
		return nil, nileReadError("recheck revision", err)
	}
	if reject != nil {
		return nil, reject
	}
	return candidate, nil
}

func (s NileChainSnapshot) validate() error {
	return s.validateFor(NileSyncNetwork())
}

func (s NileChainSnapshot) validateFor(net SyncNetwork) error {
	net = net.withDefaults()
	if hex.EncodeToString(s.GenesisID[:]) != net.GenesisID {
		return fmt.Errorf("local genesis does not match %s", net.Name)
	}
	if s.Lowest < 0 || s.Lowest > s.Solid.Number || s.Solid.Number > s.Head.Number {
		return fmt.Errorf("inconsistent local lowest/solid/head: %d/%d/%d", s.Lowest, s.Solid.Number, s.Head.Number)
	}
	if !localIDAtFor(s.Solid.ID, s.Solid.Number, net.GenesisID) || !localIDAtFor(s.Head.ID, s.Head.Number, net.GenesisID) {
		return errors.New("local solid or head ID does not match its height")
	}
	if s.Solid.Number == s.Head.Number && s.Solid.ID != s.Head.ID {
		return errors.New("local solid conflicts with head at the same height")
	}
	return nil
}

func nileLocalIDAt(id [block.HashLen]byte, height int64) bool {
	return localIDAtFor(id, height, config.NileGenesisID)
}

func localIDAtFor(id [block.HashLen]byte, height int64, genesisID string) bool {
	return block.NumberFromID(id[:]) == height && (height != 0 || hex.EncodeToString(id[:]) == genesisID)
}

func admitNileSnapshot(peer PeerChain, local NileChainSnapshot, view NileChainView) (*NileSyncCandidate, *NileAdmissionError) {
	return admitSnapshotFor(peer, local, view, NileSyncNetwork())
}

func admitSnapshotFor(peer PeerChain, local NileChainSnapshot, view NileChainView, net SyncNetwork) (*NileSyncCandidate, *NileAdmissionError) {
	comparable, reject := checkPeerHistoryFor(peer, local, view, net)
	if reject != nil {
		return nil, reject
	}
	if peer.Head.Number <= local.Head.Number {
		return nil, nileReject(NilePeerNotAhead, NileSelectAnotherPeer,
			"peer head %d does not extend local head %d", peer.Head.Number, local.Head.Number)
	}
	return &NileSyncCandidate{
		Claims: peer, ViewRevision: local.Revision, PeerSolidMatched: comparable,
		MinAnchor: max(local.Solid.Number, peer.Lowest), MaxAnchor: local.Head.Number,
		Next: NileVerifyAncestor,
	}, nil
}

// HELLO compatibility is common to history (peer ahead) and announcements
// (exactly matching head). The forward-progress rule belongs to history only.
func checkNilePeerHistory(peer PeerChain, local NileChainSnapshot, view NileChainView) (bool, *NileAdmissionError) {
	return checkPeerHistoryFor(peer, local, view, NileSyncNetwork())
}

func checkPeerHistoryFor(peer PeerChain, local NileChainSnapshot, view NileChainView, net SyncNetwork) (bool, *NileAdmissionError) {
	net = net.withDefaults()
	// Like java-tron, require the peer to retain at least a possible
	// anchor at or below our head. head+1 alone cannot provide that anchor.
	if peer.Lowest > local.Head.Number {
		return false, nileReject(NilePeerCannotBridge, NileSelectAnotherPeer,
			"peer lowest %d exceeds local head %d", peer.Lowest, local.Head.Number)
	}
	comparable := peer.Solid.Number <= local.Solid.Number
	if comparable {
		n := peer.Solid.Number
		if n < local.Lowest {
			return false, nileReject(NileMissingHistory, NileSelectAnotherPeer,
				"peer solid %d is below local lowest %d", n, local.Lowest)
		}
		id, found, err := view.CanonicalID(local.Revision, n)
		switch {
		case err != nil:
			return false, nileReadError(fmt.Sprintf("read canonical block %d", n), err)
		case !found:
			return false, nileReject(NileMissingHistory, NileInspectLocalView,
				"no canonical block %d in retained solid range [%d,%d]", n, local.Lowest, local.Solid.Number)
		case !localIDAtFor(id, n, net.GenesisID) || (n == local.Solid.Number && id != local.Solid.ID):
			return false, nileReject(NileInvalidLocalView, NileInspectLocalView,
				"canonical block %d (%x) contradicts the local snapshot", n, id)
		case hex.EncodeToString(id[:]) != peer.Solid.ID:
			return false, nileReject(NileSolidConflict, NileSelectAnotherPeer,
				"solid block %d: peer %s != local %x", n, peer.Solid.ID, id)
		}
	}
	return comparable, nil
}

func nileReject(reason NileAdmissionReason, next NileAdmissionAction, format string, args ...any) *NileAdmissionError {
	return &NileAdmissionError{reason, next, fmt.Errorf(format, args...)}
}

func nileReadError(operation string, err error) *NileAdmissionError {
	if errors.Is(err, ErrNileViewStale) {
		return nileReject(NileStaleLocalView, NileRefreshLocalView, "%s: %w", operation, err)
	}
	return nileReject(NileLocalReadFailed, NileInspectLocalView, "%s: %w", operation, err)
}
