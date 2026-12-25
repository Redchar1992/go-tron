package nilewire

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

type helloDeadlineIO struct {
	t          *testing.T
	now, limit time.Time
	active     time.Time
	in         *bytes.Reader
	out        bytes.Buffer
	events     []string
	deadlines  []time.Time
	writes     int
	closes     int
	stallWrite int
	stallRead  bool
	lateSet    bool
	lateWrite  bool
	lateRead   bool
	lateClear  bool
	setErr     error
	clearErr   error
}

func (s *helloDeadlineIO) SetDeadline(at time.Time) error {
	s.deadlines = append(s.deadlines, at)
	if at.IsZero() {
		s.events = append(s.events, "clear")
		if s.clearErr != nil {
			return s.clearErr
		}
		s.active = at
		if s.lateClear {
			s.now = s.limit
		}
		return nil
	}
	s.events = append(s.events, "set")
	if s.setErr != nil {
		return s.setErr
	}
	s.active = at
	if s.lateSet {
		s.now = at
	}
	return nil
}

func (s *helloDeadlineIO) Read(p []byte) (int, error) {
	s.events = append(s.events, "read")
	if !s.active.IsZero() && !s.now.Before(s.active) {
		return 0, os.ErrDeadlineExceeded
	}
	if s.in.Len() == 0 && s.stallRead {
		s.requireDeadline()
		s.now = s.active
		return 0, os.ErrDeadlineExceeded
	}
	n, err := s.in.Read(p)
	if s.lateRead {
		s.now = s.active
	}
	return n, err
}

func (s *helloDeadlineIO) Write(p []byte) (int, error) {
	s.events = append(s.events, "write")
	s.writes++
	s.requireDeadline()
	if s.writes == s.stallWrite {
		s.now = s.active
		return 0, os.ErrDeadlineExceeded
	}
	n, err := s.out.Write(p)
	if s.writes == 2 && s.lateWrite {
		s.now = s.active
	}
	return n, err
}

func (s *helloDeadlineIO) Close() error {
	s.closes++
	return nil
}

func (s *helloDeadlineIO) requireDeadline() {
	s.t.Helper()
	if s.active.IsZero() || !s.active.Equal(s.limit) || !s.now.Before(s.active) {
		s.t.Fatalf("non-current or renewed deadline: active=%v want=%v now=%v", s.active, s.limit, s.now)
	}
}

func helloDeadlineVector(version byte) (TransportHello, []byte) {
	// Hand assembled: endpoint 1 with IPv4 text, port 42, 64-byte node ID;
	// network 17, timestamp 13, version 1 when not using the proto3 default.
	h := TransportHello{
		From:      HelloEndpoint{IPv4: "192.0.2.1", Port: 42, NodeID: [64]byte{1}},
		NetworkID: 17,
		Timestamp: 13,
		Version:   int32(version),
	}
	p := []byte{0xfd, 0x0a, 79, 0x0a, 9}
	p = append(p, "192.0.2.1"...)
	p = append(p, 0x10, 42, 0x1a, 64)
	p = append(p, h.From.NodeID[:]...)
	p = append(p, 0x10, 17, 0x20, 13)
	if version != 0 {
		p = append(p, 0x28, version)
	}
	return h, append([]byte{byte(len(p))}, p...)
}

func newHelloDeadlineIO(t *testing.T, wire []byte) *helloDeadlineIO {
	t.Helper()
	now := time.Unix(100, 0)
	return &helloDeadlineIO{t: t, now: now, limit: now.Add(5 * time.Second), in: bytes.NewReader(wire)}
}

func openHelloDeadline(t *testing.T, s *helloDeadlineIO, local TransportHello, gate OutboundAdmission) *OutboundTransport {
	t.Helper()
	o, err := newOutboundTransportWithDeadline(s, local, gate, s.limit, func() time.Time { return s.now })
	if err != nil || o.Stage() != OutboundNew || len(s.events) != 0 {
		t.Fatalf("construction: handle=%v err=%v events=%v", o, err, s.events)
	}
	return o
}

func TestOutboundHelloDeadlinePublicEntryCannotUseUnboundedExchange(t *testing.T) {
	local, wire := helloDeadlineVector(0)
	for _, tc := range []struct {
		name  string
		limit time.Time
		want  error
	}{
		{"zero", time.Time{}, ErrOutboundHelloDeadlineRequired},
		{"expired", time.Unix(1, 0), os.ErrDeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := newHelloDeadlineIO(t, wire)
			o, err := NewOutboundTransportWithDeadline(stream, local, nil, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			alias := *o
			if h, err := alias.ExchangeHello(); err != tc.want || h != (TransportHello{}) ||
				o.Stage() != OutboundStopped || len(stream.events) != 0 {
				t.Fatalf("public bounded entry escaped via copied handle: %v %v %v", h, err, stream.events)
			}
		})
	}
	if o, err := NewOutboundTransportWithDeadline(nil, local, nil, time.Unix(1, 0)); o != nil || err != ErrOutboundLocalHello {
		t.Fatalf("nil stream: %v, %v", o, err)
	}
}

func TestOutboundHelloDeadlineStopsWithFirstCause(t *testing.T) {
	local, hello := helloDeadlineVector(1)
	queued := append(bytes.Clone(hello), 5, 0x12, 3, 0x20, 1, 2)
	deadline := os.ErrDeadlineExceeded
	gateCause := errors.New("gate failed")
	setCause := errors.New("deadline install failed")
	clearCause := errors.New("deadline clear failed")
	for _, tc := range []struct {
		name      string
		configure func(*helloDeadlineIO)
		gateLate  bool
		denied    bool
		gateErr   error
		want      error
		trace     string
		unread    int // expected unread bytes in the underlying stream
		sent      int // expected emitted bytes, including any partial write
	}{
		{"at_entry", func(s *helloDeadlineIO) { s.now = s.limit }, false, false, nil, deadline, "", len(queued), 0},
		{"install_error", func(s *helloDeadlineIO) { s.setErr = setCause }, false, false, nil, setCause, "set", len(queued), 0},
		{"install_returns_at_limit", func(s *helloDeadlineIO) { s.lateSet = true }, false, false, nil, deadline, "set", len(queued), 0},
		{"write_prefix_timeout", func(s *helloDeadlineIO) { s.stallWrite = 1 }, false, false, nil, deadline, "set write", len(queued), 0},
		{"write_body_timeout", func(s *helloDeadlineIO) { s.stallWrite = 2 }, false, false, nil, deadline, "set write write", len(queued), 1},
		{"write_full_at_limit", func(s *helloDeadlineIO) { s.lateWrite = true }, false, false, nil, deadline, "set write write", len(queued), len(hello)},
		{"read_prefix_timeout", func(s *helloDeadlineIO) { s.in.Reset([]byte{0x80}); s.stallRead = true }, false, false, nil, deadline, "set write write read read", 0, len(hello)},
		{"read_body_timeout", func(s *helloDeadlineIO) { s.in.Reset(hello[:5]); s.stallRead = true }, false, false, nil, deadline, "set write write read read", 0, len(hello)},
		{"read_complete_at_limit", func(s *helloDeadlineIO) { s.lateRead = true }, false, false, nil, deadline, "set write write read", 0, len(hello)},
		{"gate_rejected", nil, false, true, nil, ErrOutboundAdmissionRefused, "set write write read gate", 0, len(hello)},
		{"gate_returns_at_limit", nil, true, false, nil, deadline, "set write write read gate", 0, len(hello)},
		{"gate_error_preserved", nil, true, false, gateCause, gateCause, "set write write read gate", 0, len(hello)},
		{"clear_error", func(s *helloDeadlineIO) { s.clearErr = clearCause }, false, false, nil, clearCause, "set write write read gate clear", 0, len(hello)},
		{"clear_returns_at_limit", func(s *helloDeadlineIO) { s.lateClear = true }, false, false, nil, deadline, "set write write read gate clear", 0, len(hello)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := newHelloDeadlineIO(t, queued)
			if tc.configure != nil {
				tc.configure(stream)
			}
			o := openHelloDeadline(t, stream, local, func(h TransportHello) (bool, error) {
				stream.events = append(stream.events, "gate")
				stream.requireDeadline()
				if h != local {
					t.Fatalf("unexpected peer data: %+v", h)
				}
				if tc.gateLate {
					stream.now = stream.limit
				}
				return !tc.denied, tc.gateErr
			})
			alias := *o
			h, cause := o.ExchangeHello()
			if h != (TransportHello{}) || !errors.Is(cause, tc.want) {
				t.Fatalf("exchange: hello=%+v err=%v want %v", h, cause, tc.want)
			}
			for _, handle := range []*OutboundTransport{o, &alias} {
				if handle.Stage() != OutboundStopped {
					t.Fatalf("stage after failure: %v", handle.Stage())
				}
				if h, err := handle.ExchangeHello(); h != (TransportHello{}) || err != cause {
					t.Fatalf("exchange replay: %+v %v", h, err)
				}
				if p, err := handle.ReadPayload(); p != nil || err != cause {
					t.Fatalf("stopped raw read: %x %v", p, err)
				}
				if m, err := handle.ReadClassified(); m.UpperPayload != nil || m.Control != nil || err != cause {
					t.Fatalf("stopped classified read: %+v %v", m, err)
				}
				if err := handle.WritePayload([]byte{0x20, 1, 2}); err != cause {
					t.Fatalf("stopped write: %v", err)
				}
				if err := handle.RequestDisconnect(); err != cause {
					t.Fatalf("stopped disconnect: %v", err)
				}
			}
			if got := strings.Join(stream.events, " "); got != tc.trace ||
				stream.in.Len() != tc.unread || !bytes.Equal(stream.out.Bytes(), hello[:tc.sent]) || stream.closes != 0 {
				t.Fatalf("events=%q want=%q, unread=%d sent=%x closes=%d", got, tc.trace, stream.in.Len(), stream.out.Bytes(), stream.closes)
			}
			t.Logf("events=%q deadline_calls=%d unread=%d sent=%d cause=%v old_deliveries=0 closes=0", tc.trace, len(stream.deadlines), tc.unread, tc.sent, cause)
			if tc.want == clearCause {
				fresh := newHelloDeadlineIO(t, queued)
				next := openHelloDeadline(t, fresh, local, func(TransportHello) (bool, error) { return true, nil })
				if _, err := next.ExchangeHello(); err != nil {
					t.Fatalf("fresh exchange: %v", err)
				}
				if p, err := next.ReadPayload(); !bytes.Equal(p, []byte{0x20, 1, 2}) || err != nil {
					t.Fatalf("fresh payload: %x %v", p, err)
				}
				t.Log("fresh bounded stream delivers 200102")
			}
		})
	}
}

func TestOutboundHelloDeadlineRejectsLateAdmissionWithPrefetch(t *testing.T) {
	local, hello := helloDeadlineVector(0)
	stream := newHelloDeadlineIO(t, append(hello, 3, 0x20, 1, 2))
	o := openHelloDeadline(t, stream, local, func(TransportHello) (bool, error) {
		stream.events = append(stream.events, "gate")
		stream.requireDeadline()
		// Reproduce the baseline probe's budget of 105 and return at 106.
		stream.now = time.Unix(106, 0)
		return true, nil
	})
	h, err := o.ExchangeHello()
	if h != (TransportHello{}) || err != os.ErrDeadlineExceeded || o.Stage() != OutboundStopped {
		t.Fatalf("late gate returned a usable handshake: %+v %v", h, err)
	}
	if p, cause := o.ReadPayload(); p != nil || cause != err || stream.in.Len() != 0 ||
		strings.Join(stream.events, " ") != "set write write read gate" || len(stream.deadlines) != 1 {
		t.Fatalf("late gate leaked prefetch: %x %v events=%v deadlines=%v unread=%d", p, cause, stream.events, stream.deadlines, stream.in.Len())
	}
	t.Logf("deadline=%d admission_return=%d prefetched=4 old_deliveries=0 clears=0", stream.limit.Unix(), stream.now.Unix())
}

func TestOutboundHelloDeadlineClearsBeforeFirstPrefetchedPayload(t *testing.T) {
	for _, tc := range []struct {
		name        string
		local, peer byte
		next        []byte
	}{
		{"raw_0_0", 0, 0, []byte{3, 0x20, 1, 2}},
		{"raw_0_1", 0, 1, []byte{3, 0x20, 1, 2}},
		{"raw_1_0", 1, 0, []byte{3, 0x20, 1, 2}},
		{"envelope_1_1", 1, 1, []byte{5, 0x12, 3, 0x20, 1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, wantSent := helloDeadlineVector(tc.local)
			wantPeer, hello := helloDeadlineVector(tc.peer)
			stream := newHelloDeadlineIO(t, append(hello, tc.next...))
			o := openHelloDeadline(t, stream, local, func(h TransportHello) (bool, error) {
				stream.events = append(stream.events, "gate")
				stream.requireDeadline()
				if h != wantPeer {
					t.Fatalf("gate saw %+v, want %+v", h, wantPeer)
				}
				stream.now = stream.limit.Add(-time.Nanosecond)
				return true, nil
			})
			alias := *o
			if h, err := alias.ExchangeHello(); err != nil || h != wantPeer || o.Stage() != OutboundPayloads {
				t.Fatalf("exchange: hello=%+v err=%v stage=%v", h, err, o.Stage())
			}
			if got := strings.Join(stream.events, " "); got != "set write write read gate clear" ||
				stream.in.Len() != 0 || !bytes.Equal(stream.out.Bytes(), wantSent) ||
				len(stream.deadlines) != 2 || !stream.deadlines[0].Equal(stream.limit) || !stream.deadlines[1].IsZero() || !stream.active.IsZero() {
				t.Fatalf("handoff events=%q unread=%d deadlines=%v active=%v sent=%x", got, stream.in.Len(), stream.deadlines, stream.active, stream.out.Bytes())
			}
			stream.now = stream.limit.Add(time.Second) // original deadline no longer applies
			p, err := o.ReadPayload()
			if !bytes.Equal(p, []byte{0x20, 1, 2}) || err != nil || len(stream.events) != 6 {
				t.Fatalf("expected prefetch with no underlying read: %x %v %v", p, err, stream.events)
			}
			if p, err := alias.ReadPayload(); p != nil || err != io.EOF ||
				strings.Join(stream.events, " ") != "set write write read gate clear read" || stream.closes != 0 {
				t.Fatalf("prefetched payload replayed: %x %v %v", p, err, stream.events)
			}
			t.Logf("set=%d clear=true prefetch=%d first=%x deliveries=1 active_deadline=false", stream.deadlines[0].Unix(), len(tc.next), p)
		})
	}
}
