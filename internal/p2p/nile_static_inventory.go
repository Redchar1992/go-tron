package p2p

import (
	"errors"
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

var (
	ErrNileStaticInventoryNotPending = errors.New("nile static transport: no pending initial inventory from a dedicated summary write")
	ErrNileStaticInventoryFrame      = errors.New("nile static transport: expected a bounded BLOCK_CHAIN_INVENTORY or a validated transport Ping/Pong")
)

// NileStaticInventoryResult is a value snapshot. On success it contains
// either a validated KeepAlive (Kind nonzero) or Ready and its source and
// revision. Ready does not expose or consume the plan, certify any blocks,
// or remain current across a change of view or connection.
type NileStaticInventoryResult struct {
	KeepAlive    nilewire.ValidatedKeepAlive
	Ready        bool
	Source       NileSyncSource
	ViewRevision uint64
}

type nileStaticInventory struct {
	exchange *nileStaticPeerHello
	source   NileSyncSource
	revision uint64
	deadline time.Time
	reading  bool
}

// ReadInitialInventoryUntil consumes at most one frame on the binding whose
// WriteInitialSummaryUntil succeeded. A validated Ping/Pong does not change
// the pending attempt or its deadline. A checked inventory leaves the private
// plan for a later caller of BeginFetch (or standalone diagnostic TakePlan).
// This method writes no bytes. The holder and exchange must be used serially.
func (t *NileStaticTransport) ReadInitialInventoryUntil(source NileSyncSource, until time.Time) (NileStaticInventoryResult, error) {
	var zero NileStaticInventoryResult
	wire, err := t.boundWire(source)
	if err != nil {
		return zero, err
	}
	o := t.owner
	if wire.Stage() == nilewire.OutboundStopped {
		o.forgetInventory()
		return zero, wire.StopLocally()
	}
	p := o.pendingInventory
	if wire.Stage() != nilewire.OutboundPayloads || p == nil || p.source != source || p.reading {
		return zero, ErrNileStaticInventoryNotPending
	}
	if until.IsZero() {
		return zero, nilewire.ErrOutboundReadDeadlineRequired
	}
	if p.deadline.Before(until) {
		until = p.deadline
	}
	p.reading = true
	defer func() { p.reading = false }()
	forget := func() {
		if o.pendingInventory == p {
			o.pendingInventory = nil
		}
	}
	stop := func(phase nileSyncPhase) {
		forget()
		p.exchange.abandonInPhase(phase)
		wire.StopLocally() // preserve the first wire cause and send no notice
	}
	check := func(phase nileSyncPhase) error {
		now := p.exchange.initial.now()
		if o.wire != wire || o.source != source {
			return ErrNileStaticTransportWrongSource
		}
		if wire.Stage() == nilewire.OutboundStopped {
			return wire.StopLocally()
		}
		if o.pendingInventory != p || !p.exchange.inPhase(phase) {
			return ErrNileStaticInventoryNotPending
		}
		if !now.Before(until) {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	checkRevision := func(phase nileSyncPhase) error {
		if err := check(phase); err != nil {
			return err
		}
		viewErr := p.exchange.attempt.view.CheckRevision(p.revision)
		if err := check(phase); err != nil {
			return err
		}
		if viewErr != nil {
			return nileReadError("recheck local revision for initial inventory", viewErr)
		}
		return nil
	}
	checked := func(phase nileSyncPhase) error {
		err := checkRevision(phase)
		if err == ErrNileStaticInventoryNotPending {
			// An independent API may have advanced the attempt already.
			// Do not revoke its plan or stop its stream in that case.
			forget()
		} else if err != nil {
			stop(phase)
		}
		return err
	}
	if err := checked(nileSyncWaiting); err != nil {
		return zero, err
	}
	message, err := wire.ReadValidatedClassifiedUntil(until)
	if err != nil {
		stop(nileSyncWaiting)
		return zero, err
	}
	if err := checked(nileSyncWaiting); err != nil {
		return zero, err
	}
	if message.KeepAlive != nil {
		return NileStaticInventoryResult{KeepAlive: *message.KeepAlive}, nil
	}
	body := message.UpperPayload
	if len(body) < 2 || len(body) > nileMaxInventoryBytes || body[0] != nileBlockChainInventory {
		stop(nileSyncWaiting)
		return zero, ErrNileStaticInventoryFrame
	}
	if err := p.exchange.initial.ReceiveInventory(source, body); err != nil {
		stop(nileSyncWaiting)
		return zero, err
	}
	if err := checked(nileSyncReady); err != nil {
		// The ready state was produced here but not handed off. Only that
		// exact, still-ready attempt may be withdrawn.
		return zero, err
	}
	forget()
	o.pendingFirstFetch = &nileStaticFetch{inventory: p}
	return NileStaticInventoryResult{Ready: true, Source: p.source, ViewRevision: p.revision}, nil
}

func (o *nileStaticTransportOwner) forgetInventory() {
	if p := o.pendingInventory; p != nil {
		o.pendingInventory = nil
		p.exchange.abandonInPhase(nileSyncWaiting)
	}
}
