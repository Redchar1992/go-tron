package nilewire

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type upperWriteTestFlow struct {
	o          *OutboundTransport
	stream     *fragmentDeadlineIO
	gates      int
	clockCalls int
	inputBytes int
}

func newUpperWriteTestFlow(t *testing.T, version byte, nile bool, prefetch []byte) *upperWriteTestFlow {
	t.Helper()
	local, hello := helloDeadlineVector(version)
	peer := hello
	var target [HelloNodeIDSize]byte
	if nile {
		local, target = nileOutboundFixture(version)
		hello = nileOutboundWire(local.From.NodeID, '1', version, nileOutboundNetworkField)
		peer = nileOutboundWire(target, '2', version, nileOutboundNetworkField)
	}
	wire := append(bytes.Clone(peer), prefetch...)
	f := &upperWriteTestFlow{stream: fragmentDeadlineTestIO(wire), inputBytes: len(wire)}
	s := f.stream
	at := time.Unix(105, 0)
	gate := func(h TransportHello) (bool, error) {
		s.events = append(s.events, "gate")
		f.gates++
		return h.NetworkID == local.NetworkID && (!nile || h.From.NodeID == target) &&
			bytes.Equal(s.out.Bytes(), hello), nil
	}
	now := func() time.Time { f.clockCalls++; return s.now }
	var err error
	if nile {
		f.o, err = newNileOutboundTransportForStaticPeer(s, nileOutboundExample(t), local, target[:], gate, at, now)
	} else {
		f.o, err = newOutboundTransportWithDeadline(s, local, gate, at, now)
	}
	if err != nil || len(s.events) != 0 || f.clockCalls != 0 || f.gates != 0 {
		t.Fatalf("construct: err=%v events=%v clock=%d gates=%d", err, s.events, f.clockCalls, f.gates)
	}
	return f
}

func admitUpperWriteTestFlow(t *testing.T, f *upperWriteTestFlow) {
	t.Helper()
	s := f.stream
	if _, err := f.o.ExchangeHello(); err != nil || f.gates != 1 ||
		!slices.Equal(s.events, []string{"set", "write", "write", "read", "gate", "clear"}) ||
		len(s.chunks) != 0 || s.readBytes != f.inputBytes || f.o.Stage() != OutboundPayloads || !s.active.IsZero() {
		t.Fatalf("prefetch during HELLO: err=%v gates=%d input_bytes=%d events=%v", err, f.gates, s.readBytes, s.events)
	}
	s.resetTrace()
	s.now = time.Unix(106, 0)
}

func TestWriteUpperPayloadUntilSeparatesTransportTags(t *testing.T) {
	blocked := [][]byte{{0xff, 8, 123}, {0xfe, 8, 123}, {0xfc, 0}, {0xfd, 1}, {0xfb, 8, 15}}
	for _, tc := range []struct {
		name     string
		version  byte
		nile     bool
		prefetch []byte
		want     [][]byte
	}{
		{"raw_v0", 0, false, []byte{3, 0x20, 1, 2}, [][]byte{{2, 0x22, 0xc0}, {2, 0x23, 0xc0}, {3, 0x20, 0xff, 1}}},
		{"envelope_v1", 1, false, []byte{5, 0x12, 3, 0x20, 1, 2}, [][]byte{{4, 0x12, 2, 0x22, 0xc0}, {4, 0x12, 2, 0x23, 0xc0}, {5, 0x12, 3, 0x20, 0xff, 1}}},
		{"nile_static_v1", 1, true, []byte{5, 0x12, 3, 0x20, 1, 2}, [][]byte{{4, 0x12, 2, 0x22, 0xc0}, {4, 0x12, 2, 0x23, 0xc0}, {5, 0x12, 3, 0x20, 0xff, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpperWriteTestFlow(t, tc.version, tc.nile, tc.prefetch)
			admitUpperWriteTestFlow(t, f)
			o, s := f.o, f.stream
			alias := *o
			beforeClock := f.clockCalls
			for i, p := range blocked {
				h := o
				if i%2 != 0 {
					h = &alias
				}
				if err := h.WriteUpperPayloadUntil(p, time.Unix(110, 0)); !errors.Is(err, ErrOutboundUpperTransportTag) ||
					!strings.HasSuffix(err.Error(), fmt.Sprintf("0x%02x", p[0])) || o.Stage() != OutboundPayloads {
					t.Fatalf("blocked transport tag 0x%02x: cause=%v stage=%v", p[0], err, o.Stage())
				}
			}
			if len(s.events) != 0 || s.out.Len() != 0 || f.clockCalls != beforeClock || f.gates != 1 {
				t.Fatalf("rejection disturbed the flow: events=%v bytes=%x clock_delta=%d gates=%d", s.events, s.out.Bytes(), f.clockCalls-beforeClock, f.gates)
			}
			t.Logf("rejected ff fe fc fd fb: bytes=0 reads=0 writes=0 setters=0 clock=0")
			var gotBeforeRead []byte
			for i, upper := range [][]byte{{0x22, 0xc0}, {0x23, 0xc0}, {0x20, 0xff, 1}} {
				at := time.Unix(int64(110+5*i), 0)
				clock := f.clockCalls
				if err := o.WriteUpperPayloadUntil(upper, at); err != nil || o.Stage() != OutboundPayloads ||
					!bytes.Equal(s.out.Bytes(), append(bytes.Clone(gotBeforeRead), tc.want[i]...)) ||
					!slices.Equal(s.events, []string{"set", "write", "write", "clear"}) ||
					!slices.Equal(s.deadlines, []time.Time{at, {}}) ||
					!slices.Equal(s.writeDeadlines, []time.Time{at, at}) || !s.active.IsZero() ||
					f.clockCalls == clock {
					t.Fatalf("upper %x: err=%v events=%v wrote=%x", upper, err, s.events, s.out.Bytes())
				}
				gotBeforeRead = append(gotBeforeRead, tc.want[i]...)
				t.Logf("upper=%x sent=%x reads=0 writes=2 setters=2 clock=%d", upper, tc.want[i], f.clockCalls-clock)
				// Keep wire bytes for the next comparison, resetting only trace counters.
				s.events, s.deadlines, s.writeDeadlines = nil, nil, nil
			}
			clock := f.clockCalls
			msg, err := alias.ReadClassified()
			if err != nil || msg.Control != nil || !bytes.Equal(msg.UpperPayload, []byte{0x20, 1, 2}) ||
				len(s.events) != 0 || len(s.readDeadlines) != 0 || !bytes.Equal(s.out.Bytes(), gotBeforeRead) ||
				f.clockCalls != clock || f.gates != 1 || s.closes != 0 {
				t.Fatalf("cached frame disturbed: %+v err=%v trace=%v", msg, err, s.events)
			}
			t.Logf("original prefetch=%d bytes preserved; delivered=%x underlying_reads=0", len(tc.prefetch), msg.UpperPayload)
		})
	}
}

func TestWriteUpperPayloadUntilUsesOriginalLocalValidation(t *testing.T) {
	at := time.Unix(110, 0)
	upper := []byte{0x20, 0xff, 1}
	t.Run("unadmitted", func(t *testing.T) {
		f := newUpperWriteTestFlow(t, 1, true, nil)
		if err := f.o.WriteUpperPayloadUntil([]byte{0xff}, at); err != ErrOutboundOrder ||
			f.o.Stage() != OutboundStopped || len(f.stream.events) != 0 || f.clockCalls != 0 || f.gates != 0 {
			t.Fatalf("phase gate bypassed: err=%v events=%v", err, f.stream.events)
		}
		if err := f.o.WriteUpperPayloadUntil(upper, at); err != ErrOutboundOrder {
			t.Fatalf("lost order error: %v", err)
		}
	})
	t.Run("alias_stopped", func(t *testing.T) {
		f := newUpperWriteTestFlow(t, 1, true, []byte{5, 0x12, 3, 0x20, 1, 2})
		admitUpperWriteTestFlow(t, f)
		c := f.clockCalls
		alias := *f.o
		cause := alias.StopLocally()
		if cause != ErrOutboundStoppedLocally {
			t.Fatal(cause)
		}
		for _, p := range [][]byte{{0xff}, upper} {
			if err := f.o.WriteUpperPayloadUntil(p, at); err != cause || len(f.stream.events) != 0 ||
				f.clockCalls != c || f.stream.out.Len() != 0 {
				t.Fatalf("stopped alias used: err=%v events=%v", err, f.stream.events)
			}
		}
	})
	t.Run("zero_empty_equality", func(t *testing.T) {
		f := newUpperWriteTestFlow(t, 1, false, nil)
		admitUpperWriteTestFlow(t, f)
		o, s := f.o, f.stream
		c := f.clockCalls
		sized := make([]byte, 5*1024*1024)
		sized[0] = 0x20
		for _, tc := range []struct {
			message []byte
			until   time.Time
			want    error
		}{
			{upper, time.Time{}, ErrOutboundWriteDeadlineRequired},
			{nil, at, ErrEmptyTransportMessage},
			{sized, at, ErrTransportMessageSize},
		} {
			if err := o.WriteUpperPayloadUntil(tc.message, tc.until); err != tc.want || len(s.events) != 0 ||
				f.clockCalls != c || s.out.Len() != 0 || o.Stage() != OutboundPayloads {
				t.Fatalf("local validation n=%d cause=%v want=%v events=%v", len(tc.message), err, tc.want, s.events)
			}
		}
		if err := o.WriteUpperPayloadUntil(upper, at); err != nil || !bytes.Equal(s.out.Bytes(), []byte{5, 0x12, 3, 0x20, 0xff, 1}) {
			t.Fatalf("corrected write: err=%v sent=%x", err, s.out.Bytes())
		}
	})
	t.Run("unsupported_deadline", func(t *testing.T) {
		local, hello := helloDeadlineVector(0)
		var sent bytes.Buffer
		o, err := NewOutboundTransport(bytes.NewReader(hello), &sent, local, func(TransportHello) (bool, error) { return true, nil })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.ExchangeHello(); err != nil {
			t.Fatal(err)
		}
		if err := o.WriteUpperPayloadUntil(upper, at); err != ErrOutboundWriteDeadlineUnsupported ||
			o.Stage() != OutboundPayloads || !bytes.Equal(sent.Bytes(), hello) {
			t.Fatalf("unsupported write: err=%v phase=%v bytes=%d", err, o.Stage(), sent.Len())
		}
	})
}

func TestWriteUpperPayloadUntilRetainsTimeoutAndShortWriteCause(t *testing.T) {
	at := time.Unix(110, 0)
	for _, tc := range []struct {
		name   string
		cause  error
		events []string
		sent   []byte
	}{
		{"at_deadline", os.ErrDeadlineExceeded, nil, nil},
		{"partial_payload", io.ErrShortWrite, []string{"set", "write", "write"}, []byte{5, 0x12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpperWriteTestFlow(t, 1, true, []byte{5, 0x12, 3, 0x20, 1, 2})
			admitUpperWriteTestFlow(t, f)
			o, s := f.o, f.stream
			alias := *o
			if tc.cause == os.ErrDeadlineExceeded {
				s.now = at
			} else {
				s.result = func(call, n int) (int, error) {
					if call == 2 {
						return 1, nil
					}
					return n, nil
				}
			}
			cause := o.WriteUpperPayloadUntil([]byte{0x20, 0xff, 1}, at)
			if cause != tc.cause {
				t.Fatalf("cause=%v want=%v", cause, tc.cause)
			}
			c := f.clockCalls
			if err := alias.WriteUpperPayloadUntil([]byte{0xfb}, at.Add(time.Second)); err != cause {
				t.Fatalf("control rejection replaced the first cause: %v", err)
			}
			assertSendDeadlineStopped(t, &alias, cause)
			if !slices.Equal(s.events, tc.events) || !bytes.Equal(s.out.Bytes(), tc.sent) ||
				f.clockCalls != c || s.lateCalls != 0 || s.closes != 0 {
				t.Fatalf("failed send retried: trace=%v sent=%x clock_delta=%d", s.events, s.out.Bytes(), f.clockCalls-c)
			}
			t.Logf("trace=%v sent=%x writes=%d setters=%d read=0 old_deliveries=0 retry=0 cause=%v", s.events, s.out.Bytes(), len(s.writeDeadlines), len(s.deadlines), cause)
		})
	}
}
