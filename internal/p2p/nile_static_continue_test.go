package p2p_test

import (
	"bytes"
	"io"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func p74Fixture(t *testing.T, src p2p.NileSyncSource, h *nileInitialFixture, version byte, full bool) *p69Fixture {
	t.Helper()
	points := []nileWirePoint{{number: 1, hash: h.ids[1][:]}, {number: 2, hash: h.ids[2][:]}, {number: 3, hash: h.ids[3][:]}}
	var remaining int64
	if full {
		remaining = 1
		for n := int64(4); n <= 2001; n++ {
			id := syntheticNileID(n)
			points = append(points, nileWirePoint{number: n, hash: id[:]})
		}
	}
	bs := nileFetchFixtureBlocks(t)
	b2, b3 := nileFetchWireBlock(t, bs[2]), nileFetchWireBlock(t, bs[3])
	return p70Fixture(t, src, h, version, p68Wrap(version, nileInventoryBytes(points, remaining), b2, b2, b3, []byte{0x22, 0xc0}))
}

func p74Start(t *testing.T, owner *p2p.NileStaticTransport, f *p69Fixture, initial *p2p.NileInitialSync, until time.Time) p2p.NileStaticFetchResult {
	t.Helper()
	return p72Send(t, owner, f, initial, p2p.NileSyncPolicy{MaxHeight: 2002, Timeout: 45 * time.Second},
		p2p.NileFetchLimits{MaxBlocks: 1, MaxBlockBytes: 1024, MaxBatchBytes: 1024}, until, 0)
}

func p74Ready(t *testing.T, owner *p2p.NileStaticTransport, src p2p.NileSyncSource, until time.Time) {
	t.Helper()
	r, err := owner.ReadInitialBlockUntil(src, until)
	if err != nil || !r.Ready || r.Received != 1 || r.Requested != 1 || r.Duplicate {
		t.Fatalf("expected ready candidate: %+v %v", r, err)
	}
}

func p74Take(t *testing.T, initial *p2p.NileInitialSync, src p2p.NileSyncSource, number int, id [32]byte) *p2p.NileFetchedBatch {
	t.Helper()
	b, err := initial.TakeFetchedBlocks(src)
	if err != nil || b == nil || b.BatchNumber != number || b.Receipt == (p2p.NileFetchReceipt{}) ||
		b.Source != src || len(b.Blocks) != 1 || b.Blocks[0].ID != id {
		t.Fatalf("batch %d handoff: %+v %v", number, b, err)
	}
	if again, err := initial.TakeFetchedBlocks(src); again != nil || err == nil {
		t.Fatalf("batch %d handed off twice", number)
	}
	return b
}

func p74Decode(t *testing.T, version byte, framed []byte, id [32]byte) int {
	t.Helper()
	p, rest := p67Frame(t, framed)
	decoded := p69Payload(t, version, p)
	if len(rest) != 0 || !slices.Equal(decodeNileFetchRequest(t, decoded), [][32]byte{id}) {
		t.Fatal("request was not exactly the next full-ID prefix")
	}
	return len(decoded)
}

func TestNileStaticContinuationUsesExactReceiptAndPrivateSuffix(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		full    bool
	}{
		{"v0_short_page_exhaustion", 0, false},
		{"v1_full_page_remaining", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			h := newNileInitialFixture(t)
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			f := p74Fixture(t, src, h, tc.version, tc.full)
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			first := p74Start(t, owner, f, initial, until)
			raw := f.stream.out.Bytes()
			for _, tag := range []byte{0xfd, 0x20, 0x08} {
				p, rest := p67Frame(t, raw)
				if tag != 0xfd {
					p = p69Payload(t, tc.version, p)
				}
				if p[0] != tag {
					t.Fatalf("expected tag %02x, got %02x", tag, p[0])
				}
				raw = rest
			}
			firstBytes, firstUpper := len(raw), p74Decode(t, tc.version, raw, h.ids[2])
			remaining, deferred := int64(0), 1
			if tc.full {
				remaining, deferred = 1, 1999
			}
			if first.Requested != 1 || first.BatchNumber != 1 || first.InventoryRemaining != remaining || first.DeferredIDs != deferred {
				t.Fatalf("first diagnostics: %+v", first)
			}

			trace, offset := slices.Clone(f.stream.events), f.stream.out.Len()
			got, err := alias.WriteNextFetchUntil(src, p2p.NileFetchReceipt{}, until)
			p71Zero(t, got, err, p2p.ErrNileStaticContinuationNotPending)
			if !slices.Equal(trace, f.stream.events) {
				t.Fatal("first batch not ready but continuation touched the stream")
			}
			p74Ready(t, owner, src, until)
			trace = slices.Clone(f.stream.events)
			got, err = owner.WriteNextFetchUntil(src, p2p.NileFetchReceipt{}, until)
			p71Zero(t, got, err, p2p.ErrNileStaticContinuationNotPending)
			if !slices.Equal(trace, f.stream.events) {
				t.Fatal("unclaimed first batch opened next send")
			}

			b1 := p74Take(t, initial, src, 1, h.ids[2])
			receipt := b1.Receipt
			// The released values may be freely modified; neither the
			// next request nor its parent comes from them.
			b1.Anchor.ID[31] ^= 1
			b1.Blocks[0].ID[31] ^= 1
			b1.Blocks[0].Number = 999
			clear(b1.Blocks[0].Payload)
			b1.DeferredIDs, b1.InventoryRemaining = 0, 99

			other := p2p.NewNileStaticTransport()
			foreign := p2p.NewNileInitialSync(func() time.Time { return base })
			foreignFlow := p74Fixture(t, src, h, tc.version, false)
			p74Start(t, other, foreignFlow, foreign, until)
			p74Ready(t, other, src, until)
			otherReceipt := p74Take(t, foreign, src, 1, h.ids[2]).Receipt

			r, err := alias.ReadInitialBlockUntil(src, until)
			p72Zero(t, r, err, p2p.ErrNileStaticBlockNotPending)
			for _, wrong := range []p2p.NileFetchReceipt{{}, otherReceipt} {
				got, err = owner.WriteNextFetchUntil(src, wrong, until)
				if got != (p2p.NileStaticFetchResult{}) {
					t.Fatalf("wrong receipt wrote: %+v", got)
				}
				wantNileSyncError(t, err, p2p.NileFetchBadReceipt, p2p.NileIgnoreSyncMessage)
			}
			got, err = alias.WriteNextFetchUntil(p2p.NileSyncSource{Peer: "A", Connection: 100}, receipt, until)
			p71Zero(t, got, err, p2p.ErrNileStaticTransportWrongSource)
			got, err = alias.WriteNextFetchUntil(p2p.NileSyncSource{Peer: "B", Connection: 101}, receipt, until)
			p71Zero(t, got, err, p2p.ErrNileStaticTransportWrongSource)
			got, err = alias.WriteNextFetchUntil(src, receipt, time.Time{})
			p71Zero(t, got, err, nilewire.ErrOutboundWriteDeadlineRequired)
			if !slices.Equal(trace, f.stream.events) || f.stream.out.Len() != offset {
				t.Fatal("backpressure or invalid receipt performed I/O")
			}

			callerAt := until
			if tc.version == 1 {
				callerAt = base.Add(20 * time.Second)
			}
			bindDeadline := base.Add(45 * time.Second)
			writeDeadline := bindDeadline
			if callerAt.Before(writeDeadline) {
				writeDeadline = callerAt
			}
			count := len(f.stream.deadlines)
			got, err = alias.WriteNextFetchUntil(src, receipt, callerAt)
			if err != nil || got.Source != src || got.ViewRevision != first.ViewRevision || !got.Deadline.Equal(bindDeadline) ||
				got.BatchNumber != 2 || got.Requested != 1 || got.DeferredIDs != deferred-1 || got.InventoryRemaining != remaining {
				t.Fatalf("continuation: %+v %v", got, err)
			}
			upper := p74Decode(t, tc.version, f.stream.out.Bytes()[offset:], h.ids[3])
			secondBytes := f.stream.out.Len() - offset
			if !slices.Equal(f.stream.events[len(trace):], []string{"set", "write", "write", "clear"}) ||
				!slices.Equal(f.stream.deadlines[count:], []time.Time{writeDeadline, {}}) {
				t.Fatalf("continuation I/O: %v %v", f.stream.events[len(trace):], f.stream.deadlines[count:])
			}
			after, sent := slices.Clone(f.stream.events), bytes.Clone(f.stream.out.Bytes())
			got, err = alias.WriteNextFetchUntil(src, receipt, until)
			p71Zero(t, got, err, p2p.ErrNileStaticContinuationNotPending)
			if !slices.Equal(after, f.stream.events) {
				t.Fatal("duplicate receipt did I/O")
			}
			view, history := f.view.local, maps.Clone(f.view.history)
			r, err = owner.ReadInitialBlockUntil(src, until)
			if err != nil || !r.Duplicate || r.Ready || r.Received != 0 || r.BatchNumber != 2 || r.BufferedBytes != 0 {
				t.Fatalf("late prior block: %+v %v", r, err)
			}
			p74Ready(t, owner, src, until)
			b2 := p74Take(t, initial, src, 2, h.ids[3])
			if b2.Anchor != (p2p.NileChainPoint{Number: 2, ID: h.ids[2]}) || b2.Receipt == receipt ||
				b2.InventoryRemaining != remaining || b2.DeferredIDs != deferred-1 {
				t.Fatalf("mutated prior handoff affected continuity: %+v", b2)
			}
			after = slices.Clone(f.stream.events)
			got, err = owner.WriteNextFetchUntil(src, receipt, until)
			wantNileSyncError(t, err, p2p.NileFetchBadReceipt, p2p.NileIgnoreSyncMessage)
			if got != (p2p.NileStaticFetchResult{}) {
				t.Fatal("old receipt advanced second handoff")
			}
			r, err = owner.ReadInitialBlockUntil(src, until)
			p72Zero(t, r, err, p2p.ErrNileStaticBlockNotPending)
			if !tc.full {
				got, err = owner.WriteNextFetchUntil(src, b2.Receipt, until)
				wantNileSyncError(t, err, p2p.NileFetchInventoryExhausted, p2p.NileNeedCheckedInventory)
				if got != (p2p.NileStaticFetchResult{}) {
					t.Fatal("exhaustion invented another request")
				}
			}
			if !slices.Equal(after, f.stream.events) || !bytes.Equal(sent, f.stream.out.Bytes()) ||
				f.view.local != view || !maps.Equal(history, f.view.history) {
				t.Fatal("handoff, rejection or exhaustion did extra I/O or changed local chain")
			}
			m, err := owner.ReadClassifiedUntil(src, until)
			if err != nil || !bytes.Equal(m.UpperPayload, []byte{0x22, 0xc0}) {
				t.Fatalf("prefetched successor: %+v %v", m, err)
			}
			t.Logf("v%d requests_wire=%d,%d upper=%d,%d IDs=2,3 handoffs=1,2 remaining=%d deferred_after_second=%d", tc.version, firstBytes, secondBytes, firstUpper, upper, remaining, deferred-1)
		})
	}
}

func TestNileStaticContinuationPreservesIndependentAPI(t *testing.T) {
	for _, name := range []string{"independent_continue", "reject"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			h := newNileInitialFixture(t)
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			f := p74Fixture(t, src, h, 0, false)
			owner := p2p.NewNileStaticTransport()
			p74Start(t, owner, f, initial, until)
			p74Ready(t, owner, src, until)
			b := p74Take(t, initial, src, 1, h.ids[2])
			if name == "independent_continue" {
				q, err := initial.ContinueFetch(src, b.Receipt)
				if err != nil || q == nil || !slices.Equal(decodeNileFetchRequest(t, q.Message), [][32]byte{h.ids[3]}) {
					t.Fatalf("legacy continuation: %+v %v", q, err)
				}
			} else if err := initial.RejectFetchedBatch(src, b.Receipt); err != nil {
				t.Fatal(err)
			}
			trace := slices.Clone(f.stream.events)
			got, err := owner.WriteNextFetchUntil(src, b.Receipt, until)
			p71Zero(t, got, err, p2p.ErrNileStaticContinuationNotPending)
			if !slices.Equal(trace, f.stream.events) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
				t.Fatal("dedicated call affected legacy state")
			}
			if name == "independent_continue" {
				p, err := initial.FetchProgress(src)
				if err != nil || p.Requested != 1 || p.Received != 0 {
					t.Fatalf("legacy next attempt revoked: %+v %v", p, err)
				}
			}
		})
	}
}

func TestNileStaticContinuationFailuresCannotReplayAndNewBindingRecovers(t *testing.T) {
	for _, name := range []string{"short_write", "late_complete_write", "stale_preflight", "reselect_during_claim"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			now := base
			until := base.Add(time.Minute)
			h := newNileInitialFixture(t)
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			f := p74Fixture(t, src, h, 1, false)
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			p74Start(t, owner, f, initial, until)
			p74Ready(t, owner, src, until)
			b := p74Take(t, initial, src, 1, h.ids[2])
			fresh := p74Fixture(t, p2p.NileSyncSource{Peer: "B", Connection: 102}, h, 0, false)
			var replacementTrace []string
			var replacementReceipt p2p.NileFetchReceipt
			var want error
			sticky := nilewire.ErrOutboundStoppedLocally
			switch name {
			case "short_write":
				f.fault.armed, f.fault.cutAt, f.fault.bytes = true, 2, 1
				want, sticky = io.ErrShortWrite, io.ErrShortWrite
			case "late_complete_write":
				until = base.Add(20 * time.Second)
				checks := 0
				f.view.beforeCheck = func() {
					checks++
					if checks == 4 {
						now = until
					}
				}
				want = os.ErrDeadlineExceeded
			case "stale_preflight":
				f.view.current++
			case "reselect_during_claim":
				checks := 0
				f.view.beforeCheck = func() {
					checks++
					if checks != 2 {
						return
					}
					f.view.beforeCheck = nil
					if err := alias.StopLocally(src); err != sticky {
						t.Fatal(err)
					}
					p74Start(t, owner, fresh, initial, until)
					p74Ready(t, owner, fresh.src, until)
					replacementReceipt = p74Take(t, initial, fresh.src, 1, h.ids[2]).Receipt
					replacementTrace = slices.Clone(fresh.stream.events)
				}
				want = p2p.ErrNileStaticTransportWrongSource
			}
			trace, offset := slices.Clone(f.stream.events), f.stream.out.Len()
			got, err := alias.WriteNextFetchUntil(src, b.Receipt, until)
			if name == "stale_preflight" {
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				if got != (p2p.NileStaticFetchResult{}) {
					t.Fatal("stale send reported success")
				}
			} else {
				p71Zero(t, got, err, want)
			}
			written := f.stream.out.Bytes()[offset:]
			switch name {
			case "short_write":
				if len(written) != 2 || int(written[0]) <= len(written)-1 ||
					!slices.Equal(f.stream.events[len(trace):], []string{"set", "write", "write"}) {
					t.Fatalf("partial frame: %x, %v", written, f.stream.events[len(trace):])
				}
			case "late_complete_write":
				p74Decode(t, 1, written, h.ids[3])
			default:
				if len(written) != 0 || !slices.Equal(trace, f.stream.events) {
					t.Fatal("failed preflight wrote to old flow")
				}
			}
			trace = slices.Clone(f.stream.events)
			if name != "reselect_during_claim" {
				got, err = owner.WriteNextFetchUntil(src, b.Receipt, until)
				p71Zero(t, got, err, sticky)
				r, err := owner.ReadInitialBlockUntil(src, until)
				p72Zero(t, r, err, sticky)
				if p, err := initial.FetchProgress(src); name == "stale_preflight" {
					if err != nil || !p.AwaitingConsumer {
						t.Fatalf("invalidated already handed legacy batch: %+v %v", p, err)
					}
				} else if err == nil {
					t.Fatalf("uncertain write retained active receive: %+v", p)
				}
				if !slices.Equal(trace, f.stream.events) {
					t.Fatal("failed write replayed")
				}
				until = now.Add(time.Minute)
				p74Start(t, owner, fresh, initial, until)
				p74Ready(t, owner, fresh.src, until)
				replacementReceipt = p74Take(t, initial, fresh.src, 1, h.ids[2]).Receipt
				replacementTrace = slices.Clone(fresh.stream.events)
			}
			if replacementTrace == nil || !slices.Equal(replacementTrace, fresh.stream.events) {
				t.Fatal("old operation touched replacement")
			}
			got, err = alias.WriteNextFetchUntil(src, b.Receipt, until)
			p71Zero(t, got, err, p2p.ErrNileStaticTransportWrongSource)
			if got, err = owner.WriteNextFetchUntil(fresh.src, replacementReceipt, until); err != nil || got.BatchNumber != 2 {
				t.Fatalf("fresh continuation: %+v %v", got, err)
			}
			t.Logf("%s old_write_bytes=%d replacement_batch=%d", name, len(written), got.BatchNumber)
		})
	}
}
