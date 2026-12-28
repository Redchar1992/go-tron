package p2p

import (
	"bytes"
	"fmt"
	"net/netip"
	"time"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	nileHelloMessage   byte  = 0x20
	nilePrunedNodeType int32 = 1  // ChainBaseManager.NodeType.LITE
	nileHelloMaxNodeID       = 64 // local fixture bound, not a negotiated identity format

	NileSyncInvalidEndpoint NileSyncReason = "invalid_local_hello_endpoint"
)

// NileHelloChainView extends the read-only admission view only for outbound
// advertisements. HasRetainedBlocks must attest that every canonical block
// body in the inclusive interval is locally readable at the given revision.
// An index or a set of downloaded candidates alone is not sufficient.
// A missing body/gap returns false, nil; a changed view returns ErrNileViewStale.
type NileHelloChainView interface {
	NileChainView
	HasRetainedBlocks(revision uint64, lowest, head int64) (bool, error)
}

// NileHelloEndpoint is explicit fixture input for the offline exchange.
// Host fields are optional numeric literals; at least one is required. NodeID
// is optional opaque fixture data, not a signer, authenticated identity or
// transport/discovery configuration. No host or identifier is auto-discovered.
type NileHelloEndpoint struct {
	IPv4   string
	IPv6   string
	Port   int
	NodeID []byte
}

// NileLocalHello is a one-time handoff to the named source at ViewRevision.
// Only Message is the deframed P2P_HELLO. This does not make the node ready
// or establish an authenticated Java session. If queued, the sender must
// recheck the connection, deadline and revision immediately before use.
type NileLocalHello struct {
	Source       NileSyncSource
	ViewRevision uint64
	Deadline     time.Time
	Message      []byte
}

// PrepareLocalHello freezes an unsigned ordinary-node advertisement from
// local state only. startedAtMillis is the caller's local connection start
// time in Unix milliseconds, not a peer value. Prepare does not hand out
// bytes; TakeLocalHello must first recheck the prepared revision.
func (s *NileInitialSync) PrepareLocalHello(source NileSyncSource, view NileHelloChainView, endpoint NileHelloEndpoint,
	startedAtMillis int64, policy NileSyncPolicy) error {
	a, err := s.reserveInitial(source, view, policy)
	if err != nil {
		return err
	}
	from, err := makeNileHelloEndpoint(endpoint)
	if err == nil && startedAtMillis <= 0 {
		err = nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "require positive local connection start time in milliseconds")
	}
	if err == nil {
		a.local, err = snapshotHelloFor(view, a.network)
	}
	if err == nil {
		a.hello, err = marshalLocalHelloFor(a.local, from, startedAtMillis, a.network)
	}
	if err == nil {
		err = a.recheckView()
	}
	return s.finish(a, nileSyncLocalHelloReady, err)
}

// TakeLocalHello hands out the prepared bytes at most once. No peer
// declaration may start a paired summary before this handoff.
func (s *NileInitialSync) TakeLocalHello(source NileSyncSource) (*NileLocalHello, error) {
	a, err := s.claim(source, nileSyncLocalHelloReady, nileSyncTakingLocalHello)
	if err != nil {
		return nil, err
	}
	out := &NileLocalHello{Source: source, ViewRevision: a.local.Revision, Deadline: a.deadline, Message: a.hello}
	a.hello = nil
	if err := s.finish(a, nileSyncAwaitPeerHello, a.recheckView()); err != nil {
		return nil, err
	}
	return out, nil
}

// ReceivePeerHello uses the normal P02 admission and P03 summary logic,
// pinned to the very snapshot already advertised on this connection.
func (s *NileInitialSync) ReceivePeerHello(source NileSyncSource, hello []byte) (*NileSummaryRequest, error) {
	a, err := s.claim(source, nileSyncAwaitPeerHello, nileSyncBuilding)
	if err != nil {
		return nil, err
	}
	if err := a.recheckView(); err != nil {
		return nil, s.finish(a, nileSyncRetired, err)
	}
	return s.beginSummary(a, hello, &a.local)
}

func snapshotNileHello(view NileHelloChainView) (NileChainSnapshot, error) {
	return snapshotHelloFor(view, NileSyncNetwork())
}

func snapshotHelloFor(view NileHelloChainView, net SyncNetwork) (NileChainSnapshot, error) {
	net = net.withDefaults()
	local, err := view.Snapshot()
	if err != nil {
		return NileChainSnapshot{}, nileReadError("read local HELLO snapshot", err)
	}
	if err := local.validateFor(net); err != nil {
		return NileChainSnapshot{}, &NileAdmissionError{NileInvalidLocalView, NileInspectLocalView, err}
	}
	for i, n := range [...]int64{local.Lowest, local.Solid.Number, local.Head.Number} {
		if (i == 1 && n == local.Lowest) || (i == 2 && n == local.Solid.Number) {
			continue // already witnessed the same boundary
		}
		id, found, err := view.CanonicalID(local.Revision, n)
		switch {
		case err != nil:
			return NileChainSnapshot{}, nileReadError(fmt.Sprintf("read local HELLO block %d", n), err)
		case !found:
			return NileChainSnapshot{}, nileReject(NileMissingHistory, NileInspectLocalView, "local HELLO boundary %d is missing", n)
		case !localIDAtFor(id, n, net.GenesisID) || (n == local.Solid.Number && id != local.Solid.ID) ||
			(n == local.Head.Number && id != local.Head.ID):
			return NileChainSnapshot{}, nileReject(NileInvalidLocalView, NileInspectLocalView,
				"canonical block %d contradicts the local HELLO snapshot", n)
		}
	}
	present, err := view.HasRetainedBlocks(local.Revision, local.Lowest, local.Head.Number)
	if err != nil {
		return NileChainSnapshot{}, nileReadError("check local HELLO retained range", err)
	}
	if !present {
		return NileChainSnapshot{}, nileReject(NileMissingHistory, NileInspectLocalView,
			"cannot advertise a readable range [%d,%d]", local.Lowest, local.Head.Number)
	}
	return local, nil
}

func makeNileHelloEndpoint(endpoint NileHelloEndpoint) (*core.Endpoint, error) {
	bad := func(detail string) (*core.Endpoint, error) {
		return nil, nileSyncReject(NileSyncInvalidEndpoint, NileInspectLocalView, "%s", detail)
	}
	if endpoint.Port <= 0 || endpoint.Port > 65535 {
		return bad("local HELLO port is outside 1..65535")
	}
	if endpoint.IPv4 == "" && endpoint.IPv6 == "" {
		return bad("local HELLO requires an explicit numeric IP literal")
	}
	if len(endpoint.NodeID) > nileHelloMaxNodeID {
		return bad("local HELLO node ID exceeds the fixture limit")
	}
	from := &core.Endpoint{Port: int32(endpoint.Port), NodeId: bytes.Clone(endpoint.NodeID)}
	for _, entry := range []struct {
		text string
		v4   bool
		dst  *[]byte
	}{
		{endpoint.IPv4, true, &from.Address},
		{endpoint.IPv6, false, &from.AddressIpv6},
	} {
		if entry.text == "" {
			continue
		}
		ip, err := netip.ParseAddr(entry.text)
		if err != nil || ip.Is4() != entry.v4 || ip.Is4In6() || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
			return bad("local HELLO endpoint must use a numeric unscoped address of the specified family")
		}
		// Java's Endpoint construction and getFrom use host text bytes,
		// not the packed 4/16-byte IP representation.
		*entry.dst = []byte(ip.String())
	}
	return from, nil
}

func marshalNileLocalHello(local NileChainSnapshot, from *core.Endpoint, startedAtMillis int64) ([]byte, error) {
	return marshalLocalHelloFor(local, from, startedAtMillis, NileSyncNetwork())
}

func marshalLocalHelloFor(local NileChainSnapshot, from *core.Endpoint, startedAtMillis int64, net SyncNetwork) ([]byte, error) {
	net = net.withDefaults()
	hello := &core.HelloMessage{
		From: from, Version: net.P2PVersion, Timestamp: startedAtMillis,
		GenesisBlockId: &core.HelloMessage_BlockId{Hash: local.GenesisID[:]},
		SolidBlockId:   &core.HelloMessage_BlockId{Hash: local.Solid.ID[:], Number: local.Solid.Number},
		HeadBlockId:    &core.HelloMessage_BlockId{Hash: local.Head.ID[:], Number: local.Head.Number},
		LowestBlockNum: local.Lowest,
	}
	if local.Lowest > 0 {
		// A retained genesis ID doesn't make its block body available.
		// Conservatively use LITE for any nonzero readable floor.
		hello.NodeType = nilePrunedNodeType
	}
	// Ordinary nodes don't fill witness address/signature. Don't infer a
	// production client version, relay role or readiness from this profile.
	payload, err := proto.Marshal(hello)
	if err != nil {
		return nil, fmt.Errorf("encode local P2P_HELLO: %w", err)
	}
	return append([]byte{nileHelloMessage}, payload...), nil
}
