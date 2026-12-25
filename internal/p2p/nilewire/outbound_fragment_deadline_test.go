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

// A conforming memory stream: the last successful fragment can consume
// the remaining time, and any actual late call is counted then rejected.
type fragmentDeadlineIO struct {
	*sendDeadlineIO
	readCut, writeCut int
	before            time.Duration // positive for a fragment finishing before expiry
	report            error         // optional real error on that fragment
	lateCalls         int
	readBytes         int
	allowUntimed      bool
}

func (s *fragmentDeadlineIO) Read(p []byte) (int, error) {
	if s.active.IsZero() && s.allowUntimed {
		s.events = append(s.events, "read")
		s.readDeadlines = append(s.readDeadlines, time.Time{})
		if len(s.chunks) == 0 {
			return 0, io.EOF
		}
		n := copy(p, s.chunks[0])
		s.chunks[0] = s.chunks[0][n:]
		if len(s.chunks[0]) == 0 {
			s.chunks = s.chunks[1:]
		}
		s.readBytes += n
		return n, nil
	}
	if !s.now.Before(s.active) {
		s.lateCalls++
	}
	n, err := s.sendDeadlineIO.Read(p)
	s.readBytes += n
	if len(s.readDeadlines) == s.readCut && err == nil {
		s.now = s.active.Add(-s.before)
		return n, s.report
	}
	return n, err
}

func (s *fragmentDeadlineIO) Write(p []byte) (int, error) {
	if !s.now.Before(s.active) {
		s.lateCalls++
	}
	n, err := s.sendDeadlineIO.Write(p)
	if len(s.writeDeadlines) == s.writeCut && err == nil {
		s.now = s.active.Add(-s.before)
		return n, s.report
	}
	return n, err
}

func fragmentDeadlineTestIO(chunks ...[]byte) *fragmentDeadlineIO {
	return &fragmentDeadlineIO{sendDeadlineIO: &sendDeadlineIO{
		receiveDeadlineIO: &receiveDeadlineIO{chunks: chunks, now: time.Unix(100, 0), readErr: os.ErrDeadlineExceeded},
	}}
}

func (s *fragmentDeadlineIO) resetTrace() {
	s.readCut, s.writeCut, s.readBytes = 0, 0, 0
	s.events, s.deadlines, s.readDeadlines, s.writeDeadlines = nil, nil, nil, nil
	s.out.Reset()
}

func newFragmentDeadlineHandle(t *testing.T, s *fragmentDeadlineIO, local TransportHello, target []byte, gate OutboundAdmission) *OutboundTransport {
	t.Helper()
	at := time.Unix(105, 0)
	now := func() time.Time { return s.now }
	var o *OutboundTransport
	var err error
	if target == nil {
		o, err = newOutboundTransportWithDeadline(s, local, gate, at, now)
	} else {
		o, err = newOutboundTransportForStaticPeer(s, local, target, gate, at, now)
	}
	if err != nil || len(s.events) != 0 {
		t.Fatalf("construction: err=%v events=%v", err, s.events)
	}
	return o
}

func TestOutboundFragmentDeadlineStopsBeforeNextUnderlyingIO(t *testing.T) {
	local, localHello := helloDeadlineVector(1)
	peerID := local.From.NodeID
	peerID[63] = 9
	staticHello := staticPeerHello(peerID, 17, 0, '2', false)
	upper := []byte{5, 0x12, 3, 0x20, 1, 2}
	failed := errors.New("underlying fragment returned an error")
	timeout := os.ErrDeadlineExceeded
	for _, tc := range []struct {
		name              string
		static            bool
		phase             string
		hello, prefetch   []byte
		tail              [][]byte
		readCut, writeCut int
		fault             error
		want              error
		events            []string
		readBytes         int
		wrote             []byte
	}{
		{"hello_write", false, "hello", localHello, nil, nil, 0, 1, nil, timeout,
			[]string{"set", "write"}, 0, localHello[:1]},
		{"static_hello_write", true, "hello", staticHello, nil, nil, 0, 1, nil, timeout,
			[]string{"set", "write"}, 0, localHello[:1]},
		{"hello_read_prefix", false, "hello", localHello[:1], nil, [][]byte{localHello[1:]}, 1, 0, nil, timeout,
			[]string{"set", "write", "write", "read"}, 1, localHello},
		{"static_hello_read_mid_body", true, "hello", staticHello[:1], nil, [][]byte{staticHello[1:3], staticHello[3:5], staticHello[5:]}, 3, 0, nil, timeout,
			[]string{"set", "write", "write", "read", "read", "read"}, 5, localHello},
		{"hello_write_real_error", false, "hello", localHello, nil, nil, 0, 1, failed, failed,
			[]string{"set", "write"}, 0, localHello[:1]},
		{"payload_read_prefix", false, "read", localHello, nil, [][]byte{upper[:1], upper[1:]}, 1, 0, nil, timeout,
			[]string{"set", "read"}, 1, nil},
		{"payload_read_mid_body_with_prefetch", false, "read", localHello, upper[:2], [][]byte{upper[2:3], upper[3:4], upper[4:]}, 2, 0, nil, timeout,
			[]string{"set", "read", "read"}, 2, nil},
		{"payload_read_real_error", false, "read", localHello, upper[:2], [][]byte{upper[2:3], upper[3:]}, 1, 0, failed, failed,
			[]string{"set", "read"}, 1, nil},
		{"payload_write_existing_guard", false, "write", localHello, upper, nil, 0, 1, nil, timeout,
			[]string{"set", "write"}, 0, upper[:1]},
		{"exit_write_existing_guard", false, "exit", localHello, upper, nil, 0, 1, nil, timeout,
			[]string{"set", "write"}, 0, upper[:1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fragmentDeadlineTestIO(append([][]byte{append(bytes.Clone(tc.hello), tc.prefetch...)}, tc.tail...)...)
			var target []byte
			if tc.static {
				target = peerID[:]
			}
			gates := 0
			o := newFragmentDeadlineHandle(t, s, local, target, func(TransportHello) (bool, error) {
				s.events = append(s.events, "gate")
				gates++
				return true, nil
			})
			alias := *o
			at := time.Unix(105, 0)
			var cause error
			if tc.phase == "hello" {
				s.readCut, s.writeCut, s.report = tc.readCut, tc.writeCut, tc.fault
				h, err := o.ExchangeHello()
				if h != (TransportHello{}) || gates != 0 {
					t.Fatalf("partial HELLO reached admission: gate=%d", gates)
				}
				cause = err
			} else {
				if _, err := o.ExchangeHello(); err != nil || gates != 1 || s.lateCalls != 0 {
					t.Fatalf("setup HELLO: %v gate=%d late=%d", err, gates, s.lateCalls)
				}
				s.resetTrace()
				s.now, at = time.Unix(106, 0), time.Unix(110, 0)
				s.readCut, s.writeCut, s.report = tc.readCut, tc.writeCut, tc.fault
				switch tc.phase {
				case "read":
					m, err := o.ReadClassifiedUntil(at)
					if m.UpperPayload != nil || m.Control != nil {
						t.Fatalf("expired read returned %+v", m)
					}
					cause = err
				case "write":
					cause = o.WritePayloadUntil([]byte{0x20, 1, 2}, at)
				case "exit":
					cause = o.RequestDisconnectUntil(at)
				}
			}
			if cause != tc.want {
				t.Fatalf("first cause=%v want=%v", cause, tc.want)
			}
			assertSendDeadlineStopped(t, o, cause)
			assertSendDeadlineStopped(t, &alias, cause)
			if _, err := alias.ExchangeHello(); err != cause {
				t.Fatalf("old HELLO lost the first cause: %v", err)
			}
			if !slices.Equal(s.events, tc.events) || !slices.Equal(s.deadlines, []time.Time{at}) ||
				s.readBytes != tc.readBytes || !bytes.Equal(s.out.Bytes(), tc.wrote) || s.lateCalls != 0 ||
				!s.now.Equal(at) || s.closes != 0 {
				t.Fatalf("events=%v want=%v deadlines=%v bytes_read=%d bytes_written=%d late_calls=%d closes=%d",
					s.events, tc.events, s.deadlines, s.readBytes, s.out.Len(), s.lateCalls, s.closes)
			}
			for _, active := range append(slices.Clone(s.readDeadlines), s.writeDeadlines...) {
				if !active.Equal(at) {
					t.Fatalf("underlying call used %v, wanted %v", active, at)
				}
			}
			t.Logf("trace=%v deadline=%d actual_reads=%d bytes_read=%d actual_writes=%d bytes_written=%d late_calls=%d gate=%d deliveries=0 cause=%v",
				s.events, at.Unix(), len(s.readDeadlines), s.readBytes, len(s.writeDeadlines), s.out.Len(), s.lateCalls, gates, cause)
			if tc.name == "static_hello_read_mid_body" {
				fresh := fragmentDeadlineTestIO(staticHello[:1], append(bytes.Clone(staticHello[1:]), upper...))
				freshGates := 0
				next := newFragmentDeadlineHandle(t, fresh, local, peerID[:], func(h TransportHello) (bool, error) {
					freshGates++
					return h.From.NodeID == peerID, nil
				})
				if _, err := next.ExchangeHello(); err != nil || freshGates != 1 {
					t.Fatalf("fresh static flow exchange: %v gates=%d", err, freshGates)
				}
				if m, err := next.ReadClassifiedUntil(time.Unix(110, 0)); err != nil ||
					!bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) || fresh.lateCalls != 0 {
					t.Fatalf("fresh static flow read: %+v %v", m, err)
				}
				t.Log("fresh static flow delivered 200102 after admission=1")
			}
		})
	}
}

func TestOutboundFragmentDeadlineKeepsBufferedBytesAndChangesBudget(t *testing.T) {
	local, _ := helloDeadlineVector(1)
	target := local.From.NodeID
	target[63] = 9
	peer := staticPeerHello(target, 17, 0, '2', false)
	f1 := []byte{5, 0x12, 3, 0x20, 1, 2}
	f2 := []byte{5, 0x12, 3, 0x20, 3, 4}
	f3 := []byte{5, 0x12, 3, 0x20, 5, 6}
	at := func(sec int64) time.Time { return time.Unix(sec, 0) }
	s := fragmentDeadlineTestIO(peer[:1], append(bytes.Clone(peer[1:]), f1[:2]...),
		append(bytes.Clone(f1[2:]), f2[:1]...), append(bytes.Clone(f2[1:]), f3[:2]...), f3[2:])
	s.readCut, s.before = 1, time.Nanosecond
	gates := 0
	o := newFragmentDeadlineHandle(t, s, local, target[:], func(p TransportHello) (bool, error) {
		s.events = append(s.events, "gate")
		gates++
		return p.From.NodeID == target && s.now.Equal(at(105).Add(-time.Nanosecond)), nil
	})
	h, err := o.ExchangeHello()
	if err != nil || h.From.NodeID != target || gates != 1 || !slices.Equal(s.readDeadlines, []time.Time{at(105), at(105)}) ||
		!slices.Equal(s.events, []string{"set", "write", "write", "read", "read", "gate", "clear"}) {
		t.Fatalf("static handshake did not complete before deadline: err=%v gate=%d events=%v", err, gates, s.events)
	}
	t.Logf("new static flow: hello_deadline=105 continued at 105-1ns reads=%d bytes_read=%d gate=%d", len(s.readDeadlines), s.readBytes, gates)
	for i, tc := range []struct {
		deadline int64
		upper    []byte
		read     int
	}{
		{110, []byte{0x20, 1, 2}, 5},
		{115, []byte{0x20, 3, 4}, 7},
	} {
		s.resetTrace()
		s.now, s.readCut = at(tc.deadline-4), 1
		m, err := o.ReadClassifiedUntil(at(tc.deadline))
		if err != nil || !bytes.Equal(m.UpperPayload, tc.upper) || m.Control != nil ||
			!slices.Equal(s.events, []string{"set", "read", "clear"}) ||
			!slices.Equal(s.deadlines, []time.Time{at(tc.deadline), {}}) ||
			!slices.Equal(s.readDeadlines, []time.Time{at(tc.deadline)}) || s.readBytes != tc.read ||
			!s.active.IsZero() || s.lateCalls != 0 {
			t.Fatalf("bounded read[%d]: %+v err=%v events=%v used=%v bytes_read=%d", i, m, err, s.events, s.readDeadlines, s.readBytes)
		}
		t.Logf("operation=%d current_deadline=%d trace=%v bytes_read=%d delivered=%x", i, tc.deadline, s.events, s.readBytes, m.UpperPayload)
	}
	s.resetTrace()
	s.now, s.allowUntimed = at(116), true
	p, err := o.ReadPayload()
	if err != nil || !bytes.Equal(p, []byte{0x20, 5, 6}) ||
		!slices.Equal(s.events, []string{"read"}) || !slices.Equal(s.readDeadlines, []time.Time{{}}) ||
		s.readBytes != 4 || s.lateCalls != 0 || len(s.chunks) != 0 || s.closes != 0 {
		t.Fatalf("untimed read inherited deadline or lost prefetch: %x %v events=%v used=%v bytes=%d", p, err, s.events, s.readDeadlines, s.readBytes)
	}
	t.Logf("untimed read at 116: underlying_deadline=zero retained_prefetch=2 bytes_read=%d delivered=%x late_calls=0", s.readBytes, p)
}
