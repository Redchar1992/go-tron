package p2p

import (
	"errors"
	"math"
	"time"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

var (
	ErrNileStaticTransportUninitialized = errors.New("nile static transport: use NewNileStaticTransport")
	ErrNileStaticTransportInvalidSource = errors.New("nile static transport: source requires a peer and positive connection generation")
	ErrNileStaticTransportWrongSource   = errors.New("nile static transport: source does not match the bound flow")
	ErrNileStaticTransportGeneration    = errors.New("nile static transport: require a strictly newer connection generation")
	ErrNileStaticTransportActive        = errors.New("nile static transport: stop the current flow before binding another")
)

// NileStaticTransport owns one serial Nile wire flow. The source is local
// metadata, distinct from the target ID declared in HELLO, and never sent
// on the wire. Keep the source with any handed-off bytes: this owner cannot
// detect bytes that a caller has relabelled. Copies share the same binding
// and generation floor. Use only serially and do not reenter from I/O or
// admission callbacks. The zero value is uninitialized.
type NileStaticTransport struct{ owner *nileStaticTransportOwner }

type nileStaticTransportOwner struct {
	generation           uint64
	source               NileSyncSource
	wire                 *nilewire.OutboundTransport
	localEndpoint        nilewire.HelloEndpoint
	startedAtMillis      int64
	applicationHelloUsed bool
	peerTransportHello   nilewire.TransportHello
	pendingPeerHello     *nileStaticPeerHello
	pendingSummary       *nileStaticSummary
	pendingInventory     *nileStaticInventory
	pendingFirstFetch    *nileStaticFetch
	sentFetch            *nileStaticFetch
}

func NewNileStaticTransport() *NileStaticTransport {
	return &NileStaticTransport{owner: &nileStaticTransportOwner{}}
}

// NileStaticTransportSnapshot describes local holder state, not peer
// liveness. Initialized distinguishes a nil/zero holder from an initialized
// holder without a wire, which has BoundGeneration zero and Stage
// OutboundUninitialized. HighestReservedGeneration includes failed
// construction attempts and may exceed BoundGeneration. CanBindNewGeneration
// means the lifecycle and generation floor allow another bind attempt, not
// that a proposed stream or configuration will be accepted.
type NileStaticTransportSnapshot struct {
	Initialized               bool
	Stage                     nilewire.OutboundStage
	HighestReservedGeneration uint64
	BoundGeneration           uint64
	CanBindNewGeneration      bool
}

// Snapshot copies local facts without touching the underlying I/O or
// changing the holder. Call it only between serial operations.
func (t *NileStaticTransport) Snapshot() NileStaticTransportSnapshot {
	if t == nil || t.owner == nil {
		return NileStaticTransportSnapshot{}
	}
	o := t.owner
	s := NileStaticTransportSnapshot{
		Initialized:               true,
		HighestReservedGeneration: o.generation,
	}
	if o.wire != nil {
		s.BoundGeneration = o.source.Connection
		s.Stage = o.wire.Stage()
	}
	s.CanBindNewGeneration = o.generation < math.MaxUint64 &&
		(o.wire == nil || s.Stage == nilewire.OutboundStopped)
	return s
}

// Bind accepts a fresh, exclusively owned stream supplied by the caller.
// It does not open, close or verify physical stream identity: the caller
// must not reuse retired I/O under a new generation. Bind performs no
// transport I/O. Once a newer attempt is reserved its generation is spent
// even if local construction fails; any previous stopped flow keeps its cause.
func (t *NileStaticTransport) Bind(source NileSyncSource, stream nilewire.OutboundDeadlineStream, cfg *config.Config, local nilewire.TransportHello, expectedPeerID []byte, admit nilewire.OutboundAdmission, deadline time.Time) error {
	if t == nil || t.owner == nil {
		return ErrNileStaticTransportUninitialized
	}
	if source.Peer == "" || source.Connection == 0 {
		return ErrNileStaticTransportInvalidSource
	}
	o := t.owner
	if source.Connection <= o.generation {
		return ErrNileStaticTransportGeneration
	}
	if o.wire != nil && o.wire.Stage() != nilewire.OutboundStopped {
		return ErrNileStaticTransportActive
	}
	o.generation = source.Connection
	o.forgetPeerHello()
	o.forgetSummary()
	o.forgetInventory()
	o.forgetFirstFetch()
	o.peerTransportHello = nilewire.TransportHello{}
	wire, err := nilewire.NewNileOutboundTransportForStaticPeer(stream, cfg, local, expectedPeerID, admit, deadline)
	if err != nil {
		return err
	}
	o.source, o.wire = source, wire
	o.localEndpoint, o.startedAtMillis = local.From, local.Timestamp
	o.applicationHelloUsed = false
	return nil
}

func (t *NileStaticTransport) ExchangeHello(source NileSyncSource) (nilewire.TransportHello, error) {
	wire, err := t.boundWire(source)
	if err != nil {
		return nilewire.TransportHello{}, err
	}
	peer, err := wire.ExchangeHello()
	if err == nil && t.owner.wire == wire {
		t.owner.peerTransportHello = peer
	}
	return peer, err
}

func (t *NileStaticTransport) ReadClassifiedUntil(source NileSyncSource, until time.Time) (nilewire.ClassifiedMessage, error) {
	wire, err := t.boundWire(source)
	if err != nil {
		return nilewire.ClassifiedMessage{}, err
	}
	defer t.retireStoppedBinding(source, wire)
	return wire.ReadClassifiedUntil(until)
}

// ReadValidatedClassifiedUntil reads one frame for the bound source, with
// transport Ping/Pong validation. It neither replies nor infers progress.
func (t *NileStaticTransport) ReadValidatedClassifiedUntil(source NileSyncSource, until time.Time) (nilewire.ValidatedClassifiedMessage, error) {
	wire, err := t.boundWire(source)
	if err != nil {
		return nilewire.ValidatedClassifiedMessage{}, err
	}
	defer t.retireStoppedBinding(source, wire)
	return wire.ReadValidatedClassifiedUntil(until)
}

func (t *NileStaticTransport) WriteUpperPayloadUntil(source NileSyncSource, message []byte, until time.Time) error {
	wire, err := t.boundWire(source)
	if err != nil {
		return err
	}
	defer t.retireStoppedBinding(source, wire)
	return wire.WriteUpperPayloadUntil(message, until)
}

// WritePingUntil explicitly sends one bounded transport Ping for source.
// It does not await a reply or schedule another Ping.
func (t *NileStaticTransport) WritePingUntil(source NileSyncSource, until time.Time) error {
	wire, err := t.boundWire(source)
	if err != nil {
		return err
	}
	defer t.retireStoppedBinding(source, wire)
	return wire.WritePingUntil(until)
}

// WritePongUntil explicitly sends a bounded transport Pong for the bound
// source. Reading a Ping does not call this method automatically.
func (t *NileStaticTransport) WritePongUntil(source NileSyncSource, until time.Time) error {
	wire, err := t.boundWire(source)
	if err != nil {
		return err
	}
	defer t.retireStoppedBinding(source, wire)
	return wire.WritePongUntil(until)
}

// RequestDisconnectUntil explicitly requests one bounded REQUESTED notice
// on the admitted flow for source. It follows the wire's stop and first
// error rules; even success does not confirm delivery to the peer.
func (t *NileStaticTransport) RequestDisconnectUntil(source NileSyncSource, until time.Time) error {
	wire, err := t.boundWire(source)
	if err != nil {
		return err
	}
	defer t.retireStoppedBinding(source, wire)
	return wire.RequestDisconnectUntil(until)
}

// StopLocally retains the bound wire's first terminal cause. Only the bound
// source can stop it; stopping sends no notification and leaves I/O ownership
// with the caller.
func (t *NileStaticTransport) StopLocally(source NileSyncSource) error {
	wire, err := t.boundWire(source)
	if err != nil {
		return err
	}
	defer t.retireStoppedBinding(source, wire)
	return wire.StopLocally()
}

// Terminal delegates use the same cleanup as an explicit stop. Check the
// actual bound wire and generation after delegation, not the error class;
// local rejections on an open stream must not cancel pending work.
func (t *NileStaticTransport) retireStoppedBinding(source NileSyncSource, wire *nilewire.OutboundTransport) {
	o := t.owner
	if o == nil || o.source != source || o.wire != wire || wire.Stage() != nilewire.OutboundStopped {
		return
	}
	o.forgetPeerHello()
	o.forgetSummary()
	o.forgetInventory()
	o.forgetFirstFetch()
}

func (t *NileStaticTransport) boundWire(source NileSyncSource) (*nilewire.OutboundTransport, error) {
	if t == nil || t.owner == nil {
		return nil, ErrNileStaticTransportUninitialized
	}
	if source.Peer == "" || source.Connection == 0 {
		return nil, ErrNileStaticTransportInvalidSource
	}
	if t.owner.wire == nil || t.owner.source != source {
		return nil, ErrNileStaticTransportWrongSource
	}
	return t.owner.wire, nil
}
