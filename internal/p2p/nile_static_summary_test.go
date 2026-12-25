package p2p_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/golang/snappy"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type p69Fixture struct {
	*staticTransportFixture
	fault *staticNotifyFault
	src   p2p.NileSyncSource
	view  *localHelloViewFixture
}

func p69New(t *testing.T, src p2p.NileSyncSource, h *nileInitialFixture, version byte, head int) *p69Fixture {
	t.Helper()
	id := [64]byte{2}
	app := p68App(h.ids, id[:], 201910292)
	if head != 3 {
		// Override the singular height/hash fields to build equal-head
		// and behind-head cases without changing the bound peer identity.
		app = p68Bytes(app, 5, p68Varint(p68Bytes(nil, 1, h.ids[1][:]), 2, 1))
		app = p68Bytes(app, 6, p68Varint(p68Bytes(nil, 1, h.ids[head][:]), 2, uint64(head)))
	}
	f := p67Fixture(t, version, p68Wrap(version, app, []byte{0x22, 0xc0}))
	return &p69Fixture{f, &staticNotifyFault{staticTransportMemory: f.stream}, src, newLocalHelloView(h.ids, 0, 1, 2)}
}

func (f *p69Fixture) bind(t *testing.T, owner *p2p.NileStaticTransport, until time.Time) {
	t.Helper()
	err := owner.Bind(f.src, f.fault, f.cfg, f.local, f.wantID[:], func(h nilewire.TransportHello) (bool, error) {
		f.gates++
		f.stream.events = append(f.stream.events, "gate")
		return h.From.NodeID == f.wantID && bytes.Equal(f.stream.out.Bytes(), f.hello), nil
	}, until)
	if err != nil {
		t.Fatal(err)
	}
}

func (f *p69Fixture) open(t *testing.T, owner *p2p.NileStaticTransport, initial *p2p.NileInitialSync, policy p2p.NileSyncPolicy, until time.Time) {
	t.Helper()
	f.bind(t, owner, until)
	requireStaticTransportExchange(t, owner, f.src, f.staticTransportFixture, until)
	if err := owner.WriteApplicationHelloUntil(f.src, initial, f.view, policy, until); err != nil {
		t.Fatal(err)
	}
}

func (f *p69Fixture) handoff(t *testing.T, owner *p2p.NileStaticTransport, until time.Time) *p2p.NileSummaryRequest {
	t.Helper()
	result, err := owner.ReadPeerApplicationHelloUntil(f.src, until)
	if err != nil || result.KeepAlive != nil || result.Summary == nil ||
		result.Summary.Source != f.src || result.Summary.ViewRevision != f.view.local.Revision {
		t.Fatalf("P68 handoff: %+v %v", result, err)
	}
	return result.Summary
}

func p69Payload(t *testing.T, version byte, framed []byte) []byte {
	t.Helper()
	if version == 0 {
		return framed
	}
	f := readHelloWire(t, framed)
	b, mode := f.raw[2], f.num[1]
	if len(f.raw) != 1 || len(b) == 0 || mode > 1 {
		t.Fatal("invalid v1 envelope")
	}
	if mode == 1 {
		var err error
		if b, err = snappy.Decode(nil, b); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func TestNileStaticInitialSummaryWritesOnlyPrivateBoundCopy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		budget  time.Duration
	}{
		{"v0_attempt_deadline", 0, time.Minute},
		{"v1_caller_deadline", 1, 20 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			h := newNileInitialFixture(t)
			f := p69New(t, src, h, tc.version, 3)
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			openUntil, until := base.Add(time.Minute), base.Add(tc.budget)
			f.open(t, owner, initial, policy, openUntil)
			s := f.stream
			before := bytes.Clone(s.out.Bytes())
			events := slices.Clone(s.events)
			if err := alias.WriteInitialSummaryUntil(src, until); err != p2p.ErrNileStaticSummaryNotPending ||
				!slices.Equal(s.events, events) || !bytes.Equal(s.out.Bytes(), before) {
				t.Fatalf("write before P68 handoff: %v", err)
			}
			req := f.handoff(t, &alias, openUntil)
			if !bytes.Equal(s.out.Bytes(), before) {
				t.Fatal("handoff wrote a summary")
			}
			events = slices.Clone(s.events)
			for _, wrong := range []p2p.NileSyncSource{
				{Peer: "B", Connection: 101}, {Peer: "A", Connection: 100},
			} {
				if err := owner.WriteInitialSummaryUntil(wrong, until); err != p2p.ErrNileStaticTransportWrongSource {
					t.Fatalf("wrong binding: %v", err)
				}
			}
			if err := alias.WriteInitialSummaryUntil(src, time.Time{}); err != nilewire.ErrOutboundWriteDeadlineRequired ||
				!slices.Equal(events, s.events) {
				t.Fatalf("invalid input touched stream: %v", err)
			}
			originalSummary := bytes.Clone(req.Message)
			for i := range req.Message {
				req.Message[i] = 0xff
			}
			req.Source, req.ViewRevision = p2p.NileSyncSource{Peer: "B", Connection: 102}, 99

			sendDeadline := base.Add(policy.Timeout)
			if until.Before(sendDeadline) {
				sendDeadline = until
			}
			priorDeadlines := slices.Clone(s.deadlines)
			priorCloses := s.closes
			callbacks := 0
			f.view.beforeCheck = func() {
				callbacks++
				if callbacks > 2 {
					t.Fatalf("unexpected revision callback %d", callbacks)
				}
				phase := "before_write"
				expectedEvents := slices.Clone(events)
				expectedDeadlines := slices.Clone(priorDeadlines)
				if callbacks == 2 {
					phase = "after_clear"
					expectedEvents = append(expectedEvents, "set", "write", "write", "clear")
					expectedDeadlines = append(expectedDeadlines, sendDeadline, time.Time{})
				}

				entryEvents := slices.Clone(s.events)
				entryBytes := bytes.Clone(s.out.Bytes())
				entryDeadlines := slices.Clone(s.deadlines)
				entryCloses := s.closes
				if !slices.Equal(entryEvents, expectedEvents) || !slices.Equal(entryDeadlines, expectedDeadlines) ||
					entryCloses != priorCloses || !bytes.HasPrefix(entryBytes, before) {
					t.Fatalf("%s: unexpected outer write state: events=%v deadlines=%v bytes=%d closes=%d",
						phase, entryEvents, entryDeadlines, len(entryBytes), entryCloses)
				}
				newBytes := entryBytes[len(before):]
				if callbacks == 1 {
					if len(newBytes) != 0 {
						t.Fatalf("%s: outer write already emitted %d bytes", phase, len(newBytes))
					}
				} else {
					frame, rest := p67Frame(t, newBytes)
					if len(rest) != 0 || !bytes.Equal(p69Payload(t, tc.version, frame), originalSummary) {
						t.Fatalf("%s: expected exactly one complete original summary", phase)
					}
				}

				err := alias.WriteInitialSummaryUntil(src, until)
				if err != p2p.ErrNileStaticSummaryNotPending || !slices.Equal(s.events, entryEvents) ||
					!bytes.Equal(s.out.Bytes(), entryBytes) || !slices.Equal(s.deadlines, entryDeadlines) || s.closes != entryCloses {
					t.Fatalf("%s: reentrant alias: err=%v events=%v bytes=%d deadlines=%v closes=%d",
						phase, err, s.events, s.out.Len(), s.deadlines, s.closes)
				}
				t.Logf("%s: outer events=%v frame_bytes=%d deadline_changes=%d closes=%d; alias NotPending, no I/O",
					phase, entryEvents[len(events):], len(newBytes), len(entryDeadlines)-len(priorDeadlines), entryCloses)
			}
			if err := owner.WriteInitialSummaryUntil(src, until); err != nil {
				t.Fatal(err)
			}
			f.view.beforeCheck = nil
			if callbacks != 2 {
				t.Fatalf("revision callbacks=%d, want one before write and one after deadline clear", callbacks)
			}
			first, raw := p67Frame(t, s.out.Bytes())
			second, raw := p67Frame(t, raw)
			third, leftover := p67Frame(t, raw)
			if first[0] != 0xfd || p69Payload(t, tc.version, second)[0] != 0x20 || len(leftover) != 0 ||
				!slices.Equal(decodeNileSummary(t, p69Payload(t, tc.version, third)),
					[]p2p.NileChainPoint{{Number: 1, ID: h.ids[1]}, {Number: 2, ID: h.ids[2]}}) {
				t.Fatal("expected fd -> 20 -> 08 with the unmodified canonical summary")
			}
			writeTrace := []string{"set", "write", "write", "clear"}
			want := base.Add(policy.Timeout)
			if until.Before(want) {
				want = until
			}
			if !slices.Equal(s.events[len(events):], writeTrace) ||
				!slices.Equal(s.deadlines[6:], []time.Time{want, {}}) || s.closes != 0 {
				t.Fatalf("summary trace=%v deadlines=%v", s.events, s.deadlines)
			}
			written := bytes.Clone(s.out.Bytes())
			events = slices.Clone(s.events)
			if err := alias.WriteInitialSummaryUntil(src, until); err != p2p.ErrNileStaticSummaryNotPending ||
				!slices.Equal(s.events, events) || !bytes.Equal(s.out.Bytes(), written) {
				t.Fatalf("repeat via alias: %v", err)
			}
			m, err := alias.ReadClassifiedUntil(src, until)
			if err != nil || !bytes.Equal(m.UpperPayload, []byte{0x22, 0xc0}) ||
				!slices.Equal(s.events[len(events):], []string{"set", "clear"}) {
				t.Fatalf("prefetched successor: %+v %v", m, err)
			}
			if plan, err := initial.TakePlan(src); plan != nil || err == nil {
				t.Fatal("summary write produced a plan without an inventory")
			}
			// Use the old standalone API only after the write to prove the
			// exact attempt still accepts a matching inventory, not as I/O.
			if err := initial.ReceiveInventory(src, h.reply(2, 3)); err != nil {
				t.Fatal(err)
			}
			t.Logf("v%d fd -> 20 -> 08 anchors=1,2 full IDs checked; deadline=%s writes=2 reads=0 extra_frames=0", tc.version, want.Sub(base))
		})
	}
}

func TestNileStaticInitialSummaryRequiresAheadPeer(t *testing.T) {
	for _, tc := range []struct {
		name string
		head int
	}{{"same_head", 2}, {"behind", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			deadline := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			h := newNileInitialFixture(t)
			f := p69New(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 1, tc.head)
			owner := p2p.NewNileStaticTransport()
			f.open(t, owner, initial, policy, deadline)
			written := bytes.Clone(f.stream.out.Bytes())
			result, err := owner.ReadPeerApplicationHelloUntil(f.src, deadline)
			if result != (p2p.NileStaticPeerHelloResult{}) {
				t.Fatalf("peer not ahead produced result: %+v", result)
			}
			wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
			trace := slices.Clone(f.stream.events)
			if err := owner.WriteInitialSummaryUntil(f.src, deadline); err != nilewire.ErrOutboundStoppedLocally ||
				!slices.Equal(trace, f.stream.events) || !bytes.Equal(written, f.stream.out.Bytes()) {
				t.Fatalf("non-ahead write: %v", err)
			}
		})
	}
}

func TestNileStaticInitialSummaryFailureDoesNotReplayAndFreshBindingWorks(t *testing.T) {
	for _, name := range []string{"stale_view", "expired_attempt", "caller_expires_in_view", "short_write", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			now := base
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			until := base.Add(time.Minute)
			h := newNileInitialFixture(t)
			f := p69New(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 1, 3)
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			f.open(t, owner, initial, policy, until)
			f.handoff(t, owner, until)
			before := f.stream.out.Len()
			trace := slices.Clone(f.stream.events)
			first := nilewire.ErrOutboundStoppedLocally
			var want error
			switch name {
			case "stale_view":
				f.view.beforeCheck = func() { f.view.current++ }
			case "expired_attempt":
				now = base.Add(policy.Timeout)
				want = os.ErrDeadlineExceeded
			case "caller_expires_in_view":
				until = base.Add(20 * time.Second)
				f.view.beforeCheck = func() { now = until }
				want = os.ErrDeadlineExceeded
			case "short_write":
				f.fault.armed, f.fault.cutAt, f.fault.bytes = true, 2, 1
				want, first = io.ErrShortWrite, io.ErrShortWrite
			case "cancelled":
				if err := owner.StopLocally(f.src); err != first {
					t.Fatal(err)
				}
				want = first
			}
			err := alias.WriteInitialSummaryUntil(f.src, until)
			if name == "stale_view" {
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			} else if !errors.Is(err, want) {
				t.Fatalf("write failed with %v, want %v", err, want)
			}
			s := f.stream
			partial := s.out.Bytes()[before:]
			if name == "short_write" {
				n, head := binary.Uvarint(partial)
				if head <= 0 || len(partial) != head+1 || uint64(len(partial)-head) >= n ||
					!slices.Equal(s.events[len(trace):], []string{"set", "write", "write"}) {
					t.Fatalf("short write unexpectedly sent a frame or retried: %x %v", partial, s.events)
				}
			} else if len(partial) != 0 || !slices.Equal(trace, s.events) {
				t.Fatal("failed preflight performed I/O")
			}
			trace = slices.Clone(s.events)
			if err := owner.WriteInitialSummaryUntil(f.src, until); !errors.Is(err, first) ||
				!slices.Equal(trace, s.events) || owner.Snapshot().Stage != nilewire.OutboundStopped {
				t.Fatalf("repeat lost terminal cause: %v", err)
			}
			if m, err := owner.ReadClassifiedUntil(f.src, until); !errors.Is(err, first) || m.UpperPayload != nil {
				t.Fatalf("retired wire delivered prefetched data: %+v %v", m, err)
			}
			wantNileSyncError(t, initial.ReceiveInventory(f.src, h.reply(2, 3)), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			fresh := p69New(t, p2p.NileSyncSource{Peer: "A", Connection: 102}, h, 0, 3)
			freshUntil := now.Add(time.Minute)
			fresh.open(t, owner, initial, policy, freshUntil)
			fresh.handoff(t, owner, freshUntil)
			trace = slices.Clone(fresh.stream.events)
			if err := alias.WriteInitialSummaryUntil(f.src, freshUntil); err != p2p.ErrNileStaticTransportWrongSource ||
				!slices.Equal(trace, fresh.stream.events) {
				t.Fatalf("old generation touched fresh binding: %v", err)
			}
			if err := alias.WriteInitialSummaryUntil(fresh.src, freshUntil); err != nil {
				t.Fatal(err)
			}
			t.Logf("generation 101 %s terminal=%v partial=%x; generation 102 wrote one summary", name, first, partial)
		})
	}
}

func TestNileStaticInitialSummaryDoesNotRevokeAdvancedExchange(t *testing.T) {
	for _, when := range []string{"before_write", "during_revision_check"} {
		t.Run(when, func(t *testing.T) {
			base := time.Now()
			deadline := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			h := newNileInitialFixture(t)
			f := p69New(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 0, 3)
			owner := p2p.NewNileStaticTransport()
			f.open(t, owner, initial, policy, deadline)
			f.handoff(t, owner, deadline)
			advance := func() {
				f.view.beforeCheck = nil
				// Simulate an independent caller of the existing inventory API;
				// the summary sender must not reverse that caller's progress.
				if err := initial.ReceiveInventory(f.src, h.reply(2, 3)); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before_write" {
				advance()
			} else {
				f.view.beforeCheck = advance
			}
			trace := slices.Clone(f.stream.events)
			if err := owner.WriteInitialSummaryUntil(f.src, deadline); err != p2p.ErrNileStaticSummaryNotPending ||
				!slices.Equal(trace, f.stream.events) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
				t.Fatalf("advanced attempt incorrectly written or stopped: %v", err)
			}
			plan, err := initial.TakePlan(f.src)
			if err != nil || plan == nil || plan.Anchor.ID != h.ids[2] || len(plan.IDs) != 1 ||
				plan.IDs[0].Number != 3 {
				t.Fatalf("old caller lost its plan: %+v %v", plan, err)
			}
			t.Log("standalone inventory state preserved; no write from static sender")
		})
	}
}

func TestNileStaticInitialSummaryDoesNotWriteOrCancelReselectedBinding(t *testing.T) {
	base := time.Now()
	deadline := base.Add(time.Minute)
	initial := p2p.NewNileInitialSync(func() time.Time { return base })
	policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
	h := newNileInitialFixture(t)
	old := p69New(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 0, 3)
	fresh := p69New(t, p2p.NileSyncSource{Peer: "B", Connection: 102}, h, 1, 3)
	owner := p2p.NewNileStaticTransport()
	alias := *owner
	old.open(t, owner, initial, policy, deadline)
	old.handoff(t, owner, deadline)
	trace := slices.Clone(old.stream.events)
	var freshTrace []string
	old.view.beforeCheck = func() {
		old.view.beforeCheck = nil
		if err := alias.StopLocally(old.src); err != nilewire.ErrOutboundStoppedLocally {
			t.Fatal(err)
		}
		fresh.open(t, owner, initial, policy, deadline)
		fresh.handoff(t, owner, deadline)
		freshTrace = slices.Clone(fresh.stream.events)
	}
	if err := alias.WriteInitialSummaryUntil(old.src, deadline); err != p2p.ErrNileStaticTransportWrongSource ||
		!slices.Equal(trace, old.stream.events) || freshTrace == nil ||
		!slices.Equal(freshTrace, fresh.stream.events) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
		t.Fatalf("old callback touched retired or replacement stream: %v", err)
	}
	if err := owner.WriteInitialSummaryUntil(fresh.src, deadline); err != nil {
		t.Fatal(err)
	}
	t.Log("callback switched A/101 to B/102; old send made no writes and did not cancel B/102")
}
