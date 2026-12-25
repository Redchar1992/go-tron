package nilewire

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"slices"
	"testing"
	"time"
)

type localStopFixture struct {
	handle     *OutboundTransport
	stream     *fragmentDeadlineIO
	hello      []byte
	readBytes  int
	gates      int
	clockCalls int
}

func newLocalStopFixture(t *testing.T, prefetched []byte, peerRefusal bool) *localStopFixture {
	t.Helper()
	local, target := nileOutboundFixture(1)
	hello := nileOutboundWire(local.From.NodeID, '1', 1, nileOutboundNetworkField)
	peer := nileOutboundWire(target, '2', 1, nileOutboundNetworkField)
	if peerRefusal {
		peer = append(peer, 0x18, 1) // HelloTooManyPeers, Connect.HelloMessage field #3
		peer[0] += 2
	}
	wire := append(peer, prefetched...)
	f := &localStopFixture{stream: fragmentDeadlineTestIO(wire), hello: hello, readBytes: len(wire)}
	o, err := newNileOutboundTransportForStaticPeer(f.stream, nileOutboundExample(t), local, target[:], func(h TransportHello) (bool, error) {
		f.gates++
		f.stream.events = append(f.stream.events, "gate")
		return h.From.NodeID == target && h.NetworkID == 201910292, nil
	}, time.Unix(105, 0), func() time.Time {
		f.clockCalls++
		return f.stream.now
	})
	if err != nil || o.Stage() != OutboundNew || len(f.stream.events) != 0 || f.gates != 0 || f.clockCalls != 0 {
		t.Fatalf("construction: err=%v phase=%v events=%v gates=%d", err, o.Stage(), f.stream.events, f.gates)
	}
	f.handle = o
	return f
}

func requireLocalStopAdmitted(t *testing.T, f *localStopFixture) {
	t.Helper()
	s := f.stream
	if h, err := f.handle.ExchangeHello(); err != nil || h.NetworkID != 201910292 || f.gates != 1 ||
		!slices.Equal(s.events, []string{"set", "write", "write", "read", "gate", "clear"}) ||
		!slices.Equal(s.deadlines, []time.Time{time.Unix(105, 0), {}}) ||
		s.readBytes != f.readBytes || len(s.chunks) != 0 || !bytes.Equal(s.out.Bytes(), f.hello) ||
		f.handle.Stage() != OutboundPayloads {
		t.Fatalf("setup handshake: err=%v network=%d gates=%d events=%v read=%d unread_chunks=%d written=%d",
			err, h.NetworkID, f.gates, s.events, s.readBytes, len(s.chunks), s.out.Len())
	}
}

func requireLocalStopNoIO(t *testing.T, f *localStopFixture, want error, handles ...*OutboundTransport) {
	t.Helper()
	s := f.stream
	events, written := slices.Clone(s.events), bytes.Clone(s.out.Bytes())
	deadlines, reads, writes := slices.Clone(s.deadlines), slices.Clone(s.readDeadlines), slices.Clone(s.writeDeadlines)
	clock, gates := f.clockCalls, f.gates
	readBytes, unreadChunks := s.readBytes, len(s.chunks)
	active, closes := s.active, s.closes
	for _, h := range handles {
		if got := h.StopLocally(); got != want {
			t.Fatalf("stop cause=%v want=%v", got, want)
		}
		// All operation variants, including the notification path, stay inert.
		assertSendDeadlineStopped(t, h, want)
		if peer, err := h.ExchangeHello(); peer != (TransportHello{}) || err != want {
			t.Fatalf("old HELLO cause=%v want=%v", err, want)
		}
		if m, err := h.ReadClassified(); m.Control != nil || m.UpperPayload != nil || err != want {
			t.Fatalf("old classified read result=%+v err=%v", m, err)
		}
		if again := h.StopLocally(); again != want {
			t.Fatalf("duplicate stop cause=%v want=%v", again, want)
		}
		p := h.stream
		if p.decoder != nil || p.deadlineReader != nil || p.writer != nil || p.localHello != nil ||
			p.admit != nil || p.staticPeer != nil || p.deadline != nil || p.deadlineSource != nil {
			t.Fatal("stopped shared state retained an I/O, policy or buffer reference")
		}
	}
	if !slices.Equal(s.events, events) || !bytes.Equal(s.out.Bytes(), written) ||
		!slices.Equal(s.deadlines, deadlines) || !slices.Equal(s.readDeadlines, reads) ||
		!slices.Equal(s.writeDeadlines, writes) || s.readBytes != readBytes || len(s.chunks) != unreadChunks ||
		f.clockCalls != clock || f.gates != gates || s.active != active || s.closes != closes {
		t.Fatalf("silent stop was not inert: events=%v deadlines=%v reads=%v writes=%v bytes=%d gates=%d closes=%d",
			s.events, s.deadlines, s.readDeadlines, s.writeDeadlines, s.out.Len(), f.gates, s.closes)
	}
	t.Logf("events_before_stop=%v bytes_written=%d bytes_read=%d setters=%d reads=%d writes=%d gates=%d; stop_delta bytes=0 reads=0 writes=0 setters=0 clock=0 gates=0 closes=0 deliveries=0 cause=%v",
		events, len(written), readBytes, len(deadlines), len(reads), len(writes), gates, want)
}

func TestOutboundStopLocallyBeforeHello(t *testing.T) {
	f := newLocalStopFixture(t, nil, false)
	alias := *f.handle
	// Stop through a copy before either handle has started the handshake.
	requireLocalStopNoIO(t, f, ErrOutboundStoppedLocally, &alias, f.handle)
	if len(f.stream.events) != 0 || f.stream.out.Len() != 0 || f.gates != 0 || len(f.stream.chunks) != 1 {
		t.Fatal("withdrawn target reached the wire")
	}
}

func TestOutboundStopLocallyDiscardsPrefetchForEveryAlias(t *testing.T) {
	prefetch := []byte{5, 0x12, 3, 0x20, 1, 2}
	f := newLocalStopFixture(t, prefetch, false)
	before := *f.handle
	requireLocalStopAdmitted(t, f)
	after := *f.handle
	// The raw stream is empty because the same read prefetched all six
	// bytes. Alternating old/new copies cannot use the retained decoder.
	requireLocalStopNoIO(t, f, ErrOutboundStoppedLocally, &after, &before, f.handle, &after)
	if f.stream.out.Len() != len(f.hello) || f.stream.closes != 0 {
		t.Fatalf("sent a notification or closed the stream: bytes=%d closes=%d", f.stream.out.Len(), f.stream.closes)
	}
	t.Logf("handshake_wire_sha256=%x prefetched_bytes=%d discarded_without_delivery=true", sha256.Sum256(f.hello), len(prefetch))

	fresh := newLocalStopFixture(t, prefetch, false)
	requireLocalStopAdmitted(t, fresh)
	if msg, err := fresh.handle.ReadClassifiedUntil(time.Unix(110, 0)); err != nil ||
		msg.Control != nil || !bytes.Equal(msg.UpperPayload, []byte{0x20, 1, 2}) || fresh.gates != 1 ||
		len(fresh.stream.readDeadlines) != 1 {
		t.Fatalf("fresh admitted stream: %+v err=%v gates=%d", msg, err, fresh.gates)
	}
	t.Log("fresh stream: external admission=1, prefetched delivery=200102")
}

func TestOutboundStopLocallyPreservesFirstCause(t *testing.T) {
	upper := []byte{5, 0x12, 3, 0x20, 1, 2}
	notice := []byte{5, 0x12, 3, 0xfb, 8, 15}
	for _, tc := range []struct {
		name     string
		prefetch []byte
		refusal  bool
		want     error
		prepare  func(*testing.T, *localStopFixture) error
	}{
		{"remote_disconnect", append([]byte{5, 0x12, 3, 0xfb, 8, 7}, upper...), false, ErrTransportDisconnected,
			func(t *testing.T, f *localStopFixture) error {
				requireLocalStopAdmitted(t, f)
				p, err := f.handle.ReadPayload()
				var peer TransportDisconnectError
				if p != nil || !errors.As(err, &peer) || !peer.HasReason || peer.Reason != 7 {
					t.Fatalf("missing peer reason: payload=%x err=%v", p, err)
				}
				return err
			}},
		{"remote_refusal", upper, true, nil, func(t *testing.T, f *localStopFixture) error {
			h, err := f.handle.ExchangeHello()
			var peer *HelloRefusedError
			if h != (TransportHello{}) || !errors.As(err, &peer) || peer.Code != HelloTooManyPeers || f.gates != 0 {
				t.Fatalf("missing remote refusal or invoked admission: err=%v gates=%d", err, f.gates)
			}
			return err
		}},
		{"local_notification", upper, false, ErrOutboundDisconnectRequested,
			func(t *testing.T, f *localStopFixture) error {
				requireLocalStopAdmitted(t, f)
				before := len(f.stream.deadlines)
				if err := f.handle.RequestDisconnectUntil(time.Unix(110, 0)); err != nil ||
					!bytes.Equal(f.stream.out.Bytes()[len(f.hello):], notice) || len(f.stream.deadlines) != before+2 {
					t.Fatalf("active notification changed: err=%v wire=%x set_calls=%d",
						err, f.stream.out.Bytes()[len(f.hello):], len(f.stream.deadlines)-before)
				}
				return ErrOutboundDisconnectRequested
			}},
		{"handshake_timeout", upper, false, os.ErrDeadlineExceeded,
			func(t *testing.T, f *localStopFixture) error {
				f.stream.writeCut = 1
				_, err := f.handle.ExchangeHello()
				if f.gates != 0 || f.stream.out.Len() != 1 || f.stream.lateCalls != 0 {
					t.Fatalf("unexpected timeout boundary: gates=%d written=%d late_calls=%d", f.gates, f.stream.out.Len(), f.stream.lateCalls)
				}
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLocalStopFixture(t, tc.prefetch, tc.refusal)
			alias := *f.handle
			cause := tc.prepare(t, f)
			if cause == nil || (tc.want != nil && !errors.Is(cause, tc.want)) || cause == ErrOutboundStoppedLocally || f.stream.closes != 0 {
				t.Fatalf("bad initial terminal cause: %v want %v", cause, tc.want)
			}
			requireLocalStopNoIO(t, f, cause, &alias, f.handle, &alias)
		})
	}
}

func TestOutboundStopLocallyOnNilAndZeroIsUninitialized(t *testing.T) {
	var nilHandle *OutboundTransport
	var zero OutboundTransport
	for _, h := range []*OutboundTransport{nilHandle, &zero} {
		for range 2 {
			if got := h.StopLocally(); got != ErrOutboundOrder || h.Stage() != OutboundUninitialized {
				t.Fatalf("uninitialized stop: err=%v stage=%v", got, h.Stage())
			}
		}
	}
}
