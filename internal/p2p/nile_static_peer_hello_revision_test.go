package p2p_test

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type p78Stream struct {
	p68Stream
	afterRead func()
}

func (s *p78Stream) Read(p []byte) (int, error) {
	n, err := s.p68Stream.Read(p)
	if update := s.afterRead; update != nil {
		s.afterRead = nil
		update() // only the fixture view changes, never the holder
	}
	return n, err
}

type p78Flow struct {
	src  p2p.NileSyncSource
	f    *staticTransportFixture
	s    *p78Stream
	view *localHelloViewFixture
	app  []byte
}

func p78Start(t *testing.T, owner *p2p.NileStaticTransport, initial *p2p.NileInitialSync, src p2p.NileSyncSource,
	version byte, chunk int, until time.Time, queue func([]byte) [][]byte) p78Flow {
	t.Helper()
	h := newNileInitialFixture(t)
	view := newLocalHelloView(h.ids, 0, 1, 2)
	id := [64]byte{2}
	app := p68App(h.ids, id[:], 201910292)
	f := p67Fixture(t, version, p68Wrap(version, queue(app)...))
	s := &p78Stream{p68Stream: p68Stream{staticTransportMemory: f.stream, chunk: chunk}}
	if err := owner.Bind(src, s, f.cfg, f.local, id[:], func(h nilewire.TransportHello) (bool, error) {
		f.gates++
		s.events = append(s.events, "gate")
		return h.From.NodeID == id && bytes.Equal(s.out.Bytes(), f.hello), nil
	}, until); err != nil {
		t.Fatal(err)
	}
	p68Send(t, owner, src, f, initial, view, p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}, until)
	return p78Flow{src, f, s, view, app}
}

func p78HealthyFrames(app []byte) [][]byte {
	return [][]byte{{0xff, 8, 1}, {0xfe, 8, 2}, app, {0x22, 0xc0}}
}

func p78Healthy(t *testing.T, owner *p2p.NileStaticTransport, f p78Flow, until time.Time) {
	t.Helper()
	s := f.s
	before, start := bytes.Clone(s.out.Bytes()), len(s.events)
	for i, tag := range []nilewire.TransportControlKind{nilewire.TransportPing, nilewire.TransportPong} {
		r, err := owner.ReadPeerApplicationHelloUntil(f.src, until)
		if err != nil || r.Summary != nil || r.KeepAlive == nil || r.KeepAlive.Kind != tag ||
			r.KeepAlive.TimestampMillis != int64(i+1) {
			t.Fatalf("healthy control: %+v %v", r, err)
		}
	}
	r, err := owner.ReadPeerApplicationHelloUntil(f.src, until)
	if err != nil || r.KeepAlive != nil || r.Summary == nil || r.Summary.Source != f.src ||
		r.Summary.ViewRevision != f.view.local.Revision ||
		!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{f.view.local.Solid, f.view.local.Head}) {
		t.Fatalf("paired summary: %+v %v", r, err)
	}
	trace := slices.Clone(s.events)
	r, err = owner.ReadPeerApplicationHelloUntil(f.src, until)
	p68Zero(t, r, err, p2p.ErrNileStaticPeerHelloNotPending)
	if !slices.Equal(trace, s.events) || !bytes.Equal(before, s.out.Bytes()) {
		t.Fatal("healthy ingress or duplicate wrote or consumed another frame")
	}
	next, err := owner.ReadClassifiedUntil(f.src, until)
	if err != nil || !bytes.Equal(next.UpperPayload, []byte{0x22, 0xc0}) {
		t.Fatalf("successor frame after application HELLO: %+v %v", next, err)
	}
	t.Logf("generation=%d healthy controls=2 summaries=1 extra_writes=0 ingress_events=%d", f.src.Connection, len(trace)-start)
}

func TestNileStaticPeerHelloRevisionFenceAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		chunk   int
	}{
		{"prefetched_stale", 0, 0},
		{"segmented_change", 1, 1},
		{"deadline_in_precheck", 1, 1},
		{"deadline_in_postcheck", 0, 0},
		{"read_error_before_postcheck", 1, 1},
		{"view_read_error", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			now := base
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			callUntil := base.Add(20 * time.Second)
			f := p78Start(t, owner, initial, src, tc.version, tc.chunk, base.Add(time.Minute), p78HealthyFrames)
			s := f.s
			sticky := error(nilewire.ErrOutboundStoppedLocally)
			before := slices.Clone(s.events)
			first, err := alias.ReadPeerApplicationHelloUntil(src, time.Time{})
			p68Zero(t, first, err, nilewire.ErrOutboundReadDeadlineRequired)
			first, err = owner.ReadPeerApplicationHelloUntil(p2p.NileSyncSource{Peer: "A", Connection: 100}, callUntil)
			p68Zero(t, first, err, p2p.ErrNileStaticTransportWrongSource)
			if !slices.Equal(before, s.events) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
				t.Fatal("invalid call consumed the pending attempt")
			}
			checks := 0
			viewFailure := errors.New("test: local revision provider could not read")
			switch tc.name {
			case "prefetched_stale":
				f.view.current++
			case "segmented_change":
				s.afterRead = func() { f.view.current++ }
			case "deadline_in_precheck", "deadline_in_postcheck":
				f.view.beforeCheck = func() {
					checks++
					if (tc.name == "deadline_in_precheck" && checks == 1) ||
						(tc.name == "deadline_in_postcheck" && checks == 2) {
						now = callUntil
						f.view.current++ // expiry still wins over this local view result
					}
				}
			case "read_error_before_postcheck":
				s.fault = errors.New("test: segmented transport read broken")
				s.afterRead = func() { f.view.current++ }
				sticky = s.fault
			case "view_read_error":
				f.view.revisionErr = viewFailure
			}
			written, readIndex := bytes.Clone(s.out.Bytes()), len(f.view.reads)
			r, err := alias.ReadPeerApplicationHelloUntil(src, callUntil)
			if r != (p2p.NileStaticPeerHelloResult{}) {
				t.Fatalf("invalid ingress escaped: %+v %v", r, err)
			}
			switch tc.name {
			case "prefetched_stale", "segmented_change":
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			case "deadline_in_precheck", "deadline_in_postcheck":
				p68Zero(t, r, err, os.ErrDeadlineExceeded)
			case "read_error_before_postcheck":
				p68Zero(t, r, err, sticky)
				if len(f.view.reads)-readIndex != 1 {
					t.Fatal("read failure ran a post-read view gate")
				}
			case "view_read_error":
				wantNileViewError(t, err, p2p.NileLocalReadFailed, p2p.NileInspectLocalView)
				if !errors.Is(err, viewFailure) {
					t.Fatalf("view first cause lost: %v", err)
				}
			}
			delta := s.events[len(before):]
			switch tc.name {
			case "prefetched_stale", "deadline_in_precheck", "view_read_error":
				if len(delta) != 0 {
					t.Fatalf("failed preflight touched wire: %v", delta)
				}
			case "segmented_change":
				want := []string{"set", "read", "read", "read", "read", "read", "read", "clear"}
				if !slices.Equal(delta, want) {
					t.Fatalf("segmented failed frame: %v", delta)
				}
			case "deadline_in_postcheck":
				if !slices.Equal(delta, []string{"set", "clear"}) {
					t.Fatalf("prefetched expired frame: %v", delta)
				}
			case "read_error_before_postcheck":
				if !slices.Equal(delta, []string{"set", "read"}) {
					t.Fatalf("reader failure path: %v", delta)
				}
			}
			retired := slices.Clone(s.events)
			r, err = owner.ReadPeerApplicationHelloUntil(src, callUntil)
			p68Zero(t, r, err, sticky)
			if owner.Snapshot().Stage != nilewire.OutboundStopped || !slices.Equal(retired, s.events) ||
				!bytes.Equal(written, s.out.Bytes()) {
				t.Fatal("retired path retried, read or wrote")
			}
			req, err := initial.ReceivePeerHello(src, f.app)
			if req != nil || err == nil {
				t.Fatal("retired exact attempt still publishes a summary")
			}
			t.Logf("generation=101 %s events=%v sticky=%v", tc.name, delta, sticky)
			next := p78Start(t, owner, initial, p2p.NileSyncSource{Peer: "A", Connection: 102}, tc.version, tc.chunk,
				now.Add(time.Minute), p78HealthyFrames)
			freshTrace := slices.Clone(next.s.events)
			r, err = alias.ReadPeerApplicationHelloUntil(src, now.Add(time.Minute))
			p68Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			if !slices.Equal(next.s.events, freshTrace) {
				t.Fatal("old read touched the replacement")
			}
			p78Healthy(t, &alias, next, now.Add(time.Minute))
		})
	}
}

func TestNileStaticPeerHelloRevisionFenceKeepsIndependentAdvance(t *testing.T) {
	for _, name := range []string{"advance_during_check", "abandon_during_check", "reselect_during_check"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			deadline := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			owner := p2p.NewNileStaticTransport()
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			replacement := p2p.NileSyncSource{Peer: "B", Connection: 102}
			f := p78Start(t, owner, initial, src, 1, 1, deadline, p78HealthyFrames)
			h := newNileInitialFixture(t)
			newView := newLocalHelloView(h.ids, 0, 1, 2)
			before := slices.Clone(f.s.events)
			var callerSummary *p2p.NileSummaryRequest
			f.view.beforeCheck = func() {
				f.view.beforeCheck = nil
				// Independent/core APIs only; the holder and its stream are
				// not reentered from this fixture's read-only view callback.
				switch name {
				case "advance_during_check":
					var err error
					callerSummary, err = initial.ReceivePeerHello(src, f.app)
					if err != nil || callerSummary == nil {
						t.Fatalf("independent paired summary: %+v %v", callerSummary, err)
					}
				case "abandon_during_check":
					initial.Abandon(src)
				case "reselect_during_check":
					if err := initial.PrepareLocalHello(replacement, newView, localHelloFixtureEndpoint(), localHelloStartMillis,
						p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}); err != nil {
						t.Fatal(err)
					}
				}
			}
			r, err := owner.ReadPeerApplicationHelloUntil(src, deadline)
			p68Zero(t, r, err, p2p.ErrNileStaticPeerHelloNotPending)
			if !slices.Equal(before, f.s.events) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
				t.Fatal("old holder read or stopped a stream after ownership changed")
			}
			switch name {
			case "advance_during_check":
				if callerSummary == nil {
					t.Fatal("fixture did not advance")
				}
				if err := initial.ReceiveInventory(src, h.reply(2, 3)); err != nil {
					t.Fatalf("independent advance was revoked: %v", err)
				}
			case "reselect_during_check":
				if h, err := initial.TakeLocalHello(replacement); err != nil || h == nil || h.Source != replacement {
					t.Fatalf("replacement exchange was revoked: %+v %v", h, err)
				}
			}
			t.Logf("%s old transport reads=0 writes=0; independent state preserved", name)
		})
	}
}
