package p2p

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var (
	ErrNileStaticPeerHelloNotPending  = errors.New("nile static transport: no pending application HELLO for this binding")
	ErrNileStaticPeerHelloFrame       = errors.New("nile static transport: expected a bounded application HELLO or a validated transport Ping/Pong")
	ErrNileStaticPeerHelloUnsupported = errors.New("nile static transport: unsupported application HELLO profile")
	ErrNileStaticPeerHelloIdentity    = errors.New("nile static transport: application and transport peer IDs differ")
)

// NileStaticPeerHelloResult contains either an independently validated
// transport keepalive or an unsent application summary. Neither result is
// evidence of liveness, peer authentication, or downloaded blocks.
type NileStaticPeerHelloResult struct {
	KeepAlive *nilewire.ValidatedKeepAlive
	Summary   *NileSummaryRequest
}

type nileStaticPeerHello struct {
	initial *NileInitialSync
	attempt *nileSyncAttempt
	reading bool
}

// ReadPeerApplicationHelloUntil consumes at most one frame, on the admitted
// stream and the exact initial exchange that sent the local application
// HELLO. The pinned revision must still be valid before and after the read.
// A Ping/Pong leaves the attempt pending without replying or changing its
// deadline. The caller must serialize use of the holder and exchange.
func (t *NileStaticTransport) ReadPeerApplicationHelloUntil(source NileSyncSource, until time.Time) (NileStaticPeerHelloResult, error) {
	var zero NileStaticPeerHelloResult
	wire, err := t.boundWire(source)
	if err != nil {
		return zero, err
	}
	o := t.owner
	if wire.Stage() == nilewire.OutboundStopped {
		o.forgetPeerHello()
		return zero, wire.StopLocally()
	}
	p := o.pendingPeerHello
	if p == nil || p.reading {
		return zero, ErrNileStaticPeerHelloNotPending
	}
	if until.IsZero() {
		return zero, nilewire.ErrOutboundReadDeadlineRequired
	}
	if p.attempt.deadline.Before(until) {
		until = p.attempt.deadline
	}
	revision := p.attempt.local.Revision
	wantID := o.peerTransportHello.From.NodeID
	p.reading = true
	defer func() { p.reading = false }()

	forget := func() {
		if o.pendingPeerHello == p {
			o.pendingPeerHello = nil
		}
	}
	stop := func(phase nileSyncPhase) {
		forget()
		p.abandonInPhase(phase)
		wire.StopLocally() // no notification; an existing wire error remains first
	}
	check := func(phase nileSyncPhase) error {
		now := p.initial.now()
		if o.wire != wire || o.source != source {
			return ErrNileStaticTransportWrongSource
		}
		if wire.Stage() == nilewire.OutboundStopped {
			return wire.StopLocally()
		}
		if o.pendingPeerHello != p || !p.inPhase(phase) {
			return ErrNileStaticPeerHelloNotPending
		}
		if !now.Before(until) {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	checkPending := func() error {
		err := check(nileSyncAwaitPeerHello)
		if err == nil {
			viewErr := p.attempt.view.CheckRevision(revision)
			// The view is called unlocked. Recheck the binding, phase and
			// deadline before using its result or retiring an attempt.
			err = check(nileSyncAwaitPeerHello)
			if err == nil && viewErr != nil {
				err = nileReadError("recheck local revision for peer application HELLO", viewErr)
			}
		}
		if err == ErrNileStaticPeerHelloNotPending {
			// The standalone initial API may already have handed off a
			// summary. Do not revoke it or stop its stream in that case.
			forget()
		} else if err != nil {
			stop(nileSyncAwaitPeerHello)
		}
		return err
	}
	if err := checkPending(); err != nil {
		return zero, err
	}

	message, err := wire.ReadValidatedClassifiedUntil(until)
	if err != nil {
		stop(nileSyncAwaitPeerHello)
		return zero, err
	}
	if err := checkPending(); err != nil {
		return zero, err
	}
	if message.KeepAlive != nil {
		return NileStaticPeerHelloResult{KeepAlive: message.KeepAlive}, nil
	}
	if err := checkStaticPeerHelloIdentity(message.UpperPayload, wantID); err != nil {
		stop(nileSyncAwaitPeerHello)
		return zero, err
	}

	summary, err := p.initial.ReceivePeerHello(source, message.UpperPayload)
	if err != nil {
		stop(nileSyncAwaitPeerHello)
		return zero, err
	}
	if err := check(nileSyncWaiting); err != nil {
		// This summary was built here but never published, so it is safe
		// to retire this exact attempt if it is still waiting.
		stop(nileSyncWaiting)
		return zero, err
	}
	forget()
	o.pendingSummary = &nileStaticSummary{
		exchange: p, source: summary.Source, revision: summary.ViewRevision,
		deadline: p.attempt.deadline, message: bytes.Clone(summary.Message),
	}
	return NileStaticPeerHelloResult{Summary: summary}, nil
}

func (p *nileStaticPeerHello) inPhase(phase nileSyncPhase) bool {
	p.initial.mu.Lock()
	defer p.initial.mu.Unlock()
	return p.initial.active == p.attempt && p.attempt.phase == phase
}

func (p *nileStaticPeerHello) abandonInPhase(phase nileSyncPhase) {
	p.initial.mu.Lock()
	defer p.initial.mu.Unlock()
	if p.initial.active == p.attempt && p.attempt.phase == phase {
		p.initial.active = nil
	}
}

func (o *nileStaticTransportOwner) forgetPeerHello() {
	if p := o.pendingPeerHello; p != nil {
		o.pendingPeerHello = nil
		p.abandonInPhase(nileSyncAwaitPeerHello)
	}
}

func checkStaticPeerHelloIdentity(message []byte, want [nilewire.HelloNodeIDSize]byte) error {
	if len(message) < 2 || len(message) > NileHelloLimit || message[0] != 0x20 {
		return ErrNileStaticPeerHelloFrame
	}
	var hello core.HelloMessage
	if err := (proto.UnmarshalOptions{RecursionLimit: 16}).Unmarshal(message[1:], &hello); err != nil {
		return fmt.Errorf("%w: malformed protobuf body", ErrNileStaticPeerHelloFrame)
	}
	from := hello.GetFrom()
	if from == nil || len(from.GetNodeId()) != len(want) || want == ([nilewire.HelloNodeIDSize]byte{}) {
		return fmt.Errorf("%w: a complete From.NodeId is required for static binding", ErrNileStaticPeerHelloUnsupported)
	}
	if !bytes.Equal(from.GetNodeId(), want[:]) {
		return ErrNileStaticPeerHelloIdentity
	}
	// The supported local profile is unsigned. The vendored schema lacks
	// newer auth extensions, so this path does not accept unknown top-level
	// fields and cannot silently admit an unchecked signature or relay.
	if len(hello.GetAddress()) != 0 || len(hello.GetSignature()) != 0 ||
		len(hello.ProtoReflect().GetUnknown()) != 0 ||
		(hello.GetNodeType() != 0 && hello.GetNodeType() != nilePrunedNodeType) {
		return fmt.Errorf("%w: only the known unsigned node profile is supported", ErrNileStaticPeerHelloUnsupported)
	}
	if _, err := makeNileHelloEndpoint(NileHelloEndpoint{
		IPv4: string(from.GetAddress()), IPv6: string(from.GetAddressIpv6()),
		Port: int(from.GetPort()), NodeID: from.GetNodeId(),
	}); err != nil {
		return fmt.Errorf("%w: invalid application From endpoint", ErrNileStaticPeerHelloUnsupported)
	}
	return nil
}
