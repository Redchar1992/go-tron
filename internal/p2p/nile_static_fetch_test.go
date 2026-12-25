package p2p_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func p71Ready(t *testing.T, owner *p2p.NileStaticTransport, f *p69Fixture, until time.Time) {
	t.Helper()
	got, err := owner.ReadInitialInventoryUntil(f.src, until)
	if err != nil || !got.Ready || got.Source != f.src || got.ViewRevision != f.view.local.Revision {
		t.Fatalf("bound inventory handoff: %+v, %v", got, err)
	}
}

func p71Zero(t *testing.T, got p2p.NileStaticFetchResult, err, want error) {
	t.Helper()
	if got != (p2p.NileStaticFetchResult{}) || !errors.Is(err, want) {
		t.Fatalf("fetch result=%+v error=%v want=%v", got, err, want)
	}
}

func TestNileStaticInitialFetchWritesOnlyCheckedBatchPrefix(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		limits  p2p.NileFetchLimits
		count   int
		budget  time.Duration
	}{
		{"v0_count_limit", 0, p2p.NileFetchLimits{MaxBlocks: 3, MaxBlockBytes: 256, MaxBatchBytes: 2048}, 3, time.Minute},
		{"v1_byte_limit", 1, p2p.NileFetchLimits{MaxBlocks: 9, MaxBlockBytes: 256, MaxBatchBytes: 767}, 2, 20 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			attemptAt, callerAt := base.Add(45*time.Second), base.Add(tc.budget)
			policy := p2p.NileSyncPolicy{MaxHeight: 2003, Timeout: 45 * time.Second}
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			h := newNileInitialFixture(t)
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			points := []nileWirePoint{{number: 2, hash: h.ids[2][:]}, {number: 3, hash: h.ids[3][:]}}
			for n := int64(4); n <= 2002; n++ {
				id := syntheticNileID(n)
				points = append(points, nileWirePoint{number: n, hash: id[:]})
			}
			next := []byte{0x22, 0xc0}
			f := p70Fixture(t, src, h, tc.version, p68Wrap(tc.version, nileInventoryBytes(points, 1), next))
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			p70Open(t, owner, f, initial, policy, base.Add(time.Minute))
			s := f.stream
			before := slices.Clone(s.events)
			got, err := alias.WriteInitialFetchUntil(src, tc.limits, callerAt)
			p71Zero(t, got, err, p2p.ErrNileStaticFetchNotPending)
			if !slices.Equal(before, s.events) {
				t.Fatal("fetch before dedicated inventory touched the stream")
			}
			p71Ready(t, owner, f, callerAt)
			before = slices.Clone(s.events)
			sent := s.out.Len()
			lastDeadline := len(s.deadlines)
			for _, wrong := range []p2p.NileSyncSource{{Peer: "A", Connection: 100}, {Peer: "B", Connection: 101}} {
				got, err = owner.WriteInitialFetchUntil(wrong, tc.limits, callerAt)
				p71Zero(t, got, err, p2p.ErrNileStaticTransportWrongSource)
			}
			got, err = owner.WriteInitialFetchUntil(src, tc.limits, time.Time{})
			p71Zero(t, got, err, nilewire.ErrOutboundWriteDeadlineRequired)
			if !slices.Equal(before, s.events) {
				t.Fatal("invalid calls performed I/O")
			}
			f.view.beforeCheck = func() {
				if err := p71RejectAlias(&alias, src, tc.limits, callerAt); err != nil {
					t.Error(err)
				}
			}
			got, err = owner.WriteInitialFetchUntil(src, tc.limits, callerAt)
			f.view.beforeCheck = nil
			if err != nil || got != (p2p.NileStaticFetchResult{
				Source: src, ViewRevision: f.view.local.Revision, Deadline: attemptAt,
				BatchNumber: 1, Requested: tc.count, DeferredIDs: 2000 - tc.count, InventoryRemaining: 1,
			}) {
				t.Fatalf("first fetch: %+v %v", got, err)
			}
			wantDeadline := attemptAt
			if callerAt.Before(wantDeadline) {
				wantDeadline = callerAt
			}
			if !slices.Equal(s.events[len(before):], []string{"set", "write", "write", "clear"}) ||
				!slices.Equal(s.deadlines[lastDeadline:], []time.Time{wantDeadline, {}}) {
				t.Fatalf("fetch I/O or deadline: %v %v", s.events[len(before):], s.deadlines[lastDeadline:])
			}
			transport, frames := p67Frame(t, s.out.Bytes())
			localHello, frames := p67Frame(t, frames)
			summary, frames := p67Frame(t, frames)
			request, rest := p67Frame(t, frames)
			if transport[0] != 0xfd || p69Payload(t, tc.version, localHello)[0] != 0x20 ||
				p69Payload(t, tc.version, summary)[0] != 0x08 || len(rest) != 0 {
				t.Fatal("unexpected outbound frame sequence")
			}
			decoded := decodeNileFetchRequest(t, p69Payload(t, tc.version, request))
			if len(decoded) != tc.count {
				t.Fatalf("decoded %d IDs, want %d", len(decoded), tc.count)
			}
			for i, id := range decoded {
				if id != [32]byte(points[i+1].hash) || id == h.ids[2] {
					t.Fatalf("prefix item %d: %x", i, id)
				}
			}
			wireBytes := s.out.Len() - sent
			before, sent = slices.Clone(s.events), s.out.Len()
			got, err = alias.WriteInitialFetchUntil(src, tc.limits, callerAt)
			p71Zero(t, got, err, p2p.ErrNileStaticFetchNotPending)
			if !slices.Equal(before, s.events) {
				t.Fatal("duplicate touched the stream")
			}
			buffer, err := initial.FetchProgress(src)
			if err != nil || buffer.Requested != tc.count || buffer.Received != 0 || buffer.BufferedBytes != 0 {
				t.Fatalf("send changed receive progress: %+v %v", buffer, err)
			}
			m, err := owner.ReadClassifiedUntil(src, callerAt)
			if err != nil || !bytes.Equal(m.UpperPayload, next) || s.out.Len() != sent || s.closes != 0 {
				t.Fatalf("send lost prefetched frame or performed extra I/O: %+v %v", m, err)
			}
			t.Logf("v%d serialized_bytes=%d count=%d deferred=%d remaining=1 receive_calls=0", tc.version, wireBytes, tc.count, 2000-tc.count)
		})
	}
}

func p71RejectAlias(owner *p2p.NileStaticTransport, source p2p.NileSyncSource, limits p2p.NileFetchLimits, until time.Time) error {
	r, err := owner.WriteInitialFetchUntil(source, limits, until)
	if r != (p2p.NileStaticFetchResult{}) || err != p2p.ErrNileStaticFetchNotPending {
		return errors.New("a callback alias bypassed the in-flight fetch gate")
	}
	return nil
}

func TestNileStaticInitialFetchPreservesStandaloneConsumption(t *testing.T) {
	for _, name := range []string{"standalone_inventory_only", "take_plan_first", "begin_fetch_in_callback"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			h := newNileInitialFixture(t)
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			reply := h.reply(2, 3)
			f := p70Fixture(t, src, h, 0, p68Wrap(0, reply))
			owner := p2p.NewNileStaticTransport()
			p70Open(t, owner, f, initial, policy, until)
			if name == "standalone_inventory_only" {
				if err := initial.ReceiveInventory(src, reply); err != nil {
					t.Fatal(err)
				}
			} else {
				p71Ready(t, owner, f, until)
			}
			if name == "take_plan_first" {
				if plan, err := initial.TakePlan(src); plan == nil || err != nil {
					t.Fatalf("standalone plan: %+v %v", plan, err)
				}
			} else if name == "begin_fetch_in_callback" {
				f.view.beforeCheck = func() {
					f.view.beforeCheck = nil
					q, err := initial.BeginFetch(src, p2p.NileFetchLimits{})
					if err != nil || q == nil || q.BatchNumber != 0 || q.Requested != 1 {
						t.Fatalf("standalone request: %+v %v", q, err)
					}
				}
			}
			trace := slices.Clone(f.stream.events)
			r, err := owner.WriteInitialFetchUntil(src, p2p.NileFetchLimits{}, until)
			p71Zero(t, r, err, p2p.ErrNileStaticFetchNotPending)
			if !slices.Equal(trace, f.stream.events) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
				t.Fatal("dedicated send touched independent stream")
			}
			switch name {
			case "standalone_inventory_only":
				if plan, err := initial.TakePlan(src); err != nil || plan == nil || plan.Anchor.ID != h.ids[2] {
					t.Fatalf("standalone inventory lost: %+v %v", plan, err)
				}
			case "begin_fetch_in_callback":
				if progress, err := initial.FetchProgress(src); err != nil || progress.Requested != 1 {
					t.Fatalf("standalone fetch lost: %+v %v", progress, err)
				}
			}
		})
	}
}

func TestNileStaticInitialFetchFailuresDoNotReplayAndAllowNewBinding(t *testing.T) {
	for _, name := range []string{"invalid_budget", "expired_attempt", "stale_after_claim", "short_write", "late_complete_write", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			now := base
			until := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			h := newNileInitialFixture(t)
			f := p70Fixture(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 1, p68Wrap(1, h.reply(2, 3)))
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			p70Open(t, owner, f, initial, policy, until)
			p71Ready(t, &alias, f, until)
			var limits p2p.NileFetchLimits
			var want error
			first := nilewire.ErrOutboundStoppedLocally
			switch name {
			case "invalid_budget":
				limits.MaxBlocks = 101
			case "expired_attempt":
				now, want = base.Add(policy.Timeout), os.ErrDeadlineExceeded
			case "stale_after_claim", "late_complete_write":
				until = base.Add(20 * time.Second)
				checks := 0
				f.view.beforeCheck = func() {
					checks++
					if name == "stale_after_claim" && checks == 3 {
						f.view.current++
					}
					if name == "late_complete_write" && checks == 4 {
						now = until
					}
				}
				want = os.ErrDeadlineExceeded
			case "short_write":
				f.fault.armed, f.fault.cutAt, f.fault.bytes = true, 2, 1
				want, first = io.ErrShortWrite, io.ErrShortWrite
			case "cancelled":
				if err := alias.StopLocally(f.src); err != first {
					t.Fatal(err)
				}
				want = first
			}
			trace, offset := slices.Clone(f.stream.events), f.stream.out.Len()
			r, err := owner.WriteInitialFetchUntil(f.src, limits, until)
			if r != (p2p.NileStaticFetchResult{}) {
				t.Fatalf("failure returned a successful send: %+v", r)
			}
			switch name {
			case "invalid_budget":
				wantNileSyncError(t, err, p2p.NileSyncInvalidPolicy, p2p.NileInspectLocalView)
			case "stale_after_claim":
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			default:
				p71Zero(t, r, err, want)
			}
			out := f.stream.out.Bytes()[offset:]
			switch name {
			case "short_write":
				if len(out) != 2 || int(out[0]) <= len(out)-1 ||
					!slices.Equal(f.stream.events[len(trace):], []string{"set", "write", "write"}) {
					t.Fatalf("wrong short write: %x %v", out, f.stream.events[len(trace):])
				}
			case "late_complete_write":
				msg, rest := p67Frame(t, out)
				if len(rest) != 0 || !slices.Equal(decodeNileFetchRequest(t, p69Payload(t, 1, msg)), [][32]byte{h.ids[3]}) {
					t.Fatal("complete-but-unconfirmed write was not the original request")
				}
			default:
				if len(out) != 0 || !slices.Equal(trace, f.stream.events) {
					t.Fatal("prewrite rejection made I/O calls")
				}
			}
			trace = slices.Clone(f.stream.events)
			r, err = alias.WriteInitialFetchUntil(f.src, limits, until)
			p71Zero(t, r, err, first)
			if !slices.Equal(trace, f.stream.events) || alias.Snapshot().Stage != nilewire.OutboundStopped {
				t.Fatal("terminal send retried")
			}
			if _, err := initial.FetchProgress(f.src); err == nil {
				t.Fatal("failed write left a receive attempt")
			}
			fresh := p70Fixture(t, p2p.NileSyncSource{Peer: "A", Connection: 102}, h, 0, p68Wrap(0, h.reply(2, 3)))
			freshUntil := now.Add(time.Minute)
			p70Open(t, owner, fresh, initial, policy, freshUntil)
			p71Ready(t, &alias, fresh, freshUntil)
			trace = slices.Clone(fresh.stream.events)
			r, err = alias.WriteInitialFetchUntil(f.src, p2p.NileFetchLimits{}, freshUntil)
			p71Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			if !slices.Equal(trace, fresh.stream.events) {
				t.Fatal("old call touched the replacement")
			}
			r, err = alias.WriteInitialFetchUntil(fresh.src, p2p.NileFetchLimits{}, freshUntil)
			if err != nil || r.Source != fresh.src || r.Requested != 1 {
				t.Fatalf("fresh binding: %+v %v", r, err)
			}
			t.Logf("%s failed_bytes=%d sticky=%v new_generation=%d", name, len(out), first, r.Source.Connection)
		})
	}
}

func TestNileStaticInitialFetchDoesNotTouchReplacementDuringClaim(t *testing.T) {
	base := time.Now()
	until := base.Add(time.Minute)
	initial := p2p.NewNileInitialSync(func() time.Time { return base })
	policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
	h := newNileInitialFixture(t)
	old := p70Fixture(t, p2p.NileSyncSource{Peer: "A", Connection: 101}, h, 0, p68Wrap(0, h.reply(2, 3)))
	fresh := p70Fixture(t, p2p.NileSyncSource{Peer: "B", Connection: 102}, h, 1, p68Wrap(1, h.reply(2, 3)))
	owner := p2p.NewNileStaticTransport()
	alias := *owner
	p70Open(t, owner, old, initial, policy, until)
	p71Ready(t, owner, old, until)
	oldTrace := slices.Clone(old.stream.events)
	var replacementTrace []string
	checks := 0
	old.view.beforeCheck = func() {
		checks++
		if checks != 2 {
			return
		}
		old.view.beforeCheck = nil
		if err := alias.StopLocally(old.src); err != nilewire.ErrOutboundStoppedLocally {
			t.Fatal(err)
		}
		p70Open(t, owner, fresh, initial, policy, until)
		p71Ready(t, owner, fresh, until)
		replacementTrace = slices.Clone(fresh.stream.events)
	}
	r, err := alias.WriteInitialFetchUntil(old.src, p2p.NileFetchLimits{}, until)
	p71Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
	if replacementTrace == nil || !slices.Equal(oldTrace, old.stream.events) ||
		!slices.Equal(replacementTrace, fresh.stream.events) {
		t.Fatal("retired operation touched old or replacement I/O")
	}
	r, err = owner.WriteInitialFetchUntil(fresh.src, p2p.NileFetchLimits{}, until)
	if err != nil || r.Source != fresh.src || r.Requested != 1 {
		t.Fatalf("replacement lost its handoff: %+v %v", r, err)
	}
}
