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

// Each chunk takes a distinct underlying read. Time advances only in
// scripted operations; no blocking I/O or timers are needed.
type receiveDeadlineIO struct {
	chunks             [][]byte
	now, active        time.Time
	deadlines          []time.Time
	readDeadlines      []time.Time
	events             []string
	setErr, clearErr   error
	readErr            error
	lateSet, lateClear bool
	lateRead           bool
	written, closes    int
}

func (s *receiveDeadlineIO) SetDeadline(at time.Time) error {
	s.deadlines = append(s.deadlines, at)
	if at.IsZero() {
		s.events = append(s.events, "clear")
		if s.clearErr != nil {
			return s.clearErr
		}
		if s.lateClear {
			s.now = s.active
		}
	} else {
		s.events = append(s.events, "set")
		if s.setErr != nil {
			return s.setErr
		}
		if s.lateSet {
			s.now = at
		}
	}
	s.active = at
	return nil
}

func (s *receiveDeadlineIO) Read(p []byte) (int, error) {
	s.events = append(s.events, "read")
	s.readDeadlines = append(s.readDeadlines, s.active)
	if s.active.IsZero() {
		return 0, errors.New("test stream: unbounded read")
	}
	if !s.now.Before(s.active) {
		return 0, os.ErrDeadlineExceeded
	}
	if len(s.chunks) == 0 {
		s.now = s.active
		return 0, s.readErr
	}
	n := copy(p, s.chunks[0])
	s.chunks[0] = s.chunks[0][n:]
	if len(s.chunks[0]) == 0 {
		s.chunks = s.chunks[1:]
	}
	if s.lateRead {
		s.now = s.active
	}
	return n, nil
}

func (s *receiveDeadlineIO) Write(p []byte) (int, error) {
	s.events = append(s.events, "write")
	s.written += len(p)
	return len(p), nil
}

func (s *receiveDeadlineIO) Close() error {
	s.closes++
	return nil
}

func admitReceiveDeadline(t *testing.T, version byte, prefetch []byte, later ...[]byte) (*OutboundTransport, *receiveDeadlineIO) {
	t.Helper()
	h, hello := helloDeadlineVector(version) // fixed wire fixture, not the encoder
	s := &receiveDeadlineIO{
		chunks: append([][]byte{append(hello, prefetch...)}, later...),
		now:    time.Unix(100, 0), readErr: os.ErrDeadlineExceeded,
	}
	helloLimit := time.Unix(105, 0)
	o, err := newOutboundTransportWithDeadline(s, h, func(peer TransportHello) (bool, error) {
		s.events = append(s.events, "gate")
		return peer == h, nil
	}, helloLimit, func() time.Time { return s.now })
	if err != nil {
		t.Fatal(err)
	}
	if peer, err := o.ExchangeHello(); err != nil || peer != h || o.Stage() != OutboundPayloads ||
		!slices.Equal(s.events, []string{"set", "write", "write", "read", "gate", "clear"}) ||
		!slices.Equal(s.deadlines, []time.Time{helloLimit, {}}) ||
		!slices.Equal(s.readDeadlines, []time.Time{helloLimit}) || !s.active.IsZero() {
		t.Fatalf("expected HELLO and prefetch in one read: peer=%+v stage=%v err=%v deadlines=%v read_deadlines=%v events=%v",
			peer, o.Stage(), err, s.deadlines, s.readDeadlines, s.events)
	}
	s.events, s.deadlines, s.readDeadlines = nil, nil, nil
	s.now = time.Unix(106, 0) // already beyond the unrelated HELLO deadline
	return o, s
}

func TestClassifiedUntilUsesIndependentBudgetsForPrefetchedFrames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		wire    []byte
	}{
		{"raw_v0", 0, []byte{2, 0xff, 8, 3, 0x20, 1, 2}},
		{"envelope_v1", 1, []byte{4, 0x12, 2, 0xff, 8, 5, 0x12, 3, 0x20, 1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := admitReceiveDeadline(t, tc.version, tc.wire)
			alias := *o
			written := s.written
			a, b := time.Unix(110, 0), time.Unix(115, 0)
			first, err := o.ReadClassifiedUntil(a)
			if err != nil || first.UpperPayload != nil || first.Control == nil ||
				first.Control.Kind != TransportPing || !bytes.Equal(first.Control.Body, []byte{8}) ||
				!slices.Equal(s.events, []string{"set", "clear"}) {
				t.Fatalf("first: %+v err=%v events=%v", first, err, s.events)
			}
			s.now = time.Unix(111, 0)
			second, err := alias.ReadClassifiedUntil(b)
			if err != nil || second.Control != nil || !bytes.Equal(second.UpperPayload, []byte{0x20, 1, 2}) ||
				!slices.Equal(s.events, []string{"set", "clear", "set", "clear"}) ||
				!slices.Equal(s.deadlines, []time.Time{a, {}, b, {}}) ||
				len(s.readDeadlines) != 0 || !s.active.IsZero() || s.written != written || s.closes != 0 {
				t.Fatalf("second: %+v err=%v events=%v deadlines=%v read_deadlines=%v", second, err, s.events, s.deadlines, s.readDeadlines)
			}
			t.Logf("prefetch=%d deadlines=%d/clear,%d/clear events=%v controls=1 upper=1 underlying_reads=0 auto_writes=0",
				len(tc.wire), a.Unix(), b.Unix(), s.events)
		})
	}
}

func TestClassifiedUntilCompletesHalfFrameOnOriginalStream(t *testing.T) {
	o, s := admitReceiveDeadline(t, 1, []byte{5, 0x12}, []byte{3, 0x20}, []byte{1, 2})
	at := time.Unix(110, 0)
	m, err := o.ReadClassifiedUntil(at)
	if err != nil || m.Control != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) ||
		!slices.Equal(s.events, []string{"set", "read", "read", "clear"}) ||
		!slices.Equal(s.deadlines, []time.Time{at, {}}) ||
		!slices.Equal(s.readDeadlines, []time.Time{at, at}) {
		t.Fatalf("half frame: result=%+v err=%v deadline=%v read_deadlines=%v events=%v", m, err, s.deadlines, s.readDeadlines, s.events)
	}
	t.Logf("prefetch=0512 trace=%v both_reads_at=%d delivered=%x", s.events, at.Unix(), m.UpperPayload)
}

func TestClassifiedUntilLocalErrorsDoNotConsumeFrame(t *testing.T) {
	at := time.Unix(110, 0)
	wire := []byte{5, 0x12, 3, 0x20, 1, 2}
	h, hello := helloDeadlineVector(1)
	t.Run("no_capability", func(t *testing.T) {
		var writes bytes.Buffer
		r := bytes.NewReader(append(hello, wire...))
		o, err := NewOutboundTransport(r, &writes, h, func(TransportHello) (bool, error) { return true, nil })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.ExchangeHello(); err != nil || r.Len() != 0 {
			t.Fatalf("HELLO and prefetch: %v; unread=%d", err, r.Len())
		}
		written := writes.Len()
		if m, err := o.ReadClassifiedUntil(at); m.UpperPayload != nil || m.Control != nil ||
			err != ErrOutboundReadDeadlineUnsupported || o.Stage() != OutboundPayloads {
			t.Fatalf("unsupported: %+v %v stage=%v", m, err, o.Stage())
		}
		if m, err := o.ReadClassified(); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) || writes.Len() != written {
			t.Fatalf("legacy frame lost: %+v %v", m, err)
		}
		t.Log("unsupported: no frame consumed; explicit legacy read delivers 200102")
	})
	t.Run("zero", func(t *testing.T) {
		o, s := admitReceiveDeadline(t, 1, wire)
		if m, err := o.ReadClassifiedUntil(time.Time{}); m.UpperPayload != nil || m.Control != nil ||
			err != ErrOutboundReadDeadlineRequired || o.Stage() != OutboundPayloads || len(s.events) != 0 {
			t.Fatalf("zero: %+v %v stage=%v events=%v", m, err, o.Stage(), s.events)
		}
		if m, err := o.ReadClassifiedUntil(at); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) {
			t.Fatalf("zero consumed the frame: %+v %v", m, err)
		}
		t.Log("zero: no stream action; corrected bounded read delivers 200102")
	})
}

func TestClassifiedUntilTerminalErrorsRetireTheOriginalStream(t *testing.T) {
	at := time.Unix(110, 0)
	upper := []byte{5, 0x12, 3, 0x20, 1, 2}
	ping := []byte{4, 0x12, 2, 0xff, 8}
	timeout := os.ErrDeadlineExceeded
	install := errors.New("install rejected")
	clear := errors.New("clear rejected")
	readFailure := errors.New("read failed")
	for _, tc := range []struct {
		name     string
		prefetch []byte
		later    [][]byte
		change   func(*receiveDeadlineIO)
		cause    error
		events   []string
	}{
		{"equal_full_cache", upper, nil, func(s *receiveDeadlineIO) { s.now = at }, timeout, nil},
		{"past_half_cache", []byte{5, 0x12}, nil, func(s *receiveDeadlineIO) { s.now = at.Add(time.Second) }, timeout, nil},
		{"install_error", upper, nil, func(s *receiveDeadlineIO) { s.setErr = install }, install, []string{"set"}},
		{"install_late", upper, nil, func(s *receiveDeadlineIO) { s.lateSet = true }, timeout, []string{"set"}},
		{"prefix_timeout", []byte{0x85}, nil, nil, timeout, []string{"set", "read"}},
		{"body_timeout", []byte{5, 0x12}, nil, nil, timeout, []string{"set", "read"}},
		{"body_read_error_at_limit", []byte{5, 0x12}, nil, func(s *receiveDeadlineIO) { s.readErr = readFailure }, readFailure, []string{"set", "read"}},
		{"late_complete", nil, [][]byte{upper}, func(s *receiveDeadlineIO) { s.lateRead = true }, timeout, []string{"set", "read"}},
		{"clear_error_with_control", ping, nil, func(s *receiveDeadlineIO) { s.clearErr = clear }, clear, []string{"set", "clear"}},
		{"clear_at_limit", upper, nil, func(s *receiveDeadlineIO) { s.lateClear = true }, timeout, []string{"set", "clear"}},
		{"repeated_hello", append([]byte{3, 0x12, 1, 0xfd}, upper...), nil, nil, ErrOutboundRepeatedHello, []string{"set"}},
		{"disconnect_with_following_frame", append([]byte{5, 0x12, 3, 0xfb, 8, 7}, upper...), nil, nil, ErrTransportDisconnected, []string{"set"}},
		{"eof", nil, nil, func(s *receiveDeadlineIO) { s.readErr = io.EOF }, io.EOF, []string{"set", "read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := admitReceiveDeadline(t, 1, tc.prefetch, tc.later...)
			alias := *o
			if tc.change != nil {
				tc.change(s)
			}
			written := s.written
			m, cause := o.ReadClassifiedUntil(at)
			if m.Control != nil || m.UpperPayload != nil || !errors.Is(cause, tc.cause) {
				t.Fatalf("first result=%+v err=%v want %v", m, cause, tc.cause)
			}
			if tc.cause == ErrTransportDisconnected {
				var notice TransportDisconnectError
				if !errors.As(cause, &notice) || !notice.HasReason || notice.Reason != 7 {
					t.Fatalf("lost peer reason: %v", cause)
				}
			}
			for _, handle := range []*OutboundTransport{o, &alias} {
				if handle.Stage() != OutboundStopped {
					t.Fatalf("phase after failure: %v", handle.Stage())
				}
				if again, err := handle.ReadClassifiedUntil(at.Add(time.Second)); err != cause || again.Control != nil || again.UpperPayload != nil {
					t.Fatalf("retry leaked output or cause: %+v %v", again, err)
				}
				if raw, err := handle.ReadPayload(); err != cause || raw != nil {
					t.Fatalf("raw leaked output or cause: %x %v", raw, err)
				}
				if err := handle.WritePayload([]byte{0x20, 1, 2}); err != cause {
					t.Fatalf("retired writer lost cause: %v", err)
				}
				if err := handle.RequestDisconnect(); err != cause {
					t.Fatalf("retired exit attempted: %v", err)
				}
			}
			if !slices.Equal(s.events, tc.events) || s.written != written || s.closes != 0 {
				t.Fatalf("events=%v want=%v, written=%d/%d closes=%d", s.events, tc.events, s.written, written, s.closes)
			}
			for _, d := range s.readDeadlines {
				if d != at {
					t.Fatalf("unexpected I/O deadline: %v", d)
				}
			}
			t.Logf("prefetch=%x trace=%v cause=%v old_deliveries=0 additional_writes=0 closes=0", tc.prefetch, s.events, cause)
			if tc.cause == clear {
				fresh, _ := admitReceiveDeadline(t, 1, upper)
				if msg, err := fresh.ReadClassifiedUntil(at); err != nil || !bytes.Equal(msg.UpperPayload, []byte{0x20, 1, 2}) {
					t.Fatalf("fresh receive: %+v %v", msg, err)
				}
				t.Log("fresh bounded stream delivers 200102")
			}
		})
	}
}
