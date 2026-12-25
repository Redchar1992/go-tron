package p2p

import (
	"errors"
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

var ErrNileStaticFetchNotPending = errors.New("nile static transport: no pending first fetch from a dedicated inventory read")

// NileStaticFetchResult is a value snapshot of the successfully written
// request, not a receipt of blocks. Deadline is the original attempt limit;
// the caller can make the write budget shorter without changing that limit.
type NileStaticFetchResult struct {
	Source             NileSyncSource
	ViewRevision       uint64
	Deadline           time.Time
	BatchNumber        int
	Requested          int
	DeferredIDs        int
	InventoryRemaining int64
}

type nileStaticFetch struct {
	inventory     *nileStaticInventory
	batch         *nileFetchBatch // exact identity; TakeFetchedBlocks detaches its slots
	series        *nileFetchSeries
	handedThrough int // cumulative count expected when this exact batch is handed off
	number        int
	requested     int
	deferred      int
	remaining     int64
	writing       bool
	reading       bool
	received      int // increments only after a checked block accepted by the dedicated reader
}

// WriteInitialFetchUntil claims and sends the first batched request for the
// exact attempt whose dedicated inventory read succeeded. It accepts only
// local budgets, not block IDs or a caller-built request. It does not read
// blocks, send later batches, or gate the generic and standalone APIs.
// The holder and exchange must be used serially.
func (t *NileStaticTransport) WriteInitialFetchUntil(source NileSyncSource, limits NileFetchLimits, until time.Time) (NileStaticFetchResult, error) {
	var zero NileStaticFetchResult
	wire, err := t.boundWire(source)
	if err != nil {
		return zero, err
	}
	o := t.owner
	if wire.Stage() == nilewire.OutboundStopped {
		o.forgetFirstFetch()
		return zero, wire.StopLocally()
	}
	p := o.pendingFirstFetch
	if wire.Stage() != nilewire.OutboundPayloads || p == nil || p.inventory.source != source || p.writing {
		return zero, ErrNileStaticFetchNotPending
	}
	if until.IsZero() {
		return zero, nilewire.ErrOutboundWriteDeadlineRequired
	}
	binding := p.inventory
	if binding.deadline.Before(until) {
		until = binding.deadline
	}
	p.writing = true
	defer func() {
		if o.pendingFirstFetch == p {
			o.pendingFirstFetch = nil
		}
		p.writing = false
	}()

	checkWire := func() error {
		if o.wire != wire || o.source != source {
			return ErrNileStaticTransportWrongSource
		}
		if wire.Stage() == nilewire.OutboundStopped {
			return wire.StopLocally()
		}
		return nil
	}
	check := func() error {
		now := binding.exchange.initial.now()
		if err := checkWire(); err != nil {
			return err
		}
		if o.pendingFirstFetch != p || !p.ownsUnstartedPhase(false) {
			return ErrNileStaticFetchNotPending
		}
		if !now.Before(until) {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	checked := func() error {
		if err := check(); err != nil {
			return err
		}
		viewErr := binding.exchange.attempt.view.CheckRevision(binding.revision)
		if err := check(); err != nil {
			return err
		}
		if viewErr != nil {
			return nileReadError("recheck local revision for first fetch", viewErr)
		}
		return nil
	}
	fail := func(err error) (NileStaticFetchResult, error) {
		if err != ErrNileStaticFetchNotPending {
			p.ownsUnstartedPhase(true)
			wire.StopLocally() // retain a prior wire error and never retry
		}
		return zero, err
	}
	if err := checked(); err != nil {
		return fail(err)
	}
	request, err := binding.exchange.initial.BeginBatchedFetch(source, limits)
	if err != nil {
		if wireErr := checkWire(); wireErr != nil {
			return fail(wireErr)
		}
		var rejection *NileInitialSyncError
		if errors.As(err, &rejection) && (rejection.Reason == NileSyncNoRequest || rejection.Reason == NileSyncWrongSource) {
			// An independent caller may have consumed the plan during
			// the claim's clock callback. Do not undo its work.
			return zero, err
		}
		return fail(err)
	}
	p.captureBatch(1, nil, 0)
	if p.batch == nil {
		if err := checkWire(); err != nil {
			return fail(err)
		}
		// BeginBatchedFetch returned, but its first batch no longer
		// belongs to this send (e.g. independently advanced).
		return zero, ErrNileStaticFetchNotPending
	}
	if err := checked(); err != nil {
		return fail(err)
	}
	if err := wire.WriteUpperPayloadUntil(request.Message, until); err != nil {
		return fail(err)
	}
	if err := checked(); err != nil {
		// A complete request may have gone out, but this operation did
		// not complete its handoff. Never replay on this binding.
		return fail(err)
	}
	o.sentFetch = p
	return NileStaticFetchResult{
		Source: request.Source, ViewRevision: request.ViewRevision, Deadline: request.Deadline,
		BatchNumber: request.BatchNumber, Requested: request.Requested, DeferredIDs: request.DeferredIDs,
		InventoryRemaining: request.InventoryRemaining,
	}, nil
}

func (p *nileStaticFetch) captureBatch(number int, series *nileFetchSeries, preceding int) {
	x := p.inventory.exchange
	x.initial.mu.Lock()
	defer x.initial.mu.Unlock()
	if a := x.initial.active; a == x.attempt && a.phase == nileSyncFetching &&
		a.series != nil && (series == nil || series == a.series) && a.series.handed == preceding &&
		a.fetch != nil && a.fetch.number == number && a.fetch.received == 0 {
		p.batch, p.series = a.fetch, a.series
		p.number, p.requested = number, len(a.fetch.slots)
		p.deferred, p.remaining = a.fetch.deferred, a.fetch.remaining
		p.handedThrough = preceding + p.requested
	}
}

// ownsUnstartedPhase compares exact attempt and batch identity. A standalone
// consumer advancing a fetching phase is not subject to this send's cleanup.
func (p *nileStaticFetch) ownsUnstartedPhase(abandon bool) bool {
	x := p.inventory.exchange
	x.initial.mu.Lock()
	defer x.initial.mu.Unlock()
	a := x.initial.active
	if a != x.attempt {
		return false
	}
	owns := p.batch == nil && a.phase == nileSyncReady ||
		p.batch != nil && a.phase == nileSyncFetching && a.fetch == p.batch && p.batch.received == 0
	if owns && abandon {
		x.initial.active = nil
	}
	return owns
}

func (o *nileStaticTransportOwner) forgetFirstFetch() {
	if p := o.pendingFirstFetch; p != nil {
		o.pendingFirstFetch = nil
		p.ownsUnstartedPhase(true)
	}
	if p := o.sentFetch; p != nil {
		o.sentFetch = nil
		p.abandonOwnedBlocks()
	}
}
