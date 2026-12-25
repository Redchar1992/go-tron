package nilewire

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"
)

type sendDeadlineIO struct {
	*receiveDeadlineIO
	out            bytes.Buffer
	writeDeadlines []time.Time
	result         func(call, size int) (int, error)
}

func (s *sendDeadlineIO) Write(p []byte) (int, error) {
	s.events = append(s.events, "write")
	s.writeDeadlines = append(s.writeDeadlines, s.active)
	if s.active.IsZero() {
		return 0, errors.New("test stream: unbounded write")
	}
	if !s.now.Before(s.active) {
		return 0, os.ErrDeadlineExceeded
	}
	n, err := len(p), error(nil)
	if s.result != nil {
		n, err = s.result(len(s.writeDeadlines), len(p))
	}
	s.out.Write(p[:n])
	return n, err
}

func admitSendDeadline(t *testing.T, local, peer byte, prefetch []byte, later ...[]byte) (*OutboundTransport, *sendDeadlineIO) {
	t.Helper()
	h, localHELLO := helloDeadlineVector(local)
	wantPeer, peerHELLO := helloDeadlineVector(peer)
	helloAt := time.Unix(105, 0)
	s := &sendDeadlineIO{receiveDeadlineIO: &receiveDeadlineIO{
		chunks: append([][]byte{append(peerHELLO, prefetch...)}, later...),
		now:    time.Unix(100, 0), readErr: os.ErrDeadlineExceeded,
	}}
	o, err := newOutboundTransportWithDeadline(s, h, func(peer TransportHello) (bool, error) {
		s.events = append(s.events, "gate")
		return peer == wantPeer, nil
	}, helloAt, func() time.Time { return s.now })
	if err != nil {
		t.Fatal(err)
	}
	if peer, err := o.ExchangeHello(); err != nil || peer != wantPeer || o.Stage() != OutboundPayloads ||
		!slices.Equal(s.events, []string{"set", "write", "write", "read", "gate", "clear"}) ||
		!slices.Equal(s.deadlines, []time.Time{helloAt, {}}) ||
		!slices.Equal(s.writeDeadlines, []time.Time{helloAt, helloAt}) ||
		!slices.Equal(s.readDeadlines, []time.Time{helloAt}) || !s.active.IsZero() ||
		!bytes.Equal(s.out.Bytes(), localHELLO) {
		t.Fatalf("HELLO phase: peer=%+v err=%v calls=%v write=%x", peer, err, s.events, s.out.Bytes())
	}
	s.events, s.deadlines, s.readDeadlines, s.writeDeadlines = nil, nil, nil, nil
	s.out.Reset()
	s.now = time.Unix(106, 0)
	return o, s
}

func assertSendDeadlineStopped(t *testing.T, o *OutboundTransport, cause error) {
	t.Helper()
	next := time.Unix(150, 0)
	if o.Stage() != OutboundStopped {
		t.Fatalf("stage=%v, want stopped", o.Stage())
	}
	if err := o.WritePayloadUntil([]byte{0x20, 1, 2}, next); err != cause {
		t.Fatalf("another bounded write: %v want %v", err, cause)
	}
	if err := o.RequestDisconnectUntil(next); err != cause {
		t.Fatalf("another bounded exit: %v want %v", err, cause)
	}
	if err := o.WritePayload([]byte{0x20, 1, 2}); err != cause {
		t.Fatalf("untimed write: %v want %v", err, cause)
	}
	if err := o.RequestDisconnect(); err != cause {
		t.Fatalf("untimed exit: %v want %v", err, cause)
	}
	if m, err := o.ReadClassifiedUntil(next); m.Control != nil || m.UpperPayload != nil || err != cause {
		t.Fatalf("old delivery: %+v %v want %v", m, err, cause)
	}
	if m, err := o.ReadPayload(); m != nil || err != cause {
		t.Fatalf("old raw delivery: %x %v want %v", m, err, cause)
	}
}

func TestOutboundWriteUntilSeparatesReadWriteAndExitBudgets(t *testing.T) {
	payload := []byte{0x20, 1, 2}
	for _, tc := range []struct {
		name        string
		local, peer byte
		frame, exit []byte
	}{
		{"raw_0_0", 0, 0, []byte{3, 0x20, 1, 2}, []byte{3, 0xfb, 8, 15}},
		{"raw_0_1", 0, 1, []byte{3, 0x20, 1, 2}, []byte{3, 0xfb, 8, 15}},
		{"raw_1_0", 1, 0, []byte{3, 0x20, 1, 2}, []byte{3, 0xfb, 8, 15}},
		{"envelope_1_1", 1, 1, []byte{5, 0x12, 3, 0x20, 1, 2}, []byte{5, 0x12, 3, 0xfb, 8, 15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			later := append(bytes.Clone(tc.frame), tc.frame...) // the last one stays prefetched at exit
			o, s := admitSendDeadline(t, tc.local, tc.peer, tc.frame, later)
			alias := *o
			at := func(sec int64) time.Time { return time.Unix(sec, 0) }
			if m, err := o.ReadClassifiedUntil(at(110)); err != nil || !bytes.Equal(m.UpperPayload, payload) {
				t.Fatalf("first read: %+v %v", m, err)
			}
			s.now = at(111)
			if err := alias.WritePayloadUntil(payload, at(115)); err != nil || o.Stage() != OutboundPayloads ||
				!s.active.IsZero() || !bytes.Equal(s.out.Bytes(), tc.frame) {
				t.Fatalf("write: err=%v bytes=%x state=%v active=%v", err, s.out.Bytes(), o.Stage(), s.active)
			}
			s.now = at(116)
			if m, err := o.ReadClassifiedUntil(at(120)); err != nil || !bytes.Equal(m.UpperPayload, payload) {
				t.Fatalf("second read: %+v %v", m, err)
			}
			s.now = at(121)
			if err := alias.RequestDisconnectUntil(at(125)); err != nil {
				t.Fatal(err)
			}
			assertSendDeadlineStopped(t, o, ErrOutboundDisconnectRequested)
			assertSendDeadlineStopped(t, &alias, ErrOutboundDisconnectRequested)
			wantEvents := []string{"set", "clear", "set", "write", "write", "clear", "set", "read", "clear", "set", "write", "write", "clear"}
			wantWire := append(bytes.Clone(tc.frame), tc.exit...)
			if !slices.Equal(s.events, wantEvents) || !bytes.Equal(s.out.Bytes(), wantWire) ||
				!slices.Equal(s.deadlines, []time.Time{at(110), {}, at(115), {}, at(120), {}, at(125), {}}) ||
				!slices.Equal(s.writeDeadlines, []time.Time{at(115), at(115), at(125), at(125)}) ||
				!slices.Equal(s.readDeadlines, []time.Time{at(120)}) ||
				!s.active.IsZero() || len(s.chunks) != 0 || s.closes != 0 {
				t.Fatalf("events=%v written=%x deadlines=%v read=%v write=%v closes=%d", s.events, s.out.Bytes(), s.deadlines, s.readDeadlines, s.writeDeadlines, s.closes)
			}
			t.Logf("read_at=110,120 write_at=115 exit_at=125 trace=%v payload=%x notice=%x old_deliveries=0 extra_writes=0", s.events, tc.frame, tc.exit)
		})
	}
}

func TestOutboundWriteUntilLocalErrorsDoNotSend(t *testing.T) {
	at := time.Unix(110, 0)
	payload := []byte{0x20, 1, 2}
	t.Run("missing_capability", func(t *testing.T) {
		h, hello := helloDeadlineVector(0)
		var sent bytes.Buffer
		o, err := NewOutboundTransport(bytes.NewReader(hello), &sent, h, func(TransportHello) (bool, error) { return true, nil })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.ExchangeHello(); err != nil {
			t.Fatal(err)
		}
		if err := o.WritePayloadUntil(payload, at); err != ErrOutboundWriteDeadlineUnsupported {
			t.Fatalf("write error=%v", err)
		}
		if err := o.RequestDisconnectUntil(at); err != ErrOutboundWriteDeadlineUnsupported ||
			o.Stage() != OutboundPayloads || !bytes.Equal(sent.Bytes(), hello) {
			t.Fatalf("disallowed bounded exit: %v stage=%v bytes=%x", err, o.Stage(), sent.Bytes())
		}
		if err := o.WritePayload(payload); err != nil || !bytes.Equal(sent.Bytes()[len(hello):], []byte{3, 0x20, 1, 2}) {
			t.Fatalf("explicit legacy write unusable: %v bytes=%x", err, sent.Bytes())
		}
	})
	t.Run("zero_and_local_validation", func(t *testing.T) {
		o, s := admitSendDeadline(t, 1, 1, nil)
		if err := o.WritePayloadUntil(payload, time.Time{}); err != ErrOutboundWriteDeadlineRequired {
			t.Fatalf("zero ordinary: %v", err)
		}
		if err := o.RequestDisconnectUntil(time.Time{}); err != ErrOutboundWriteDeadlineRequired {
			t.Fatalf("zero exit: %v", err)
		}
		for _, c := range []struct {
			b    []byte
			want error
		}{
			{nil, ErrEmptyTransportMessage},
			{[]byte{0xfd}, ErrOutboundRepeatedHello},
			{[]byte{0xfb, 8, 15}, ErrOutboundDisconnectWrite},
		} {
			// Local validation precedes even an already-expired deadline.
			if err := o.WritePayloadUntil(c.b, time.Unix(1, 0)); err != c.want {
				t.Fatalf("local frame validation for %x: %v", c.b, err)
			}
		}
		if len(s.events) != 0 || s.out.Len() != 0 || o.Stage() != OutboundPayloads {
			t.Fatalf("local errors were not inert: events=%v bytes=%x stage=%v", s.events, s.out.Bytes(), o.Stage())
		}
		if err := o.WritePayloadUntil(payload, at); err != nil || !bytes.Equal(s.out.Bytes(), []byte{5, 0x12, 3, 0x20, 1, 2}) {
			t.Fatalf("corrected call: err=%v bytes=%x", err, s.out.Bytes())
		}
		t.Log("zero/invalid/forbidden frame: no stream action, then corrected bounded write")
	})
}

func TestOutboundWriteUntilRetiresOnTimeoutOrUncertainWrite(t *testing.T) {
	at := time.Unix(110, 0)
	upper := []byte{5, 0x12, 3, 0x20, 1, 2}
	timeout := os.ErrDeadlineExceeded
	install := errors.New("write deadline install failed")
	clear := errors.New("write deadline clear failed")
	writeFailure := errors.New("write failed after reporting bytes")
	for _, op := range []struct {
		name string
		wire []byte
		send func(*OutboundTransport) error
	}{
		{"payload", upper, func(o *OutboundTransport) error { return o.WritePayloadUntil([]byte{0x20, 1, 2}, at) }},
		{"exit", []byte{5, 0x12, 3, 0xfb, 8, 15}, func(o *OutboundTransport) error { return o.RequestDisconnectUntil(at) }},
	} {
		t.Run(op.name, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				setup  func(*sendDeadlineIO)
				cause  error
				events []string
				sent   int
			}{
				{"equal_at_entry", func(s *sendDeadlineIO) { s.now = at }, timeout, nil, 0},
				{"past_at_entry", func(s *sendDeadlineIO) { s.now = at.Add(time.Second) }, timeout, nil, 0},
				{"install_error", func(s *sendDeadlineIO) { s.setErr = install }, install, []string{"set"}, 0},
				{"install_at_limit", func(s *sendDeadlineIO) { s.lateSet = true }, timeout, []string{"set"}, 0},
				{"prefix_short", func(s *sendDeadlineIO) {
					s.result = func(_, _ int) (int, error) { return 0, nil }
				}, io.ErrShortWrite, []string{"set", "write"}, 0},
				{"prefix_timeout", func(s *sendDeadlineIO) {
					s.result = func(_, _ int) (int, error) { s.now = at; return 0, timeout }
				}, timeout, []string{"set", "write"}, 0},
				{"prefix_late_success", func(s *sendDeadlineIO) {
					s.result = func(_, n int) (int, error) { s.now = at; return n, nil }
				}, timeout, []string{"set", "write"}, 1},
				{"body_short", func(s *sendDeadlineIO) {
					s.result = func(i, n int) (int, error) {
						if i == 2 {
							return 1, nil
						}
						return n, nil
					}
				}, io.ErrShortWrite, []string{"set", "write", "write"}, 2},
				{"body_partial_timeout", func(s *sendDeadlineIO) {
					s.result = func(i, n int) (int, error) {
						if i == 2 {
							s.now = at
							return 1, timeout
						}
						return n, nil
					}
				}, timeout, []string{"set", "write", "write"}, 2},
				{"full_body_reports_error", func(s *sendDeadlineIO) {
					s.result = func(i, n int) (int, error) {
						if i == 2 {
							s.now = at
							return n, writeFailure
						}
						return n, nil
					}
				}, writeFailure, []string{"set", "write", "write"}, len(op.wire)},
				{"full_body_late_success", func(s *sendDeadlineIO) {
					s.result = func(i, n int) (int, error) {
						if i == 2 {
							s.now = at.Add(time.Nanosecond)
						}
						return n, nil
					}
				}, timeout, []string{"set", "write", "write"}, len(op.wire)},
				{"clear_error", func(s *sendDeadlineIO) { s.clearErr = clear }, clear, []string{"set", "write", "write", "clear"}, len(op.wire)},
				{"clear_at_limit", func(s *sendDeadlineIO) { s.lateClear = true }, timeout, []string{"set", "write", "write", "clear"}, len(op.wire)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					o, s := admitSendDeadline(t, 1, 1, upper)
					alias := *o
					tc.setup(s)
					cause := op.send(o)
					if !errors.Is(cause, tc.cause) {
						t.Fatalf("first cause=%v, want %v", cause, tc.cause)
					}
					assertSendDeadlineStopped(t, o, cause)
					assertSendDeadlineStopped(t, &alias, cause)
					if !slices.Equal(s.events, tc.events) || !bytes.Equal(s.out.Bytes(), op.wire[:tc.sent]) || s.closes != 0 {
						t.Fatalf("trace=%v want=%v bytes=%x want=%x closes=%d", s.events, tc.events, s.out.Bytes(), op.wire[:tc.sent], s.closes)
					}
					for _, d := range s.writeDeadlines {
						if d != at {
							t.Fatalf("fragment used another deadline: %v", d)
						}
					}
					t.Logf("trace=%v bytes=%x writes=%d cause=%v old_deliveries=0 extra_writes=0 closes=0", s.events, s.out.Bytes(), len(s.writeDeadlines), cause)
					if tc.cause == clear {
						fresh, freshWire := admitSendDeadline(t, 1, 1, nil)
						if err := op.send(fresh); err != nil || !bytes.Equal(freshWire.out.Bytes(), op.wire) {
							t.Fatalf("fresh stream: bytes=%x err=%v", freshWire.out.Bytes(), err)
						}
						t.Logf("fresh admitted independent operation wrote %x", freshWire.out.Bytes())
					}
				})
			}
		})
	}
}
