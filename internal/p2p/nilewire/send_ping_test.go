package nilewire

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"testing"
	"time"
)

func TestWritePingUntilUsesLocalMillisAndLeavesPrefetch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		input   []byte
		ping    []byte
		pong    []byte
	}{
		{"raw_v0", 0, []byte{3, 0xfe, 8, 7, 2, 0x22, 0xc0}, []byte{5, 0xff, 8, 0x80, 0x80, 1}, []byte{5, 0xfe, 8, 0x80, 0x80, 1}},
		{"envelope_v1", 1, []byte{5, 0x12, 3, 0xfe, 8, 7, 4, 0x12, 2, 0x22, 0xc0}, []byte{7, 0x12, 5, 0xff, 8, 0x80, 0x80, 1}, []byte{7, 0x12, 5, 0xfe, 8, 0x80, 0x80, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := newPongTestFlow(t, tc.version, tc.input)
			s.now = time.UnixMilli(16384)
			at := time.UnixMilli(21000)
			if m, err := o.ReadValidatedClassifiedUntil(at); err != nil || m.KeepAlive == nil ||
				m.KeepAlive.Kind != TransportPong || m.KeepAlive.TimestampMillis != 7 ||
				!slices.Equal(s.events, []string{"set", "clear"}) || s.out.Len() != 0 {
				t.Fatalf("incoming Pong caused output or changed: %+v err=%v trace=%v", m, err, s.events)
			}
			if err := o.WriteUpperPayloadUntil([]byte{0xff, 8, 7}, at); !errors.Is(err, ErrOutboundUpperTransportTag) ||
				len(s.events) != 2 || s.out.Len() != 0 {
				t.Fatalf("upper-layer filter changed: err=%v events=%v", err, s.events)
			}
			alias := *o
			if err := alias.WritePingUntil(at); err != nil || !bytes.Equal(s.out.Bytes(), tc.ping) ||
				!slices.Equal(s.events[2:], []string{"set", "write", "write", "clear"}) ||
				!slices.Equal(s.writeDeadlines, []time.Time{at, at}) || o.Stage() != OutboundPayloads {
				t.Fatalf("explicit Ping: err=%v wire=%x want=%x trace=%v", err, s.out.Bytes(), tc.ping, s.events)
			}
			if m, err := o.ReadValidatedClassifiedUntil(at); err != nil ||
				!bytes.Equal(m.UpperPayload, []byte{0x22, 0xc0}) || len(s.readDeadlines) != 0 ||
				!bytes.Equal(s.out.Bytes(), tc.ping) || s.closes != 0 {
				t.Fatalf("Ping disturbed cached upper frame: %+v %v", m, err)
			}
			if err := o.WritePongUntil(at); err != nil || !bytes.Equal(s.out.Bytes(), append(bytes.Clone(tc.ping), tc.pong...)) ||
				!slices.Equal(s.events[8:], []string{"set", "write", "write", "clear"}) {
				t.Fatalf("Pong regression: err=%v wire=%x trace=%v", err, s.out.Bytes(), s.events)
			}
			t.Logf("local_ms=16384 peer_ms=7 deadline_ms=21000 ping=%x pong=%x writes_per_frame=2 new_reads=0 cached_upper=22c0", tc.ping, tc.pong)
		})
	}
}

func TestWritePingUntilMillisBoundaryAndLocalErrors(t *testing.T) {
	at := time.UnixMilli(21000)
	o, s := newPongTestFlow(t, 0, nil)
	if err := o.WritePingUntil(time.Time{}); err != ErrOutboundWriteDeadlineRequired {
		t.Fatal(err)
	}
	now := o.stream.deadlineSource.now
	o.stream.deadlineSource.now = nil
	if err := o.WritePingUntil(at); err != ErrOutboundPingClock {
		t.Fatalf("missing clock: %v", err)
	}
	o.stream.deadlineSource.now = now
	for _, stamp := range []time.Time{
		time.UnixMilli(-1), time.UnixMilli(1).Add(-time.Nanosecond),
		time.UnixMilli(math.MaxInt64).Add(time.Millisecond),
	} {
		s.now = stamp
		if err := o.WritePingUntil(at); err != ErrOutboundPingClock || len(s.events) != 0 ||
			s.out.Len() != 0 || o.Stage() != OutboundPayloads {
			t.Fatalf("invalid clock %v: cause=%v trace=%v", stamp, err, s.events)
		}
	}
	var expected []byte
	for _, tc := range []struct {
		delta time.Duration
		frame []byte
	}{
		{-time.Nanosecond, []byte{4, 0xff, 8, 0xff, 0x7f}},
		{0, []byte{5, 0xff, 8, 0x80, 0x80, 1}},
		{time.Millisecond - time.Nanosecond, []byte{5, 0xff, 8, 0x80, 0x80, 1}},
	} {
		s.now = time.UnixMilli(16384).Add(tc.delta)
		start := len(s.events)
		expected = append(expected, tc.frame...)
		if err := o.WritePingUntil(at); err != nil || !bytes.Equal(s.out.Bytes(), expected) ||
			!slices.Equal(s.events[start:], []string{"set", "write", "write", "clear"}) {
			t.Fatalf("millisecond boundary %v: err=%v sent=%x want=%x", tc.delta, err, s.out.Bytes(), expected)
		}
	}
	t.Log("zero deadline and missing/invalid clock produced no I/O; 16384ms minus 1ns, exact, and plus sub-ms yielded 16383, 16384, 16384")

	h, hello := helloDeadlineVector(0)
	var out bytes.Buffer
	legacy, err := NewOutboundTransport(bytes.NewReader(hello), &out, h, func(TransportHello) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.WritePingUntil(at); err != ErrOutboundOrder || out.Len() != 0 {
		t.Fatalf("unadmitted flow: err=%v sent=%x", err, out.Bytes())
	}
	legacy, err = NewOutboundTransport(bytes.NewReader(hello), &out, h, func(TransportHello) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExchangeHello(); err != nil {
		t.Fatal(err)
	}
	if err := legacy.WritePingUntil(at); err != ErrOutboundWriteDeadlineUnsupported || legacy.Stage() != OutboundPayloads ||
		!bytes.Equal(out.Bytes(), hello) {
		t.Fatalf("untimed flow: err=%v stage=%v sent=%x", err, legacy.Stage(), out.Bytes())
	}
}

func TestWritePingUntilRetiresFlowOnFirstWriteFailure(t *testing.T) {
	at := time.UnixMilli(21000)
	bodyErr := errors.New("test: Ping body write failed")
	for _, tc := range []struct {
		name   string
		cause  error
		events []string
		wire   []byte
	}{
		{"expired", os.ErrDeadlineExceeded, nil, nil},
		{"short_body", io.ErrShortWrite, []string{"set", "write", "write"}, []byte{7, 0x12}},
		{"partial_body_error", bodyErr, []string{"set", "write", "write"}, []byte{7, 0x12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := newPongTestFlow(t, 1, []byte{4, 0x12, 2, 0x22, 0xc0})
			s.now = time.UnixMilli(16384)
			alias := *o
			if tc.cause == os.ErrDeadlineExceeded {
				s.now = at
			} else {
				s.result = func(call, n int) (int, error) {
					if call == 2 {
						if tc.cause == io.ErrShortWrite {
							return 1, nil
						}
						return 1, bodyErr
					}
					return n, nil
				}
			}
			cause := o.WritePingUntil(at)
			if cause != tc.cause || alias.WritePingUntil(at.Add(time.Second)) != cause ||
				o.WritePongUntil(at.Add(time.Second)) != cause {
				t.Fatalf("predecessor cause changed: %v want=%v", cause, tc.cause)
			}
			assertSendDeadlineStopped(t, &alias, cause)
			if !slices.Equal(s.events, tc.events) || !bytes.Equal(s.out.Bytes(), tc.wire) || s.lateCalls != 0 || s.closes != 0 {
				t.Fatalf("terminal Ping: trace=%v sent=%x", s.events, s.out.Bytes())
			}
			t.Logf("trace=%v written=%x first_cause=%v no retries or cached delivery", s.events, s.out.Bytes(), cause)
		})
	}
}
