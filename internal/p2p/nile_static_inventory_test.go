package p2p_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func p70Fixture(t *testing.T, src p2p.NileSyncSource, h *nileInitialFixture, version byte, tail []byte) *p69Fixture {
	t.Helper()
	id := [64]byte{2}
	app := p68App(h.ids, id[:], 201910292)
	f := p67Fixture(t, version, append(p68Wrap(version, app), tail...))
	return &p69Fixture{f, &staticNotifyFault{staticTransportMemory: f.stream}, src, newLocalHelloView(h.ids, 0, 1, 2)}
}

func p70Open(t *testing.T, owner *p2p.NileStaticTransport, f *p69Fixture, initial *p2p.NileInitialSync, policy p2p.NileSyncPolicy, until time.Time) {
	t.Helper()
	f.bind(t, owner, until)
	peer, err := owner.ExchangeHello(f.src)
	if err != nil || peer.From.NodeID != f.wantID || f.gates != 1 {
		t.Fatalf("transport HELLO: gates=%d err=%v", f.gates, err)
	}
	if err := owner.WriteApplicationHelloUntil(f.src, initial, f.view, policy, until); err != nil {
		t.Fatal(err)
	}
	f.handoff(t, owner, until)
	if err := owner.WriteInitialSummaryUntil(f.src, until); err != nil {
		t.Fatal(err)
	}
}

func p70Zero(t *testing.T, result p2p.NileStaticInventoryResult, err, want error) {
	t.Helper()
	if result != (p2p.NileStaticInventoryResult{}) || !errors.Is(err, want) {
		t.Fatalf("inventory result=%+v error=%v want=%v", result, err, want)
	}
}

func TestNileStaticInitialInventoryChecksBoundFrameWithoutTakingPlan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		chunk   int
		fetch   bool
		full    bool
	}{
		{"v0_prefetched_take_plan", 0, 0, false, false},
		{"v1_split_begin_fetch", 1, 1, true, false},
		{"v1_full_page_with_remainder", 1, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 2003, Timeout: 45 * time.Second}
			deadline := base.Add(time.Minute)
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			h := newNileInitialFixture(t)
			points := []nileWirePoint{{number: 2, hash: h.ids[2][:]}, {number: 3, hash: h.ids[3][:]}}
			var remaining int64
			if tc.full {
				remaining = 1
				for n := int64(4); n <= 2002; n++ {
					id := syntheticNileID(n)
					points = append(points, nileWirePoint{number: n, hash: id[:]})
				}
			}
			reply := nileInventoryBytes(points, remaining)
			ping, pong, next := []byte{0xff, 8, 1}, []byte{0xfe, 8, 2}, []byte{0x22, 0xc0}
			f := p70Fixture(t, src, h, tc.version, p68Wrap(tc.version, ping, pong, reply, next))
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if tc.chunk == 0 && !tc.full {
				f.open(t, owner, initial, policy, deadline)
			} else {
				p68Bind(t, owner, src, f.staticTransportFixture,
					&p68Stream{staticTransportMemory: f.stream, chunk: tc.chunk}, deadline)
				p68Send(t, owner, src, f.staticTransportFixture, initial, f.view, policy, deadline)
			}
			f.handoff(t, owner, deadline)
			s := f.stream
			trace := slices.Clone(s.events)
			r, err := alias.ReadInitialInventoryUntil(src, deadline)
			p70Zero(t, r, err, p2p.ErrNileStaticInventoryNotPending)
			if !slices.Equal(trace, s.events) {
				t.Fatal("inventory read before dedicated summary touched stream")
			}
			if err := owner.WriteInitialSummaryUntil(src, deadline); err != nil {
				t.Fatal(err)
			}
			sent, trace := bytes.Clone(s.out.Bytes()), slices.Clone(s.events)
			for _, wrong := range []p2p.NileSyncSource{{Peer: "B", Connection: 101}, {Peer: "A", Connection: 100}} {
				r, err = alias.ReadInitialInventoryUntil(wrong, deadline)
				p70Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			}
			r, err = owner.ReadInitialInventoryUntil(src, time.Time{})
			p70Zero(t, r, err, nilewire.ErrOutboundReadDeadlineRequired)
			if !slices.Equal(trace, s.events) {
				t.Fatal("invalid calls touched the stream")
			}
			deadlineIndex := len(s.deadlines)
			for i, kind := range []nilewire.TransportControlKind{nilewire.TransportPing, nilewire.TransportPong} {
				r, err = alias.ReadInitialInventoryUntil(src, deadline)
				if err != nil || r.Ready || r.KeepAlive.Kind != kind || r.KeepAlive.TimestampMillis != int64(i+1) {
					t.Fatalf("keepalive %d: %+v %v", i, r, err)
				}
				if plan, err := initial.TakePlan(src); plan != nil || err == nil {
					t.Fatal("keepalive opened fetch plan")
				}
			}
			shorter := base.Add(20 * time.Second)
			r, err = owner.ReadInitialInventoryUntil(src, shorter)
			if err != nil || !r.Ready || r.KeepAlive.Kind != 0 || r.Source != src || r.ViewRevision != f.view.local.Revision {
				t.Fatalf("expected ready metadata: %+v %v", r, err)
			}
			attemptAt := base.Add(policy.Timeout)
			if !slices.Equal(s.deadlines[deadlineIndex:], []time.Time{attemptAt, {}, attemptAt, {}, shorter, {}}) {
				t.Fatalf("deadlines: %v", s.deadlines[deadlineIndex:])
			}
			reads := 0
			for _, event := range s.events[len(trace):] {
				if event == "read" {
					reads++
				}
			}
			if (tc.chunk == 1 && reads != len(p68Wrap(tc.version, ping, pong, reply))) ||
				(tc.chunk == 0 && !tc.full && reads != 0) || (tc.full && reads == 0) ||
				!bytes.Equal(s.out.Bytes(), sent) {
				t.Fatalf("unexpected frame consumption or writes: reads=%d", reads)
			}
			trace = slices.Clone(s.events)
			r, err = alias.ReadInitialInventoryUntil(src, shorter)
			p70Zero(t, r, err, p2p.ErrNileStaticInventoryNotPending)
			if !slices.Equal(trace, s.events) {
				t.Fatal("repeat consumed a frame")
			}
			m, err := owner.ReadClassifiedUntil(src, shorter)
			if err != nil || !bytes.Equal(m.UpperPayload, next) {
				t.Fatalf("next frame lost: %+v %v", m, err)
			}
			if tc.fetch {
				q, err := initial.BeginFetch(src, p2p.NileFetchLimits{})
				if err != nil || q == nil || q.Source != src || q.ViewRevision != f.view.local.Revision ||
					!q.Deadline.Equal(attemptAt) || q.Requested != 1 || q.InventoryRemaining != 0 ||
					!slices.Equal(decodeNileFetchRequest(t, q.Message), [][32]byte{h.ids[3]}) {
					t.Fatalf("private plan was not available to BeginFetch: %+v %v", q, err)
				}
				q, err = initial.BeginFetch(src, p2p.NileFetchLimits{})
				if q != nil || err == nil {
					t.Fatal("BeginFetch reused private plan")
				}
			} else {
				plan, err := initial.TakePlan(src)
				if err != nil || plan == nil || plan.Source != src || plan.ViewRevision != f.view.local.Revision ||
					plan.Anchor != (p2p.NileChainPoint{Number: 2, ID: h.ids[2]}) ||
					plan.Remaining != remaining || len(plan.IDs) != len(points)-1 {
					t.Fatalf("checked plan: %+v %v", plan, err)
				}
				for i, id := range plan.IDs {
					want := points[i+1]
					if id.Number != want.number || id.ID != hex.EncodeToString(want.hash) {
						t.Fatalf("ID %d: %+v", i, id)
					}
				}
				plan, err = initial.TakePlan(src)
				if plan != nil || err == nil {
					t.Fatal("TakePlan reused private plan")
				}
			}
			if !bytes.Equal(s.out.Bytes(), sent) || s.closes != 0 {
				t.Fatal("inventory reception or diagnostic consumer performed I/O writes")
			}
			t.Logf("v%d reads=%d keepalives=2 ready=1 anchor=2 requested_IDs=%d remaining=%d extra_writes=0", tc.version, reads, len(points)-1, remaining)
		})
	}
}

func TestNileStaticInitialInventoryRequiresSuccessfulDedicatedWrite(t *testing.T) {
	for _, name := range []string{"generic_write", "short_dedicated_write"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			deadline := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			h := newNileInitialFixture(t)
			reply := h.reply(2, 3)
			f := p70Fixture(t, src, h, 1, p68Wrap(1, reply))
			owner := p2p.NewNileStaticTransport()
			f.open(t, owner, initial, policy, deadline)
			req := f.handoff(t, owner, deadline)
			want := p2p.ErrNileStaticInventoryNotPending
			if name == "generic_write" {
				if err := owner.WriteUpperPayloadUntil(src, req.Message, deadline); err != nil {
					t.Fatal(err)
				}
			} else {
				f.fault.armed, f.fault.cutAt, f.fault.bytes = true, 2, 1
				if err := owner.WriteInitialSummaryUntil(src, deadline); err != io.ErrShortWrite {
					t.Fatal(err)
				}
				want = io.ErrShortWrite
			}
			trace := slices.Clone(f.stream.events)
			r, err := owner.ReadInitialInventoryUntil(src, deadline)
			p70Zero(t, r, err, want)
			if !slices.Equal(f.stream.events, trace) {
				t.Fatal("nongated read consumed bytes")
			}
			if name == "generic_write" {
				m, err := owner.ReadClassifiedUntil(src, deadline)
				if err != nil || !bytes.Equal(m.UpperPayload, reply) {
					t.Fatalf("generic path's frame was consumed: %+v %v", m, err)
				}
			}
		})
	}
}

func TestNileStaticInitialInventoryRejectsMismatchesAndRecovers(t *testing.T) {
	for _, name := range []string{"anchor_last_byte", "gap", "solid_conflict", "invalid_remaining", "height_limit",
		"inventory_06", "block_inventory_12", "block_02", "status", "half_frame", "oversize",
		"attempt_expired", "stale_before_read", "stale_after_read", "stale_before_handoff", "caller_expires_at_handoff", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			now := base
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			deadline := base.Add(time.Minute)
			h := newNileInitialFixture(t)
			reply := h.reply(2, 3)
			var want = p2p.ErrNileStaticInventoryFrame
			var reason p2p.NileSyncReason
			first := nilewire.ErrOutboundStoppedLocally
			switch name {
			case "anchor_last_byte":
				bad := h.ids[2]
				bad[31] ^= 1
				reply = nileInventoryBytes([]nileWirePoint{{number: 2, hash: bad[:]}, {number: 3, hash: h.ids[3][:]}}, 0)
				reason = p2p.NileSyncBadAnchor
			case "gap":
				reply = nileInventoryBytes([]nileWirePoint{{number: 1, hash: h.ids[1][:]}, {number: 3, hash: h.ids[3][:]}}, 0)
				reason = p2p.NileSyncBadInventory
			case "solid_conflict":
				bad := h.ids[2]
				bad[31] ^= 1
				reply = nileInventoryBytes([]nileWirePoint{{number: 1, hash: h.ids[1][:]}, {number: 2, hash: bad[:]}, {number: 3, hash: h.ids[3][:]}}, 0)
				reason = p2p.NileSyncBadInventory
			case "invalid_remaining":
				reply = nileInventoryBytes([]nileWirePoint{{number: 2, hash: h.ids[2][:]}, {number: 3, hash: h.ids[3][:]}}, 1)
				reason = p2p.NileSyncBadInventory
			case "height_limit":
				id4, id5 := syntheticNileID(4), syntheticNileID(5)
				reply = nileInventoryBytes([]nileWirePoint{{number: 2, hash: h.ids[2][:]}, {number: 3, hash: h.ids[3][:]}, {number: 4, hash: id4[:]}, {number: 5, hash: id5[:]}}, 0)
				reason = p2p.NileSyncHeightLimit
			case "inventory_06":
				reply[0] = 0x06
			case "block_inventory_12":
				reply[0] = 0x12
			case "block_02":
				reply[0] = 0x02
			case "status":
				reply = []byte{0xfc, 8, 1}
			case "oversize":
				reply = append(reply, make([]byte, 96<<10)...)
			case "attempt_expired", "caller_expires_at_handoff":
				want = os.ErrDeadlineExceeded
			case "half_frame":
				want, first = io.ErrUnexpectedEOF, io.ErrUnexpectedEOF
			case "cancelled":
				want = first
			}
			wire := p68Wrap(1, reply, []byte{0x22, 0xc0})
			if name == "half_frame" {
				wire = p68Wrap(1, reply)
				wire = wire[:len(wire)-1]
			}
			f := p70Fixture(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 1, wire)
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			p70Open(t, owner, f, initial, policy, deadline)
			readUntil := base.Add(20 * time.Second)
			checks := 0
			switch name {
			case "attempt_expired":
				now, readUntil = base.Add(policy.Timeout), deadline
			case "stale_before_read":
				f.view.current++
			case "stale_after_read", "stale_before_handoff", "caller_expires_at_handoff":
				f.view.beforeCheck = func() {
					checks++
					if (name == "stale_after_read" && checks == 2) || (name == "stale_before_handoff" && checks == 4) {
						f.view.current++
					}
					if name == "caller_expires_at_handoff" && checks == 4 {
						now = readUntil
					}
				}
			case "cancelled":
				if err := owner.StopLocally(f.src); err != first {
					t.Fatal(err)
				}
			}
			sent, before := bytes.Clone(f.stream.out.Bytes()), slices.Clone(f.stream.events)
			r, err := alias.ReadInitialInventoryUntil(f.src, readUntil)
			if r != (p2p.NileStaticInventoryResult{}) {
				t.Fatalf("invalid data published: %+v", r)
			}
			switch {
			case reason != "":
				wantNileSyncError(t, err, reason, p2p.NileSelectAnotherPeer)
			case name == "stale_before_read" || name == "stale_after_read" || name == "stale_before_handoff":
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			default:
				p70Zero(t, r, err, want)
			}
			if (name == "attempt_expired" || name == "stale_before_read" || name == "cancelled") &&
				!slices.Equal(before, f.stream.events) {
				t.Fatal("failed preflight consumed bytes")
			}
			trace := slices.Clone(f.stream.events)
			r, err = owner.ReadInitialInventoryUntil(f.src, readUntil)
			p70Zero(t, r, err, first)
			if !slices.Equal(trace, f.stream.events) || !bytes.Equal(f.stream.out.Bytes(), sent) ||
				owner.Snapshot().Stage != nilewire.OutboundStopped {
				t.Fatal("failure retried, wrote, or did not stop")
			}
			if plan, err := initial.TakePlan(f.src); plan != nil || err == nil {
				t.Fatal("old failed generation kept a plan")
			}
			fresh := p70Fixture(t, p2p.NileSyncSource{Peer: "A", Connection: 102}, h, 0, p68Wrap(0, h.reply(2, 3)))
			freshUntil := now.Add(time.Minute)
			p70Open(t, owner, fresh, initial, policy, freshUntil)
			trace = slices.Clone(fresh.stream.events)
			r, err = alias.ReadInitialInventoryUntil(f.src, freshUntil)
			p70Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			if !slices.Equal(trace, fresh.stream.events) {
				t.Fatal("old generation touched replacement")
			}
			r, err = owner.ReadInitialInventoryUntil(fresh.src, freshUntil)
			if err != nil || !r.Ready || r.Source != fresh.src {
				t.Fatalf("fresh binding did not recover: %+v %v", r, err)
			}
			t.Logf("%s: no result or writes on generation 101; generation 102 ready", name)
		})
	}
}

func TestNileStaticInitialInventoryDoesNotRevokeIndependentOrReselectedAttempt(t *testing.T) {
	for _, name := range []string{"independent_advance", "new_binding_during_handoff"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			deadline := base.Add(time.Minute)
			h := newNileInitialFixture(t)
			old := p70Fixture(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 0, p68Wrap(0, h.reply(2, 3)))
			fresh := p70Fixture(t, p2p.NileSyncSource{Peer: "B", Connection: 102}, h, 1, p68Wrap(1, h.reply(2, 3)))
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			p70Open(t, owner, old, initial, policy, deadline)
			trace := slices.Clone(old.stream.events)
			if name == "independent_advance" {
				// Simulate the separate legacy API advancing first, without
				// consuming the static stream in this test.
				if err := initial.ReceiveInventory(old.src, h.reply(2, 3)); err != nil {
					t.Fatal(err)
				}
				r, err := alias.ReadInitialInventoryUntil(old.src, deadline)
				p70Zero(t, r, err, p2p.ErrNileStaticInventoryNotPending)
				plan, err := initial.TakePlan(old.src)
				if err != nil || plan == nil || plan.Anchor.ID != h.ids[2] ||
					!slices.Equal(trace, old.stream.events) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
					t.Fatalf("independent checked inventory was disturbed: %+v %v", plan, err)
				}
				return
			}

			var freshTrace []string
			checks := 0
			old.view.beforeCheck = func() {
				checks++
				if checks != 4 {
					return
				}
				old.view.beforeCheck = nil
				if err := alias.StopLocally(old.src); err != nilewire.ErrOutboundStoppedLocally {
					t.Fatal(err)
				}
				p70Open(t, owner, fresh, initial, policy, deadline)
				freshTrace = slices.Clone(fresh.stream.events)
			}
			r, err := alias.ReadInitialInventoryUntil(old.src, deadline)
			p70Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			if freshTrace == nil || !slices.Equal(freshTrace, fresh.stream.events) ||
				!slices.Equal(old.stream.events[len(trace):], []string{"set", "clear"}) {
				t.Fatal("old handoff touched the replacement or wrote to the retired flow")
			}
			r, err = owner.ReadInitialInventoryUntil(fresh.src, deadline)
			if err != nil || !r.Ready || r.Source != fresh.src {
				t.Fatalf("replacement lost its attempt: %+v %v", r, err)
			}
			t.Log("post-validation callback switched A/101 to B/102 without publishing the old plan")
		})
	}
}
