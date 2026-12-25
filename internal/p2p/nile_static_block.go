package p2p

import (
	"errors"
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

var (
	ErrNileStaticBlockNotPending = errors.New("nile static transport: no pending block from the dedicated first fetch")
	ErrNileStaticBlockFrame      = errors.New("nile static transport: expected a complete BLOCK or a validated transport Ping/Pong")
)

// NileStaticBlockResult is diagnostic only. A KeepAlive (Kind nonzero) is
// separate from block progress. Ready permits the existing one-time
// TakeFetchedBlocks; it is not execution, canonical acceptance or finality.
type NileStaticBlockResult struct {
	KeepAlive          nilewire.ValidatedKeepAlive
	Source             NileSyncSource
	ViewRevision       uint64
	BatchNumber        int
	Requested          int
	Received           int
	BufferedBytes      int
	DeferredIDs        int
	InventoryRemaining int64
	Duplicate          bool // already buffered or a verified late ID from this series
	Ready              bool
}

// ReadInitialBlockUntil reads at most one frame for a successfully sent
// dedicated batch, including a continuation. It never writes a reply or
// removes a complete batch. Use the holder and exchange serially; the local
// clock is only a time observation.
// Standalone progress between calls invalidates the dedicated reader's
// ownership but is not rolled back.
func (t *NileStaticTransport) ReadInitialBlockUntil(source NileSyncSource, until time.Time) (NileStaticBlockResult, error) {
	var zero NileStaticBlockResult
	wire, err := t.boundWire(source)
	if err != nil {
		return zero, err
	}
	o := t.owner
	if wire.Stage() == nilewire.OutboundStopped {
		o.forgetFirstFetch()
		return zero, wire.StopLocally()
	}
	p := o.sentFetch
	if p == nil || p.inventory.source != source || p.reading || p.writing {
		return zero, ErrNileStaticBlockNotPending
	}
	if p.handoffTicket() != nil {
		// Backpressure: do not consume a frame or detach a valid receipt.
		return zero, ErrNileStaticBlockNotPending
	}
	if until.IsZero() {
		return zero, nilewire.ErrOutboundReadDeadlineRequired
	}
	b := p.inventory
	if b.deadline.Before(until) {
		until = b.deadline
	}
	p.reading = true
	defer func() { p.reading = false }()
	forget := func() {
		if o.sentFetch == p {
			o.sentFetch = nil
		}
	}
	fail := func(err error) (NileStaticBlockResult, error) {
		if err == ErrNileStaticBlockNotPending && p.handoffTicket() != nil {
			return zero, err
		}
		forget()
		if err != ErrNileStaticBlockNotPending {
			p.abandonOwnedBlocks()
			wire.StopLocally() // do not override a wire error or write a notice
		}
		return zero, err
	}
	check := func(phase nileSyncPhase) error {
		now := b.exchange.initial.now()
		if o.wire != wire || o.source != source {
			return ErrNileStaticTransportWrongSource
		}
		if wire.Stage() == nilewire.OutboundStopped {
			return wire.StopLocally()
		}
		if o.sentFetch != p || !p.ownsBlockPhase(phase, false) {
			return ErrNileStaticBlockNotPending
		}
		if !now.Before(until) {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	checked := func(phase nileSyncPhase) error {
		if err := check(phase); err != nil {
			return err
		}
		viewErr := b.exchange.attempt.view.CheckRevision(b.revision)
		if err := check(phase); err != nil {
			return err
		}
		if viewErr != nil {
			return nileReadError("recheck local revision for fetched block", viewErr)
		}
		return nil
	}
	if p.received == p.requested {
		// A finished read never consumes the successor frame. Keep an
		// unclaimed complete batch subject to the original view and limit.
		if err := checked(nileSyncBlocksReady); err != nil {
			return fail(err)
		}
		return zero, ErrNileStaticBlockNotPending
	}
	if err := checked(nileSyncFetching); err != nil {
		return fail(err)
	}
	message, err := wire.ReadValidatedClassifiedUntil(until)
	if err != nil {
		return fail(err)
	}
	if err := checked(nileSyncFetching); err != nil {
		return fail(err)
	}
	if message.KeepAlive != nil {
		return NileStaticBlockResult{KeepAlive: *message.KeepAlive}, nil
	}
	body := message.UpperPayload
	if len(body) < 2 || body[0] != nileBlockMessage {
		return fail(ErrNileStaticBlockFrame)
	}
	initial := b.exchange.initial
	err = initial.ReceiveBlock(source, body)
	duplicate := false
	if err != nil {
		var rejection *NileInitialSyncError
		duplicate = errors.As(err, &rejection) &&
			(rejection.Reason == NileFetchDuplicate || rejection.Reason == NileFetchLateBlock)
		if !duplicate {
			if errors.As(err, &rejection) && rejection.Reason == NileSyncNoRequest {
				return fail(ErrNileStaticBlockNotPending)
			}
			return fail(err)
		}
	}
	if !duplicate && !p.noteAcceptedBlock() {
		// The check/commit did not belong to the same still-owned first
		// batch. Never withdraw progress belonging to another consumer.
		if o.wire != wire || o.source != source {
			return fail(ErrNileStaticTransportWrongSource)
		}
		if wire.Stage() == nilewire.OutboundStopped {
			return fail(wire.StopLocally())
		}
		return fail(ErrNileStaticBlockNotPending)
	}
	phase := nileSyncFetching
	if p.received == p.requested {
		phase = nileSyncBlocksReady
	}
	if err := checked(phase); err != nil {
		return fail(err)
	}
	progress, err := initial.FetchProgress(source)
	if err != nil {
		return fail(err)
	}
	if err := check(phase); err != nil {
		return fail(err)
	}
	return NileStaticBlockResult{
		Source: source, ViewRevision: b.revision, BatchNumber: p.number,
		Requested: progress.Requested, Received: progress.Received, BufferedBytes: progress.BufferedBytes,
		DeferredIDs: p.deferred, InventoryRemaining: p.remaining,
		Duplicate: duplicate, Ready: phase == nileSyncBlocksReady,
	}, nil
}

func (p *nileStaticFetch) noteAcceptedBlock() bool {
	x := p.inventory.exchange
	x.initial.mu.Lock()
	defer x.initial.mu.Unlock()
	a := x.initial.active
	want := nileSyncFetching
	if p.received+1 == p.requested {
		want = nileSyncBlocksReady
	}
	if a != x.attempt || a.series != p.series || a.fetch != p.batch || a.phase != want || p.batch.received != p.received+1 {
		return false
	}
	p.received++
	return true
}

// The exact batch and dedicated count must both match. The core count can
// only increase before handoff, so a standalone ReceiveBlock cannot be
// mistaken for dedicated progress. TakeFetchedBlocks changes phase and
// detaches the batch; an already-issued receipt is out of reach here.
func (p *nileStaticFetch) ownsBlockPhase(phase nileSyncPhase, abandon bool) bool {
	x := p.inventory.exchange
	x.initial.mu.Lock()
	defer x.initial.mu.Unlock()
	a := x.initial.active
	owns := a == x.attempt && a.series == p.series && a.phase == phase && a.fetch == p.batch && p.batch.received == p.received
	if owns && abandon {
		x.initial.active = nil
	}
	return owns
}

func (p *nileStaticFetch) abandonOwnedBlocks() {
	if !p.ownsBlockPhase(nileSyncFetching, true) {
		p.ownsBlockPhase(nileSyncBlocksReady, true)
	}
}
