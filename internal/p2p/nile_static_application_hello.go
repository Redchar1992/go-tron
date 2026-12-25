package p2p

import (
	"errors"
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

var ErrNileStaticApplicationHelloUsed = errors.New("nile static transport: application HELLO already attempted for this binding")

// WriteApplicationHelloUntil prepares and sends one ordinary-node application
// HELLO after transport admission. Bind's local HELLO timestamp supplies the
// caller's local connection start in Unix milliseconds. On success the same
// initial exchange awaits a peer application HELLO. The caller must serialize
// use of this transport and exchange during the handoff. The single-attempt
// rule applies to this path, not to the generic upper-layer writer. A failed
// post-write handoff does not mean the HELLO was not sent.
func (t *NileStaticTransport) WriteApplicationHelloUntil(source NileSyncSource, initial *NileInitialSync, view NileHelloChainView, policy NileSyncPolicy, until time.Time) error {
	wire, err := t.boundWire(source)
	if err != nil {
		return err
	}
	switch wire.Stage() {
	case nilewire.OutboundStopped:
		return wire.StopLocally() // retains the original terminal cause
	case nilewire.OutboundPayloads:
	default:
		return nilewire.ErrOutboundOrder
	}
	o := t.owner
	if o.applicationHelloUsed {
		return ErrNileStaticApplicationHelloUsed
	}
	if initial == nil || view == nil || policy.MaxHeight <= 0 || policy.Timeout <= 0 {
		return nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "require an initial exchange, a local HELLO view and positive policy bounds")
	}
	if until.IsZero() {
		return nilewire.ErrOutboundWriteDeadlineRequired
	}
	local, startedAtMillis := o.localEndpoint, o.startedAtMillis
	o.applicationHelloUsed = true
	if !initial.now().Before(until) {
		wire.StopLocally()
		return os.ErrDeadlineExceeded
	}
	endpoint := NileHelloEndpoint{IPv4: local.IPv4, IPv6: local.IPv6, Port: int(local.Port), NodeID: local.NodeID[:]}
	if err := initial.PrepareLocalHello(source, view, endpoint, startedAtMillis, policy); err != nil {
		// Prepare handles failure of its own reservation. Don't abandon an
		// existing attempt if it refused to reserve this generation at all.
		wire.StopLocally()
		return err
	}
	initial.mu.Lock()
	attempt := initial.active
	owned := attempt != nil && attempt.source == source && attempt.phase == nileSyncLocalHelloReady
	initial.mu.Unlock()
	lost := func() error {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "application HELLO handoff is no longer current")
	}
	if !owned {
		wire.StopLocally()
		return lost()
	}
	published := false
	defer func() {
		if published {
			return
		}
		initial.mu.Lock()
		advanced := initial.active == attempt &&
			attempt.phase != nileSyncLocalHelloReady && attempt.phase != nileSyncAwaitPeerHello
		if initial.active == attempt && !advanced {
			initial.active = nil
		}
		initial.mu.Unlock()
		if !advanced || t.owner != o || o.source != source || o.wire != wire {
			wire.StopLocally() // keep the first I/O error, if any
		}
	}()
	hello, err := initial.TakeLocalHello(source)
	if err != nil {
		return err
	}
	if hello.Deadline.Before(until) {
		until = hello.Deadline
	}
	if err := view.CheckRevision(hello.ViewRevision); err != nil {
		return nileReadError("recheck local revision before writing application HELLO", err)
	}
	check := func() error {
		now := initial.now()
		if t.owner != o || o.source != source || o.wire != wire {
			return ErrNileStaticTransportWrongSource
		}
		if wire.Stage() == nilewire.OutboundStopped {
			return wire.StopLocally()
		}
		initial.mu.Lock()
		matches := initial.active == attempt && attempt.phase == nileSyncAwaitPeerHello &&
			attempt.local.Revision == hello.ViewRevision && attempt.deadline.Equal(hello.Deadline)
		initial.mu.Unlock()
		if !matches {
			return lost()
		}
		if !now.Before(until) {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if err := wire.WriteUpperPayloadUntil(hello.Message, until); err != nil {
		return err
	}
	if err := checkStaticSentRevision(check, view, hello.ViewRevision, "recheck local revision after writing application HELLO"); err != nil {
		return err
	}
	o.pendingPeerHello = &nileStaticPeerHello{initial: initial, attempt: attempt}
	published = true
	return nil
}

// A complete write is not permission to publish the next waiting state.
// Check ownership and deadline around the unlocked pinned view callback.
func checkStaticSentRevision(check func() error, view NileChainView, revision uint64, operation string) error {
	if err := check(); err != nil {
		return err
	}
	viewErr := view.CheckRevision(revision)
	if err := check(); err != nil {
		return err
	}
	if viewErr != nil {
		return nileReadError(operation, viewErr)
	}
	return nil
}
