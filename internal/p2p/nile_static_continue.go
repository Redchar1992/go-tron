package p2p

import (
	"errors"
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

var ErrNileStaticContinuationNotPending = errors.New("nile static transport: no handed-off dedicated batch awaiting continuation")

// WriteNextFetchUntil signals capacity for the next candidate batch using
// the original TakeFetchedBlocks receipt. It writes at most one request
// from the checked suffix, using the existing budgets and earlier deadline.
// It does not accept blocks as canonical, read a frame, or start a loop.
// Use the holder and its initial exchange serially.
func (t *NileStaticTransport) WriteNextFetchUntil(source NileSyncSource, receipt NileFetchReceipt, until time.Time) (NileStaticFetchResult, error) {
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
	p := o.sentFetch
	if wire.Stage() != nilewire.OutboundPayloads || p == nil || p.inventory.source != source || p.reading || p.writing {
		return zero, ErrNileStaticContinuationNotPending
	}
	pending := p.handoffTicket()
	if pending == nil {
		return zero, ErrNileStaticContinuationNotPending
	}
	if receipt.ticket != pending {
		return zero, nileSyncReject(NileFetchBadReceipt, NileIgnoreSyncMessage, "receipt does not belong to the pending dedicated batch")
	}
	if until.IsZero() {
		return zero, nilewire.ErrOutboundWriteDeadlineRequired
	}

	b := p.inventory
	if b.deadline.Before(until) {
		until = b.deadline
	}
	p.writing = true
	defer func() { p.writing = false }()
	// Until ContinueFetch succeeds the previous receipt (already handed to
	// the caller) is not ours to retire. After success only the exact new,
	// still-unstarted batch is ours to drop on an uncertain write.
	var next *nileStaticFetch
	forget := func() {
		if o.sentFetch == p {
			o.sentFetch = nil
		}
	}
	fail := func(err error) (NileStaticFetchResult, error) {
		forget()
		if err != ErrNileStaticContinuationNotPending {
			if next != nil {
				next.abandonOwnedBlocks()
			}
			wire.StopLocally() // no notice, preserve the first wire cause
		}
		return zero, err
	}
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
		now := b.exchange.initial.now()
		if err := checkWire(); err != nil {
			return err
		}
		eligible := false
		if next == nil {
			eligible = p.handoffTicket() == pending
		} else if next.batch != nil {
			eligible = next.ownsBlockPhase(nileSyncFetching, false)
		}
		if o.sentFetch != p || !eligible {
			return ErrNileStaticContinuationNotPending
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
		viewErr := b.exchange.attempt.view.CheckRevision(b.revision)
		if err := check(); err != nil {
			return err
		}
		if viewErr != nil {
			return nileReadError("recheck local revision for next fetch", viewErr)
		}
		return nil
	}
	if err := checked(); err != nil {
		return fail(err)
	}
	request, err := b.exchange.initial.ContinueFetch(source, receipt)
	if err != nil {
		if wireErr := checkWire(); wireErr != nil {
			return fail(wireErr)
		}
		var rejection *NileInitialSyncError
		if errors.As(err, &rejection) {
			switch rejection.Reason {
			case NileFetchBadReceipt:
				return zero, err
			case NileFetchInventoryExhausted, NileSyncNoRequest, NileSyncWrongSource:
				forget()
				return zero, err
			}
		}
		return fail(err)
	}
	next = &nileStaticFetch{inventory: b}
	next.captureBatch(p.number+1, p.series, p.handedThrough)
	if err := checked(); err != nil {
		return fail(err)
	}
	if err := wire.WriteUpperPayloadUntil(request.Message, until); err != nil {
		return fail(err)
	}
	if err := checked(); err != nil {
		// The preceding call may have written a complete frame. Never replay.
		return fail(err)
	}
	o.sentFetch = next
	return NileStaticFetchResult{
		Source: request.Source, ViewRevision: request.ViewRevision, Deadline: request.Deadline,
		BatchNumber: request.BatchNumber, Requested: request.Requested, DeferredIDs: request.DeferredIDs,
		InventoryRemaining: request.InventoryRemaining,
	}, nil
}

// TakeFetchedBlocks is still the only handoff. Check the exact private
// ticket, ordinal and cumulative offset without consulting caller-owned
// block bytes. An independent continuation cannot return to this state.
func (p *nileStaticFetch) handoffTicket() *nileFetchTicket {
	x := p.inventory.exchange
	x.initial.mu.Lock()
	defer x.initial.mu.Unlock()
	a := x.initial.active
	if a == x.attempt && a.phase == nileSyncAwaitingConsumer && a.fetch == nil &&
		a.series == p.series && p.series.handed == p.handedThrough &&
		p.received == p.requested && p.series.pending != nil &&
		p.series.pending.number == p.number {
		return p.series.pending
	}
	return nil
}
