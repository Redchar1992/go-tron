package p2p_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/golang/snappy"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func p67Frame(t *testing.T, b []byte) (body, rest []byte) {
	t.Helper()
	size, n := binary.Uvarint(b)
	if n <= 0 || size == 0 || size > uint64(len(b)-n) {
		t.Fatalf("incomplete frame: n=%d size=%d available=%d", n, size, len(b))
	}
	i := n + int(size)
	return b[n:i], b[i:]
}

func p67Fixture(t *testing.T, version byte, cached []byte) *staticTransportFixture {
	t.Helper()
	id := [64]byte{2}
	f := newStaticTransportFixture(t, id, id, nil)
	f.local.Version = int32(version)
	f.local.Timestamp = localHelloStartMillis
	f.local.From.IPv6 = "2001:db8::9"
	// Independently assemble the complete expected transport HELLO. Its
	// endpoint field numbers differ from the application's only in the
	// surrounding Hello schema. No nilewire encoder is used.
	ep := []byte{0x0a, 9}
	ep = append(ep, "192.0.2.1"...)
	ep = append(ep, 0x10, 42, 0x1a, 64)
	ep = append(ep, f.local.From.NodeID[:]...)
	ep = append(ep, 0x22, byte(len(f.local.From.IPv6)))
	ep = append(ep, f.local.From.IPv6...)
	hello := append([]byte{0xfd, 0x0a, byte(len(ep))}, ep...)
	hello = append(hello, 0x10, 0x94, 0xd0, 0xa3, 0x60, 0x20)
	hello = binary.AppendUvarint(hello, uint64(localHelloStartMillis))
	if version != 0 {
		hello = append(hello, 0x28, version)
	}
	f.hello = append(binary.AppendUvarint(nil, uint64(len(hello))), hello...)

	peer := staticTransportHELLO(id, '2') // distinct endpoint, ID, timestamp
	if version == 0 {
		peer = peer[:len(peer)-2]
		peer[0] -= 2
	}
	input := append(peer, cached...)
	f.stream.in.Reset(input)
	f.wantEnd = len(input)
	return f
}

func TestNileStaticApplicationHelloWritesOneFrameAndKeepsPairedAttempt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		cached  []byte
		budget  time.Duration
	}{
		{"v0_sync_deadline_wins", 0, []byte{2, 0x22, 0xc0}, time.Minute},
		{"v1_call_deadline_wins", 1, []byte{4, 0x12, 2, 0x22, 0xc0}, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			base := time.Now()
			helloAt, until := base.Add(time.Minute), base.Add(tc.budget)
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			history := newNileInitialFixture(t)
			view := newLocalHelloView(history.ids, 0, 1, 2)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			f := p67Fixture(t, tc.version, tc.cached)
			local := f.local
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if err := f.bind(owner, src, helloAt); err != nil {
				t.Fatal(err)
			}
			for _, wrong := range []p2p.NileSyncSource{
				{Peer: "B", Connection: 101}, {Peer: "A", Connection: 102},
			} {
				if err := alias.WriteApplicationHelloUntil(wrong, initial, view, policy, until); err != p2p.ErrNileStaticTransportWrongSource {
					t.Fatalf("wrong binding: %v", err)
				}
			}
			if err := owner.WriteApplicationHelloUntil(src, initial, view, policy, until); err != nilewire.ErrOutboundOrder ||
				len(view.reads) != 0 || owner.Snapshot().Stage != nilewire.OutboundNew {
				t.Fatalf("unadmitted application write: err=%v reads=%v", err, view.reads)
			}
			f.assertUntouched(t)
			f.local.Timestamp = 23
			f.local.From.IPv4, f.local.From.NodeID = "192.0.2.55", [64]byte{5}
			requireStaticTransportExchange(t, &alias, src, f, helloAt)
			if err := alias.WriteApplicationHelloUntil(src, initial, view, policy, time.Time{}); err != nilewire.ErrOutboundWriteDeadlineRequired ||
				len(view.reads) != 0 || !bytes.Equal(f.stream.out.Bytes(), f.hello) {
				t.Fatalf("zero deadline entered application write: %v", err)
			}
			if err := owner.WriteApplicationHelloUntil(src, initial, view, policy, until); err != nil {
				t.Fatal(err)
			}
			s := f.stream
			transport, next := p67Frame(t, s.out.Bytes())
			codec, rest := p67Frame(t, next)
			if len(rest) != 0 || transport[0] != 0xfd || !bytes.Equal(transport, f.hello[1:]) {
				t.Fatalf("transport/application sequence is not two frames: first=%x rest=%x", transport, rest)
			}
			app := codec
			var codecType uint64
			if tc.version == 1 {
				fields := readHelloWire(t, codec)
				codecType, app = fields.num[1], fields.raw[2]
				if len(fields.raw) != 1 || len(app) == 0 || codecType > 1 {
					t.Fatalf("wrong v1 envelope fields: %+v", fields)
				}
				if codecType == 1 {
					var err error
					app, err = snappy.Decode(nil, app)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			ep := p2p.NileHelloEndpoint{IPv4: local.From.IPv4, IPv6: local.From.IPv6, Port: int(local.From.Port), NodeID: local.From.NodeID[:]}
			requireLocalHelloWire(t, app, ep, history.ids, 0, 1, 2)
			gotSent := bytes.Clone(s.out.Bytes())
			wantDeadline := base.Add(policy.Timeout)
			if until.Before(wantDeadline) {
				wantDeadline = until
			}
			writerTrace := []string{"set", "write", "write", "clear"}
			if !slices.Equal(s.deadlines, []time.Time{helloAt, {}, wantDeadline, {}}) ||
				!slices.Equal(s.events[6:], writerTrace) || f.gates != 1 {
				t.Fatalf("deadline/write budget: trace=%v sets=%v gates=%d", s.events, s.deadlines, f.gates)
			}
			provenReads := slices.Clone(view.reads)
			for _, x := range []*p2p.NileInitialSync{initial, p2p.NewNileInitialSync(nil)} {
				if err := alias.WriteApplicationHelloUntil(src, x, view, policy, until); err != p2p.ErrNileStaticApplicationHelloUsed ||
					!bytes.Equal(s.out.Bytes(), gotSent) || !slices.Equal(s.events[6:], writerTrace) || !slices.Equal(view.reads, provenReads) {
					t.Fatalf("duplicate via alias: err=%v trace=%v", err, s.events)
				}
			}
			upper, err := alias.ReadClassifiedUntil(src, until)
			if err != nil || !bytes.Equal(upper.UpperPayload, []byte{0x22, 0xc0}) ||
				!slices.Equal(s.events[10:], []string{"set", "clear"}) || !bytes.Equal(s.out.Bytes(), gotSent) {
				t.Fatalf("cached upper: %+v err=%v trace=%v", upper, err, s.events)
			}
			req, err := initial.ReceivePeerHello(src, history.hello)
			if err != nil || req == nil || req.Source != src || req.ViewRevision != view.local.Revision ||
				!slices.Equal(decodeNileSummary(t, req.Message), []p2p.NileChainPoint{view.local.Solid, view.local.Head}) {
				t.Fatalf("paired attempt lost after send: request=%+v err=%v", req, err)
			}
			t.Logf("transport=fd app=20 version=%d codec=%d local_ms=%d app_window=%s writes=2 cached=22c0 paired_rev=%d",
				tc.version, codecType, local.Timestamp, wantDeadline.Sub(base), req.ViewRevision)
		})
	}
}

func TestNileStaticApplicationHelloFailsClosedAndRecovers(t *testing.T) {
	for _, name := range []string{"missing_body", "stale_take", "stale_last_check", "call_deadline", "attempt_deadline", "partial_write"} {
		t.Run(name, func(t *testing.T) {
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			next := p2p.NileSyncSource{Peer: "A", Connection: 102}
			now := time.Now()
			helloAt, until := now.Add(time.Minute), now.Add(30*time.Second)
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			history := newNileInitialFixture(t)
			view := newLocalHelloView(history.ids, 0, 1, 2)
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			f := p67Fixture(t, 1, []byte{4, 0x12, 2, 0x22, 0xc0})
			s := &staticNotifyFault{staticTransportMemory: f.stream}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if err := owner.Bind(src, s, f.cfg, f.local, f.wantID[:], func(h nilewire.TransportHello) (bool, error) {
				f.gates++
				s.events = append(s.events, "gate")
				return h.From.NodeID == f.wantID, nil
			}, helloAt); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, &alias, src, f, helloAt)
			var wantDirect error
			var wantReason p2p.NileAdmissionReason
			wantAction := p2p.NileInspectLocalView
			var wantSync p2p.NileSyncReason
			var wantTrace []string
			changes := 0
			switch name {
			case "missing_body":
				view.bodies[2] = false
				wantReason = p2p.NileMissingHistory
			case "stale_take", "stale_last_check":
				view.beforeCheck = func() {
					changes++
					if changes == 2 && name == "stale_take" || changes == 3 && name == "stale_last_check" {
						view.current++
					}
				}
				wantReason = p2p.NileStaleLocalView
				wantAction = p2p.NileRefreshLocalView
			case "call_deadline":
				view.beforeCheck = func() { now = until }
				wantDirect = os.ErrDeadlineExceeded
			case "attempt_deadline":
				view.beforeCheck = func() { now = helloAt }
				wantSync = p2p.NileSyncTimedOut
			case "partial_write":
				s.armed, s.cutAt, s.bytes = true, 2, 1
				wantDirect, wantTrace = io.ErrShortWrite, []string{"set", "write", "write"}
			}
			err := owner.WriteApplicationHelloUntil(src, initial, view, policy, until)
			switch {
			case wantReason != "":
				wantNileViewError(t, err, wantReason, wantAction)
			case wantSync != "":
				wantNileSyncError(t, err, wantSync, p2p.NileOpenFreshConnection)
			case err != wantDirect:
				t.Fatalf("failure cause=%v want=%v", err, wantDirect)
			}
			sent := bytes.Clone(s.out.Bytes()[len(f.hello):])
			if !slices.Equal(s.events[6:], wantTrace) || alias.Snapshot().Stage != nilewire.OutboundStopped ||
				(name == "partial_write" && len(sent) < 2) || (name != "partial_write" && len(sent) != 0) || s.closes != 0 {
				t.Fatalf("failure trace=%v sent=%x stage=%v", s.events, sent, alias.Snapshot().Stage)
			}
			if name == "partial_write" {
				size, n := binary.Uvarint(sent)
				if n <= 0 || len(sent) != n+1 || uint64(len(sent)-n) >= size {
					t.Fatalf("partial wire could be mistaken for a complete application frame: %x", sent)
				}
			}
			terminal := nilewire.ErrOutboundStoppedLocally
			if name == "partial_write" {
				terminal = io.ErrShortWrite
			}
			if err := alias.WriteApplicationHelloUntil(src, initial, view, policy, until); err != terminal {
				t.Fatalf("alias lost terminal cause: %v", err)
			}
			if m, err := owner.ReadClassifiedUntil(src, helloAt); err != terminal || m.UpperPayload != nil {
				t.Fatalf("stopped flow leaked prefetch: %+v %v", m, err)
			}
			if req, err := initial.ReceivePeerHello(src, history.hello); req != nil {
				t.Fatalf("failed write left peer HELLO acceptable: %+v", req)
			} else {
				wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			}
			t.Logf("generation=101 trace=%v application_bytes=%x err=%v terminal=%v no_retry_or_cache_delivery", s.events[6:], sent, err, terminal)
			fresh := p67Fixture(t, 1, nil)
			at := now.Add(time.Minute)
			if err := fresh.bind(&alias, next, at); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, owner, next, fresh, at)
			good := newLocalHelloView(history.ids, 0, 1, 2)
			if err := alias.WriteApplicationHelloUntil(src, initial, good, policy, at); err != p2p.ErrNileStaticTransportWrongSource ||
				len(good.reads) != 0 || !bytes.Equal(fresh.stream.out.Bytes(), fresh.hello) {
				t.Fatalf("old application attempt touched new flow: %v", err)
			}
			if err := owner.WriteApplicationHelloUntil(next, initial, good, policy, at); err != nil {
				t.Fatal(err)
			}
			if req, err := initial.ReceivePeerHello(next, history.hello); err != nil || req == nil || req.Source != next {
				t.Fatalf("recovered generation lost paired attempt: %+v err=%v", req, err)
			}
			t.Log("generation=102 independent bind and application HELLO recovered")
		})
	}
}

func TestNileStaticApplicationHelloDoesNotAbandonReselectedAttempt(t *testing.T) {
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	next := p2p.NileSyncSource{Peer: "B", Connection: 102}
	at := time.Now().Add(time.Minute)
	h := newNileInitialFixture(t)
	view, fresh := newLocalHelloView(h.ids, 0, 1, 2), newLocalHelloView(h.ids, 0, 1, 2)
	initial := p2p.NewNileInitialSync(nil)
	policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: time.Minute}
	f := p67Fixture(t, 1, nil)
	owner := p2p.NewNileStaticTransport()
	if err := f.bind(owner, src, at); err != nil {
		t.Fatal(err)
	}
	requireStaticTransportExchange(t, owner, src, f, at)
	checks := 0
	view.beforeCheck = func() {
		checks++
		if checks == 3 {
			if err := initial.PrepareLocalHello(next, fresh, localHelloFixtureEndpoint(), localHelloStartMillis, policy); err != nil {
				t.Fatal(err)
			}
		}
	}
	wantNileSyncError(t, owner.WriteApplicationHelloUntil(src, initial, view, policy, at), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if !bytes.Equal(f.stream.out.Bytes(), f.hello) || len(f.stream.events) != 6 {
		t.Fatalf("old handoff wrote after reselection: %v", f.stream.events)
	}
	if nextHello, err := initial.TakeLocalHello(next); err != nil || nextHello == nil || nextHello.Source != next {
		t.Fatalf("new sync attempt was abandoned: %+v %v", nextHello, err)
	}
}
