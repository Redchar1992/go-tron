package p2p

import (
	"errors"
	"os"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

var ErrNileStaticSummaryNotPending = errors.New("nile static transport: no pending initial summary for this binding")

type nileStaticSummary struct {
	exchange *nileStaticPeerHello // the specific initial sync instance and attempt
	source   NileSyncSource
	revision uint64
	deadline time.Time
	message  []byte
	writing  bool
}

// WriteInitialSummaryUntil sends the private copy of the first summary from
// ReadPeerApplicationHelloUntil, once, on the same admitted binding. The
// caller must serialize use of the holder and exchange. Success leaves the
// attempt waiting for inventory; this method neither reads nor handles it.
// A failed post-write handoff does not mean the summary was not sent.
// Generic read/write and the standalone initial API are not gated here.
func (t *NileStaticTransport) WriteInitialSummaryUntil(source NileSyncSource, until time.Time) error {
	wire, err := t.boundWire(source)
	if err != nil {
		return err
	}
	o := t.owner
	if wire.Stage() == nilewire.OutboundStopped {
		o.forgetSummary()
		return wire.StopLocally()
	}
	p := o.pendingSummary
	if wire.Stage() != nilewire.OutboundPayloads || p == nil || p.source != source || p.writing {
		return ErrNileStaticSummaryNotPending
	}
	if until.IsZero() {
		return nilewire.ErrOutboundWriteDeadlineRequired
	}
	if p.deadline.Before(until) {
		until = p.deadline
	}
	p.writing = true
	defer func() {
		if o.pendingSummary == p {
			o.pendingSummary = nil
		}
	}()

	check := func() error {
		now := p.exchange.initial.now()
		if t.owner != o || o.wire != wire || o.source != source {
			return ErrNileStaticTransportWrongSource
		}
		if wire.Stage() == nilewire.OutboundStopped {
			return wire.StopLocally()
		}
		if o.pendingSummary != p || !p.exchange.inPhase(nileSyncWaiting) {
			return ErrNileStaticSummaryNotPending
		}
		if !now.Before(until) {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	fail := func(err error) error {
		if err != ErrNileStaticSummaryNotPending {
			p.exchange.abandonInPhase(nileSyncWaiting)
			wire.StopLocally() // retain the original wire error, if any
		}
		return err
	}
	if err := check(); err != nil {
		return fail(err)
	}
	viewErr := p.exchange.attempt.view.CheckRevision(p.revision)
	if err := check(); err != nil {
		return fail(err)
	}
	if viewErr != nil {
		return fail(nileReadError("recheck local revision before writing initial summary", viewErr))
	}
	if err := wire.WriteUpperPayloadUntil(p.message, until); err != nil {
		return fail(err)
	}
	if err := checkStaticSentRevision(check, p.exchange.attempt.view, p.revision, "recheck local revision after writing initial summary"); err != nil {
		// The frame was written, but the next stage was not committed.
		return fail(err)
	}
	o.pendingInventory = &nileStaticInventory{
		exchange: p.exchange, source: p.source, revision: p.revision, deadline: p.deadline,
	}
	return nil
}

func (o *nileStaticTransportOwner) forgetSummary() {
	if p := o.pendingSummary; p != nil {
		o.pendingSummary = nil
		p.exchange.abandonInPhase(nileSyncWaiting)
	}
}
