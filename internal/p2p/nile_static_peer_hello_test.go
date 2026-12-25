package p2p_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func p68Bytes(b []byte, field protowire.Number, value []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(b, field, protowire.BytesType), value)
}

func p68Varint(b []byte, field protowire.Number, n uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(b, field, protowire.VarintType), n)
}

// Independent application fixture, using real local block IDs and a
// deliberately synthetic peer endpoint. No production Hello encoder.
func p68App(ids [4][32]byte, id []byte, network uint64) []byte {
	b := []byte{0x20}
	if id != nil {
		ep := p68Bytes(nil, 1, []byte("192.0.2.2"))
		ep = p68Varint(ep, 2, 42)
		ep = p68Bytes(ep, 3, id)
		b = p68Bytes(b, 1, ep)
	}
	b = p68Varint(b, 2, network)
	for i, h := range []int{0, 2, 3} {
		point := p68Bytes(nil, 1, ids[h][:])
		if h != 0 {
			point = p68Varint(point, 2, uint64(h))
		}
		b = p68Bytes(b, protowire.Number(4+i), point)
	}
	return b
}

func p68Wrap(version byte, messages ...[]byte) []byte {
	var frames []byte
	for _, m := range messages {
		if version != 0 {
			m = p68Bytes(nil, 2, m) // version 1, uncompressed enum default
		}
		frames = append(binary.AppendUvarint(frames, uint64(len(m))), m...)
	}
	return frames
}

type p68Stream struct {
	*staticTransportMemory
	chunk int
	fault error
}

func (s *p68Stream) Read(b []byte) (int, error) {
	if s.fault != nil {
		s.events = append(s.events, "read")
		return 0, s.fault
	}
	if s.chunk > 0 && len(b) > s.chunk {
		b = b[:s.chunk]
	}
	return s.staticTransportMemory.Read(b)
}

func p68Bind(t *testing.T, owner *p2p.NileStaticTransport, src p2p.NileSyncSource, f *staticTransportFixture, s *p68Stream, until time.Time) {
	t.Helper()
	err := owner.Bind(src, s, f.cfg, f.local, f.wantID[:], func(h nilewire.TransportHello) (bool, error) {
		f.gates++
		s.events = append(s.events, "gate")
		return h.From.NodeID == f.wantID && bytes.Equal(s.out.Bytes(), f.hello), nil
	}, until)
	if err != nil {
		t.Fatal(err)
	}
}

func p68Send(t *testing.T, owner *p2p.NileStaticTransport, src p2p.NileSyncSource, f *staticTransportFixture,
	initial *p2p.NileInitialSync, view *localHelloViewFixture, policy p2p.NileSyncPolicy, until time.Time) {
	t.Helper()
	peer, err := owner.ExchangeHello(src)
	if err != nil || peer.From.NodeID != f.wantID || f.gates != 1 {
		t.Fatalf("transport HELLO: gates=%d err=%v", f.gates, err)
	}
	if err := owner.WriteApplicationHelloUntil(src, initial, view, policy, until); err != nil {
		t.Fatal(err)
	}
}

func p68Zero(t *testing.T, result p2p.NileStaticPeerHelloResult, err, want error) {
	t.Helper()
	if result != (p2p.NileStaticPeerHelloResult{}) || !errors.Is(err, want) {
		t.Fatalf("result=%+v err=%v want=%v", result, err, want)
	}
}

func TestNileStaticPeerHelloReadsOneFrameAndReturnsUnsentSummary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		chunk   int
	}{
		{"v0_coalesced", 0, 0},
		{"v1_bytewise", 1, 1},
		{"v1_coalesced", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}
			src := p2p.NileSyncSource{Peer: "local alias, not the wire ID", Connection: 101}
			h := newNileInitialFixture(t)
			view := newLocalHelloView(h.ids, 0, 1, 2)
			nid := [64]byte{2}
			app := p68App(h.ids, nid[:], 201910292)
			f := p67Fixture(t, tc.version, p68Wrap(tc.version,
				[]byte{0xff, 8, 1}, []byte{0xfe, 8, 2}, app, app, []byte{0x22, 0xc0}))
			s := &p68Stream{staticTransportMemory: f.stream, chunk: tc.chunk}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			until := base.Add(time.Minute)
			p68Bind(t, owner, src, f, s, until)
			r, err := alias.ReadPeerApplicationHelloUntil(src, until)
			p68Zero(t, r, err, p2p.ErrNileStaticPeerHelloNotPending)
			f.assertUntouched(t)

			peer, err := owner.ExchangeHello(src)
			if err != nil || peer.From.NodeID != nid {
				t.Fatalf("transport peer: err=%v", err)
			}
			peer.From.NodeID[63] = 1 // returned value cannot rewrite admitted ID
			trace := slices.Clone(s.events)
			r, err = alias.ReadPeerApplicationHelloUntil(src, until)
			p68Zero(t, r, err, p2p.ErrNileStaticPeerHelloNotPending)
			if !slices.Equal(trace, s.events) {
				t.Fatal("read before local application HELLO")
			}
			if err := alias.WriteApplicationHelloUntil(src, initial, view, policy, until); err != nil {
				t.Fatal(err)
			}
			decoy := p2p.NewNileInitialSync(func() time.Time { return base })
			if err := owner.WriteApplicationHelloUntil(src, decoy, view, policy, until); err != p2p.ErrNileStaticApplicationHelloUsed {
				t.Fatalf("allowed second initial instance on same binding: %v", err)
			}
			written := bytes.Clone(s.out.Bytes())
			first, rest := p67Frame(t, written)
			_, rest = p67Frame(t, rest)
			if first[0] != 0xfd || len(rest) != 0 {
				t.Fatal("expected transport HELLO and one application frame")
			}
			trace = slices.Clone(s.events)
			r, err = owner.ReadPeerApplicationHelloUntil(p2p.NileSyncSource{Peer: src.Peer, Connection: 100}, until)
			p68Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			r, err = owner.ReadPeerApplicationHelloUntil(src, time.Time{})
			p68Zero(t, r, err, nilewire.ErrOutboundReadDeadlineRequired)
			if !slices.Equal(trace, s.events) {
				t.Fatal("bad call touched source")
			}
			wantViewTrace := slices.Clone(view.reads)
			pinned := "revision:" + strconv.FormatUint(view.local.Revision, 10)
			for j, kind := range []nilewire.TransportControlKind{nilewire.TransportPing, nilewire.TransportPong} {
				r, err = alias.ReadPeerApplicationHelloUntil(src, until)
				if err != nil || r.Summary != nil || r.KeepAlive == nil ||
					r.KeepAlive.Kind != kind || r.KeepAlive.TimestampMillis != int64(j+1) {
					t.Fatalf("control %d: %+v err=%v", j, r, err)
				}
				wantViewTrace = append(wantViewTrace, pinned, pinned)
				if !slices.Equal(view.reads, wantViewTrace) {
					t.Fatalf("control %d view trace: got %v, want prefix and two pinned checks %v", j, view.reads, wantViewTrace)
				}
			}
			earlier := base.Add(30 * time.Second)
			r, err = owner.ReadPeerApplicationHelloUntil(src, earlier)
			if err != nil || r.KeepAlive != nil || r.Summary == nil ||
				r.Summary.Source != src || r.Summary.ViewRevision != view.local.Revision ||
				!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{view.local.Solid, view.local.Head}) {
				t.Fatalf("summary: %+v err=%v", r, err)
			}
			attemptAt := base.Add(policy.Timeout)
			if !slices.Equal(s.deadlines[4:], []time.Time{attemptAt, {}, attemptAt, {}, earlier, {}}) {
				t.Fatalf("read deadlines: %v", s.deadlines)
			}
			reads := 0
			for _, ev := range s.events[len(trace):] {
				if ev == "read" {
					reads++
				}
			}
			wantReads := 0
			if tc.chunk == 1 {
				wantReads = len(p68Wrap(tc.version, []byte{0xff, 8, 1}, []byte{0xfe, 8, 2}, app))
			}
			trace = slices.Clone(s.events)
			r, err = alias.ReadPeerApplicationHelloUntil(src, until)
			p68Zero(t, r, err, p2p.ErrNileStaticPeerHelloNotPending)
			if !slices.Equal(trace, s.events) || reads != wantReads {
				t.Fatalf("duplicate read or lost frame boundary: reads=%d want=%d", reads, wantReads)
			}
			dup, err := alias.ReadClassifiedUntil(src, until)
			if err != nil || !bytes.Equal(dup.UpperPayload, app) {
				t.Fatalf("the dedicated call consumed the next frame: err=%v", err)
			}
			next, err := owner.ReadClassifiedUntil(src, until)
			if err != nil || !bytes.Equal(next.UpperPayload, []byte{0x22, 0xc0}) ||
				!bytes.Equal(s.out.Bytes(), written) || s.closes != 0 {
				t.Fatalf("cache or unsolicited output: err=%v", err)
			}
			got, err := initial.TakePlan(src)
			if got != nil || err == nil {
				t.Fatal("read supplied a download plan without inventory")
			}
			// The rejected duplicate did not abandon the already handed-off summary.
			if err := initial.ReceiveInventory(src, h.reply(2, 3)); err != nil {
				t.Fatal(err)
			}
			t.Logf("version=%d read_calls=%d controls=2 summary=1 anchors=[1,2] additional_writes=0", tc.version, reads)
		})
	}
}

func TestNileStaticPeerHelloReselectionDuringViewCheckDoesNotAffectNewBinding(t *testing.T) {
	base := time.Now()
	deadline := base.Add(time.Minute)
	initial := p2p.NewNileInitialSync(func() time.Time { return base })
	policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}
	oldSrc := p2p.NileSyncSource{Peer: "A", Connection: 101}
	newSrc := p2p.NileSyncSource{Peer: "B", Connection: 102}
	h := newNileInitialFixture(t)
	oldView, newView := newLocalHelloView(h.ids, 0, 1, 2), newLocalHelloView(h.ids, 0, 1, 2)
	nid := [64]byte{2}
	app := p68App(h.ids, nid[:], 201910292)
	old := p67Fixture(t, 0, p68Wrap(0, app, []byte{0x22, 0xc0}))
	fresh := p67Fixture(t, 1, p68Wrap(1, app, []byte{0x23, 0xc0}))
	owner := p2p.NewNileStaticTransport()
	alias := *owner
	p68Bind(t, owner, oldSrc, old, &p68Stream{staticTransportMemory: old.stream}, deadline)
	p68Send(t, owner, oldSrc, old, initial, oldView, policy, deadline)
	var freshTrace []string
	var freshWritten []byte
	oldView.beforeCheck = func() {
		oldView.beforeCheck = nil
		if got := owner.StopLocally(oldSrc); got != nilewire.ErrOutboundStoppedLocally {
			t.Fatal(got)
		}
		p68Bind(t, owner, newSrc, fresh, &p68Stream{staticTransportMemory: fresh.stream}, deadline)
		p68Send(t, owner, newSrc, fresh, initial, newView, policy, deadline)
		freshTrace, freshWritten = slices.Clone(fresh.stream.events), bytes.Clone(fresh.stream.out.Bytes())
	}
	oldWritten := bytes.Clone(old.stream.out.Bytes())
	result, err := alias.ReadPeerApplicationHelloUntil(oldSrc, deadline)
	if result != (p2p.NileStaticPeerHelloResult{}) || err == nil || freshTrace == nil ||
		!bytes.Equal(old.stream.out.Bytes(), oldWritten) || !slices.Equal(freshTrace, fresh.stream.events) ||
		!bytes.Equal(freshWritten, fresh.stream.out.Bytes()) || alias.Snapshot().Stage != nilewire.OutboundPayloads {
		t.Fatalf("retired operation escaped or affected replacement: %+v %v", result, err)
	}
	result, err = alias.ReadPeerApplicationHelloUntil(oldSrc, deadline)
	p68Zero(t, result, err, p2p.ErrNileStaticTransportWrongSource)
	result, err = alias.ReadPeerApplicationHelloUntil(newSrc, deadline)
	if err != nil || result.Summary == nil || result.Summary.Source != newSrc {
		t.Fatalf("fresh pending attempt lost: %+v %v", result, err)
	}
	t.Log("old view callback moved to generation 102; old read emitted no summary or extra writes, fresh summary source=B/102")
}

func TestNileStaticPeerHelloStopsOnRejectionAndRecovers(t *testing.T) {
	for _, name := range []string{"last_ID_byte", "no_From", "no_NodeId", "bad_endpoint", "signed", "unknown_extension",
		"wrong_network", "wrong_genesis", "wrong_type", "status", "malformed", "oversize",
		"expired_prefetch", "half_frame", "read_error", "bad_ping", "stale", "late_summary"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			now := base
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			next := p2p.NileSyncSource{Peer: "A", Connection: 102}
			h := newNileInitialFixture(t)
			view := newLocalHelloView(h.ids, 0, 1, 2)
			nid := [64]byte{2}
			app := p68App(h.ids, nid[:], 201910292)
			want := p2p.ErrNileStaticPeerHelloUnsupported
			wireCause := nilewire.ErrOutboundStoppedLocally
			switch name {
			case "last_ID_byte":
				wrong := nid
				wrong[63] = 1
				app, want = p68App(h.ids, wrong[:], 201910292), p2p.ErrNileStaticPeerHelloIdentity
			case "no_From":
				app = p68App(h.ids, nil, 201910292)
			case "no_NodeId":
				app = p68App(h.ids, []byte{}, 201910292)
			case "bad_endpoint":
				app = p68Bytes(app, 1, p68Varint(nil, 2, 65536))
			case "signed":
				app = p68Bytes(app, 8, []byte{1})
			case "unknown_extension":
				app = p68Bytes(app, 31, []byte{1})
			case "wrong_network":
				app = p68App(h.ids, nid[:], 11111)
			case "wrong_genesis":
				bad := h.ids
				bad[0][31] ^= 1
				app = p68App(bad, nid[:], 201910292)
			case "wrong_type":
				app, want = []byte{0x22, 0xc0}, p2p.ErrNileStaticPeerHelloFrame
			case "status":
				app, want = []byte{0xfc, 8, 1}, p2p.ErrNileStaticPeerHelloFrame
			case "malformed":
				app, want = []byte{0x20, 0x0a, 0x03, 0x01}, p2p.ErrNileStaticPeerHelloFrame
			case "oversize":
				app, want = append(app, make([]byte, p2p.NileHelloLimit)...), p2p.ErrNileStaticPeerHelloFrame
			case "expired_prefetch", "late_summary":
				want = os.ErrDeadlineExceeded
			case "half_frame":
				want, wireCause = io.ErrUnexpectedEOF, io.ErrUnexpectedEOF
			case "bad_ping":
				app = []byte{0xff, 8, 0}
				want, wireCause = nilewire.ErrTransportKeepAliveTimestamp, nilewire.ErrTransportKeepAliveTimestamp
			}
			in := p68Wrap(1, app, []byte{0x23, 0xc0})
			if name == "half_frame" {
				in = p68Wrap(1, app)
				in = in[:len(in)-1]
			} else if name == "read_error" {
				in = nil
			}
			f := p67Fixture(t, 1, in)
			s := &p68Stream{staticTransportMemory: f.stream}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			callUntil := base.Add(20 * time.Second)
			p68Bind(t, owner, src, f, s, base.Add(time.Minute))
			p68Send(t, owner, src, f, initial, view, policy, callUntil)
			if name == "expired_prefetch" {
				now = base.Add(policy.Timeout)
				callUntil = base.Add(time.Minute)
			} else if name == "stale" {
				view.current++
			} else if name == "late_summary" {
				view.beforeCheck = func() { now = callUntil }
			} else if name == "read_error" {
				s.fault = errors.New("test: failed reading inbound frame")
				want, wireCause = s.fault, s.fault
			}
			written, trace := bytes.Clone(s.out.Bytes()), slices.Clone(s.events)
			result, err := alias.ReadPeerApplicationHelloUntil(src, callUntil)
			if result != (p2p.NileStaticPeerHelloResult{}) {
				t.Fatalf("unexpected result after failure: %+v", result)
			}
			switch name {
			case "wrong_network", "wrong_genesis":
				wantNileViewError(t, err, p2p.NileInvalidHello, p2p.NileSelectAnotherPeer)
			case "stale":
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			default:
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			}
			if name == "expired_prefetch" && !slices.Equal(trace, s.events) {
				t.Fatal("expired attempt touched the prefetched frame")
			}
			failed := slices.Clone(s.events)
			result, err = owner.ReadPeerApplicationHelloUntil(src, callUntil)
			p68Zero(t, result, err, wireCause)
			if m, err := owner.ReadClassifiedUntil(src, callUntil); m.UpperPayload != nil || !errors.Is(err, wireCause) {
				t.Fatalf("stopped flow delivered another frame: %+v %v", m, err)
			}
			if !slices.Equal(failed, s.events) || !bytes.Equal(s.out.Bytes(), written) || owner.Snapshot().Stage != nilewire.OutboundStopped {
				t.Fatal("failure retried, wrote, or did not retire")
			}
			if err := initial.ReceiveInventory(src, h.reply(2, 3)); err == nil {
				t.Fatal("rejected or expired exchange still accepts inventory")
			}

			now = base
			clean := p67Fixture(t, 0, p68Wrap(0, p68App(h.ids, nid[:], 201910292)))
			p68Bind(t, owner, next, clean, &p68Stream{staticTransportMemory: clean.stream}, base.Add(time.Minute))
			p68Send(t, owner, next, clean, initial, newLocalHelloView(h.ids, 0, 1, 2), policy, base.Add(time.Minute))
			higher := slices.Clone(clean.stream.events)
			result, err = alias.ReadPeerApplicationHelloUntil(src, base.Add(time.Minute))
			p68Zero(t, result, err, p2p.ErrNileStaticTransportWrongSource)
			if !slices.Equal(higher, clean.stream.events) {
				t.Fatal("old call touched new binding")
			}
			result, err = alias.ReadPeerApplicationHelloUntil(next, base.Add(time.Minute))
			if err != nil || result.Summary == nil || result.Summary.Source != next {
				t.Fatalf("new generation: %+v err=%v", result, err)
			}
			t.Logf("%s retired generation 101; wire_cause=%v; fresh generation 102 summary only", name, wireCause)
		})
	}
}
