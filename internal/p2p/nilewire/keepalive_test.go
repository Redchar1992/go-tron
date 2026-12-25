package nilewire

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"slices"
	"testing"
	"time"
)

type keepAliveMemory struct {
	*receiveDeadlineIO
	samples   []time.Time
	atReadEnd time.Time
	atClear   time.Time
}

func (s *keepAliveMemory) Read(p []byte) (int, error) {
	n, err := s.receiveDeadlineIO.Read(p)
	if n != 0 && !s.atReadEnd.IsZero() {
		s.now = s.atReadEnd
	}
	return n, err
}

func (s *keepAliveMemory) SetDeadline(at time.Time) error {
	err := s.receiveDeadlineIO.SetDeadline(at)
	if at.IsZero() && !s.atClear.IsZero() {
		s.now = s.atClear
	}
	return err
}

func newKeepAliveMemory(t *testing.T, version byte, prefetch []byte, later ...[]byte) (*OutboundTransport, *keepAliveMemory) {
	t.Helper()
	h, hello := helloDeadlineVector(version)
	s := &keepAliveMemory{receiveDeadlineIO: &receiveDeadlineIO{
		chunks: append([][]byte{append(hello, prefetch...)}, later...),
		now:    time.UnixMilli(500), readErr: os.ErrDeadlineExceeded,
	}}
	o, err := newOutboundTransportWithDeadline(s, h, func(TransportHello) (bool, error) { return true, nil },
		time.UnixMilli(750), func() time.Time { s.samples = append(s.samples, s.now); return s.now })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.ExchangeHello(); err != nil {
		t.Fatal(err)
	}
	s.events, s.deadlines, s.readDeadlines, s.samples = nil, nil, nil, nil
	s.written = 0
	s.now = time.UnixMilli(1000)
	return o, s
}

func keepAliveTestFrame(version byte, body []byte) []byte {
	if version == 0 {
		return append([]byte{byte(len(body))}, body...)
	}
	// Fixed small uncompressed v1 envelope: field #2, length, bytes.
	return append([]byte{byte(2 + len(body)), 0x12, byte(len(body))}, body...)
}

func keepAliveTestBytes(t *testing.T, raw string) []byte {
	t.Helper()
	p, err := hex.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func requireKeepAliveStopped(t *testing.T, o *OutboundTransport, s *keepAliveMemory, cause error, until time.Time) {
	t.Helper()
	events, deadlines, samples := slices.Clone(s.events), slices.Clone(s.deadlines), slices.Clone(s.samples)
	alias := *o
	for _, h := range []*OutboundTransport{o, &alias} {
		if m, err := h.ReadValidatedClassifiedUntil(until); err != cause ||
			m.KeepAlive != nil || m.UnverifiedControl != nil || m.UpperPayload != nil {
			t.Fatalf("old validated result=%+v err=%v", m, err)
		}
		assertSendDeadlineStopped(t, h, cause)
	}
	if !slices.Equal(s.events, events) || !slices.Equal(s.deadlines, deadlines) ||
		!slices.Equal(s.samples, samples) || s.written != 0 || s.closes != 0 {
		t.Fatalf("terminal flow attempted I/O or clock: %v", s.events)
	}
}

func TestTransportKeepAliveValidatedTimestampVectors(t *testing.T) {
	until := time.UnixMilli(2500)
	for _, version := range []byte{0, 1} {
		t.Run("v"+string('0'+version), func(t *testing.T) {
			for _, tc := range []struct {
				name, raw string
				ts        int64
				want      error
			}{
				{"zero", "ff0800", 0, ErrTransportKeepAliveTimestamp},
				{"negative_int64", "fe08ffffffffffffffffff01", 0, ErrTransportKeepAliveTimestamp},
				{"one_no_lower_age_bound", "ff0801", 1, nil},
				{"inclusive_future_limit", "fe08d00f", 2000, nil},
				{"one_past_limit", "fe08d10f", 0, ErrTransportKeepAliveTimestamp},
				{"missing", "ff", 0, ErrTransportKeepAliveTimestamp},
				{"wrong_field_wire_type_is_unknown", "ff0a0101", 0, ErrTransportKeepAliveTimestamp},
				{"duplicate_last_wins", "ff080008d00f", 2000, nil},
				{"duplicate_last_zero", "fe08010800", 0, ErrTransportKeepAliveTimestamp},
				{"ignore_unknown_fields", "fe10071a0208010801", 1, nil},
				{"truncated_scalar", "ff08d0", 0, ErrTransportKeepAliveProto},
				{"malformed_unknown_after_valid", "ff0801120200", 0, ErrTransportKeepAliveProto},
			} {
				t.Run(tc.name, func(t *testing.T) {
					body := keepAliveTestBytes(t, tc.raw)
					frame := keepAliveTestFrame(version, body)
					next := keepAliveTestFrame(version, []byte{0x22, 0xc0})
					prefetched, segments := append(bytes.Clone(frame), next...), [][]byte(nil)
					wantTrace := []string{"set", "clear"}
					if version == 1 {
						prefetched = bytes.Clone(frame[:1])
						segments = [][]byte{frame[1:3], append(bytes.Clone(frame[3:]), next...)}
						wantTrace = []string{"set", "read", "read", "clear"}
					}
					o, s := newKeepAliveMemory(t, version, prefetched, segments...)
					got, err := o.ReadValidatedClassifiedUntil(until)
					if err != tc.want || got.UnverifiedControl != nil || got.UpperPayload != nil ||
						!slices.Equal(s.events, wantTrace) || !slices.Equal(s.deadlines, []time.Time{until, {}}) ||
						s.written != 0 || len(s.samples) == 0 {
						t.Fatalf("frame %s: result=%+v err=%v want=%v trace=%v", tc.raw, got, err, tc.want, s.events)
					}
					for _, sampled := range s.samples {
						if sampled.UnixMilli() != 1000 {
							t.Fatalf("unexpected sample=%v", sampled)
						}
					}
					if tc.want == nil {
						if got.KeepAlive == nil || *got.KeepAlive != (ValidatedKeepAlive{Kind: TransportControlKind(body[0]), TimestampMillis: tc.ts}) {
							t.Fatalf("wrong observation: %+v", got.KeepAlive)
						}
						reads := len(s.readDeadlines)
						if nextMsg, err := o.ReadValidatedClassifiedUntil(until); err != nil ||
							!bytes.Equal(nextMsg.UpperPayload, []byte{0x22, 0xc0}) || len(s.readDeadlines) != reads {
							t.Fatalf("second frame consumed or altered: %+v %v", nextMsg, err)
						}
					} else {
						if got.KeepAlive != nil {
							t.Fatalf("invalid frame produced %+v", *got.KeepAlive)
						}
						requireKeepAliveStopped(t, o, s, err, until)
					}
					t.Logf("wire=%x arrival_ms=1000 trace=%v validated=%t timestamp=%d writes=0 err=%v", frame, wantTrace, got.KeepAlive != nil, tc.ts, err)
				})
			}
		})
	}
}

func TestTransportKeepAliveSamplesReadCompletionBeforeDeadlineClear(t *testing.T) {
	at := time.UnixMilli(1000)
	until := time.UnixMilli(2500)
	for _, tc := range []struct {
		name    string
		arrived time.Time
		clear   time.Time
		want    error
	}{
		{"just_before_millisecond", at.Add(-time.Nanosecond), at.Add(2 * time.Millisecond), ErrTransportKeepAliveTimestamp},
		{"on_millisecond", at, time.Time{}, nil},
		{"frame_completed_at_deadline", until, time.Time{}, os.ErrDeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := keepAliveTestFrame(1, []byte{0xfe, 8, 0xd0, 0x0f})
			o, s := newKeepAliveMemory(t, 1, nil, frame)
			s.now, s.atReadEnd, s.atClear = at.Add(-time.Millisecond), tc.arrived, tc.clear
			got, err := o.ReadValidatedClassifiedUntil(until)
			if err != tc.want || (got.KeepAlive != nil) != (tc.want == nil) || s.written != 0 {
				t.Fatalf("completion=%v result=%+v err=%v want=%v", tc.arrived, got, err, tc.want)
			}
			if tc.want == nil && got.KeepAlive.TimestampMillis != 2000 {
				t.Fatalf("unexpected timestamp=%d", got.KeepAlive.TimestampMillis)
			}
			if tc.want != nil {
				requireKeepAliveStopped(t, o, s, err, until)
			}
			wantTrace := []string{"set", "read", "clear"}
			if tc.want == os.ErrDeadlineExceeded {
				wantTrace = []string{"set", "read"}
			}
			if !slices.Equal(s.events, wantTrace) || !slices.Contains(s.samples, tc.arrived) {
				t.Fatalf("read order=%v samples=%v", s.events, s.samples)
			}
			t.Logf("start_ms=999 completion=%s clear_at=%s trace=%v err=%v", tc.arrived, tc.clear, s.events, err)
		})
	}
	// Even a local clock at the largest representable Unix millisecond
	// cannot overflow the inclusive future allowance.
	const maxBody = "08ffffffffffffffff7f"
	if got, err := validateKeepAliveTimestamp(keepAliveTestBytes(t, maxBody), time.UnixMilli(math.MaxInt64)); err != nil || got != math.MaxInt64 {
		t.Fatalf("int64 limit=%d err=%v", got, err)
	}
}

func TestTransportKeepAliveLeavesStatusAndUpperClassified(t *testing.T) {
	for _, version := range []byte{0, 1} {
		t.Run("v"+string('0'+version), func(t *testing.T) {
			var joined []byte
			for _, raw := range [][]byte{{0xfc, 0x08}, {0x22, 0xc0}, {0x23, 0xc0}, {0xff, 8, 1}} {
				joined = append(joined, keepAliveTestFrame(version, raw)...)
			}
			o, s := newKeepAliveMemory(t, version, joined)
			until := time.UnixMilli(2500)
			if m, err := o.ReadValidatedClassifiedUntil(until); err != nil || m.KeepAlive != nil ||
				m.UpperPayload != nil || m.UnverifiedControl == nil || m.UnverifiedControl.Kind != TransportStatus ||
				!bytes.Equal(m.UnverifiedControl.Body, []byte{0x08}) {
				t.Fatalf("status should only be classified: %+v %v", m, err)
			}
			for _, tag := range []byte{0x22, 0x23} {
				if m, err := o.ReadValidatedClassifiedUntil(until); err != nil || m.KeepAlive != nil ||
					m.UnverifiedControl != nil || !bytes.Equal(m.UpperPayload, []byte{tag, 0xc0}) {
					t.Fatalf("upper-layer bytes changed: %+v %v", m, err)
				}
			}
			if m, err := o.ReadValidatedClassifiedUntil(until); err != nil || m.KeepAlive == nil ||
				m.KeepAlive.Kind != TransportPing || m.KeepAlive.TimestampMillis != 1 ||
				!slices.Equal(s.events, []string{"set", "clear", "set", "clear", "set", "clear", "set", "clear"}) || s.written != 0 {
				t.Fatalf("expected one logical frame per call: %+v %v trace=%v", m, err, s.events)
			}
			t.Log("delivery: classified fc08, upper 22c0, upper 23c0, validated ff0801; underlying reads=0 writes=0")
		})
	}
}

func TestTransportKeepAlivePreservesOriginalDeadlineErrorsAndRecovers(t *testing.T) {
	until := time.UnixMilli(2500)
	malformed := keepAliveTestFrame(1, []byte{0xff, 0x08})
	clearErr := errors.New("test: clearing read deadline failed")
	readErr := errors.New("test: transport read failed")
	for _, tc := range []struct {
		name string
		wire []byte
		set  func(*keepAliveMemory)
		want error
	}{
		{"deadline_before_io", malformed, func(s *keepAliveMemory) { s.now = until }, os.ErrDeadlineExceeded},
		{"read_error", nil, func(s *keepAliveMemory) { s.readErr = readErr }, readErr},
		{"clear_error_before_validation_error", malformed, func(s *keepAliveMemory) { s.clearErr = clearErr }, clearErr},
		{"duplicate_hello_before_validation", keepAliveTestFrame(1, []byte{0xfd}), func(*keepAliveMemory) {}, ErrOutboundRepeatedHello},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := newKeepAliveMemory(t, 1, tc.wire)
			tc.set(s)
			m, err := o.ReadValidatedClassifiedUntil(until)
			if !errors.Is(err, tc.want) || m.KeepAlive != nil || m.UnverifiedControl != nil || m.UpperPayload != nil ||
				(tc.want == os.ErrDeadlineExceeded && len(s.events) != 0) {
				t.Fatalf("result=%+v err=%v want=%v events=%v", m, err, tc.want, s.events)
			}
			requireKeepAliveStopped(t, o, s, err, until)
			t.Logf("original cause=%v trace=%v delivery=0 writes=0", err, s.events)
		})
	}
	fresh, s := newKeepAliveMemory(t, 1, keepAliveTestFrame(1, []byte{0xfe, 8, 1}))
	if _, err := fresh.ReadValidatedClassifiedUntil(time.Time{}); err != ErrOutboundReadDeadlineRequired ||
		len(s.events) != 0 || len(s.samples) != 0 {
		t.Fatalf("zero local deadline touched fresh stream: err=%v trace=%v", err, s.events)
	}
	if m, err := fresh.ReadValidatedClassifiedUntil(until); err != nil || m.KeepAlive == nil ||
		m.KeepAlive.Kind != TransportPong || m.KeepAlive.TimestampMillis != 1 || s.written != 0 {
		t.Fatalf("fresh stream failed to deliver: %+v err=%v", m, err)
	}
	t.Log("fresh stream: zero deadline leaves prefetch unchanged, then validated fe0801")

	h, hello := helloDeadlineVector(0)
	wire := bytes.NewReader(append(hello, 3, 0xff, 8, 0))
	var writes bytes.Buffer
	legacy, err := NewOutboundTransport(wire, &writes, h, func(TransportHello) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExchangeHello(); err != nil {
		t.Fatal(err)
	}
	before := writes.Len()
	if _, err := legacy.ReadValidatedClassifiedUntil(until); err != ErrOutboundReadDeadlineUnsupported || legacy.Stage() != OutboundPayloads {
		t.Fatalf("unsupported deadline changed stage: %v %v", err, legacy.Stage())
	}
	if got, err := legacy.ReadClassified(); err != nil || got.Control == nil ||
		got.Control.Kind != TransportPing || !bytes.Equal(got.Control.Body, []byte{8, 0}) || writes.Len() != before {
		t.Fatalf("legacy prefetch was consumed: %+v %v", got, err)
	}
}
