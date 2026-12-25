package nilewire

import (
	"bytes"
	"errors"
	"math"
	"os"
	"slices"
	"testing"
	"time"
)

func newPongTestFlow(t *testing.T, version byte, cached []byte) (*OutboundTransport, *fragmentDeadlineIO) {
	t.Helper()
	h, hello := helloDeadlineVector(version)
	s := fragmentDeadlineTestIO(append(hello, cached...))
	s.now = time.UnixMilli(500)
	o, err := newOutboundTransportWithDeadline(s, h, func(TransportHello) (bool, error) { return true, nil },
		time.UnixMilli(750), func() time.Time { return s.now })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.ExchangeHello(); err != nil || !bytes.Equal(s.out.Bytes(), hello) || len(s.chunks) != 0 {
		t.Fatalf("HELLO/prefetch: err=%v written=%d remaining=%d", err, s.out.Len(), len(s.chunks))
	}
	s.resetTrace()
	s.now = time.UnixMilli(1000).Add(900 * time.Microsecond)
	return o, s
}

func TestWritePongUntilUsesLocalMillisAndLeavesPrefetch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		input   []byte
		wire    []byte
	}{
		{"raw_v0", 0, []byte{3, 0xff, 8, 9, 2, 0x23, 0xc0}, []byte{4, 0xfe, 8, 0xe8, 7}},
		{"envelope_v1", 1, []byte{5, 0x12, 3, 0xff, 8, 9, 4, 0x12, 2, 0x23, 0xc0}, []byte{6, 0x12, 4, 0xfe, 8, 0xe8, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := newPongTestFlow(t, tc.version, tc.input)
			at := time.UnixMilli(3500)
			if m, err := o.ReadValidatedClassifiedUntil(at); err != nil || m.KeepAlive == nil ||
				m.KeepAlive.Kind != TransportPing || m.KeepAlive.TimestampMillis != 9 ||
				!slices.Equal(s.events, []string{"set", "clear"}) || s.out.Len() != 0 {
				t.Fatalf("incoming Ping replied implicitly or was lost: %+v err=%v events=%v", m, err, s.events)
			}
			if err := o.WriteUpperPayloadUntil([]byte{0xfe, 8, 9}, at); !errors.Is(err, ErrOutboundUpperTransportTag) ||
				len(s.events) != 2 || s.out.Len() != 0 {
				t.Fatalf("upper-layer filter changed: err=%v events=%v", err, s.events)
			}
			alias := *o
			if err := alias.WritePongUntil(at); err != nil || !bytes.Equal(s.out.Bytes(), tc.wire) ||
				!slices.Equal(s.events[2:], []string{"set", "write", "write", "clear"}) ||
				!slices.Equal(s.writeDeadlines, []time.Time{at, at}) || o.Stage() != OutboundPayloads {
				t.Fatalf("one explicit Pong: err=%v wire=%x want=%x events=%v", err, s.out.Bytes(), tc.wire, s.events)
			}
			if m, err := o.ReadValidatedClassifiedUntil(at); err != nil ||
				!bytes.Equal(m.UpperPayload, []byte{0x23, 0xc0}) || len(s.readDeadlines) != 0 || s.closes != 0 ||
				!bytes.Equal(s.out.Bytes(), tc.wire) {
				t.Fatalf("prefetch disturbed: %+v err=%v reads=%v wire=%x", m, err, s.readDeadlines, s.out.Bytes())
			}
			t.Logf("peer_ts=9 local_ms=1000 deadline_ms=3500 wire=%x writes=2 reads=0 cached_upper=23c0", tc.wire)
		})
	}
}

func TestWritePongUntilRejectsMissingDeadlineOrClockWithoutIO(t *testing.T) {
	at := time.UnixMilli(3500)
	o, s := newPongTestFlow(t, 1, nil)
	if err := o.WritePongUntil(time.Time{}); err != ErrOutboundWriteDeadlineRequired {
		t.Fatal(err)
	}
	now := o.stream.deadlineSource.now
	o.stream.deadlineSource.now = nil
	if err := o.WritePongUntil(at); err != ErrOutboundPongClock {
		t.Fatalf("missing clock: %v", err)
	}
	o.stream.deadlineSource.now = now
	for _, stamp := range []time.Time{
		{}, time.UnixMilli(-1), time.UnixMilli(0).Add(999 * time.Microsecond),
		time.UnixMilli(math.MaxInt64).Add(time.Millisecond),
	} {
		s.now = stamp
		if err := o.WritePongUntil(at); err != ErrOutboundPongClock ||
			len(s.events) != 0 || s.out.Len() != 0 || o.Stage() != OutboundPayloads {
			t.Fatalf("bad clock %v: cause=%v events=%v", stamp, err, s.events)
		}
	}
	s.now = time.UnixMilli(1)
	if err := o.WritePongUntil(at); err != nil || !bytes.Equal(s.out.Bytes(), []byte{5, 0x12, 3, 0xfe, 8, 1}) {
		t.Fatalf("corrected clock: err=%v bytes=%x", err, s.out.Bytes())
	}

	h, hello := helloDeadlineVector(0)
	pending := fragmentDeadlineTestIO(hello)
	pending.now = time.UnixMilli(500)
	unadmitted, err := newOutboundTransportWithDeadline(pending, h, func(TransportHello) (bool, error) { return true, nil },
		time.UnixMilli(750), func() time.Time { return pending.now })
	if err != nil {
		t.Fatal(err)
	}
	if err := unadmitted.WritePongUntil(at); err != ErrOutboundOrder || unadmitted.Stage() != OutboundStopped ||
		len(pending.events) != 0 || pending.out.Len() != 0 {
		t.Fatalf("unadmitted Pong: err=%v trace=%v", err, pending.events)
	}

	var out bytes.Buffer
	untimed, err := NewOutboundTransport(bytes.NewReader(hello), &out, h, func(TransportHello) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := untimed.ExchangeHello(); err != nil {
		t.Fatal(err)
	}
	if err := untimed.WritePongUntil(at); err != ErrOutboundWriteDeadlineUnsupported ||
		untimed.Stage() != OutboundPayloads || !bytes.Equal(out.Bytes(), hello) {
		t.Fatalf("untimed stream changed: err=%v out=%x", err, out.Bytes())
	}
	t.Log("zero deadline, missing or invalid clock, and untimed stream write no bytes; corrected timestamp 1 succeeds")
}

func TestWritePongUntilKeepsTimeoutAndPartialWriteCause(t *testing.T) {
	at := time.UnixMilli(3500)
	partial := errors.New("test: partial Pong write")
	for _, tc := range []struct {
		name   string
		cause  error
		events []string
		sent   []byte
	}{
		{"expired", os.ErrDeadlineExceeded, nil, nil},
		{"partial", partial, []string{"set", "write", "write"}, []byte{6, 0x12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := newPongTestFlow(t, 1, []byte{4, 0x12, 2, 0x23, 0xc0})
			alias := *o
			if tc.cause == os.ErrDeadlineExceeded {
				s.now = at
			} else {
				s.result = func(call, n int) (int, error) {
					if call == 2 {
						return 1, partial
					}
					return n, nil
				}
			}
			cause := o.WritePongUntil(at)
			if cause != tc.cause {
				t.Fatalf("write cause=%v want=%v", cause, tc.cause)
			}
			if err := alias.WritePongUntil(at.Add(time.Second)); err != cause {
				t.Fatalf("alias lost first cause: %v", err)
			}
			assertSendDeadlineStopped(t, &alias, cause)
			if !slices.Equal(s.events, tc.events) || !bytes.Equal(s.out.Bytes(), tc.sent) ||
				s.lateCalls != 0 || s.closes != 0 {
				t.Fatalf("stop trace=%v wire=%x post-expiry calls=%d closes=%d", s.events, s.out.Bytes(), s.lateCalls, s.closes)
			}
			t.Logf("trace=%v written=%x cause=%v retries=0 cached_delivery=0", s.events, s.out.Bytes(), cause)
		})
	}
}
