package p2p_test

import (
	"bytes"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type staticValidatedSegmented struct {
	*staticTransportMemory
	caps []int
}

func (s *staticValidatedSegmented) Read(p []byte) (int, error) {
	if len(s.caps) != 0 {
		p, s.caps = p[:min(len(p), s.caps[0])], s.caps[1:]
	}
	return s.staticTransportMemory.Read(p)
}

func requireStaticValidatedEmpty(t *testing.T, msg nilewire.ValidatedClassifiedMessage, err, want error) {
	t.Helper()
	if err != want || msg.KeepAlive != nil || msg.UnverifiedControl != nil || msg.UpperPayload != nil {
		t.Fatalf("result=%+v err=%v want empty and %v", msg, err, want)
	}
}

func requireStaticValidatedInert(t *testing.T, owner *p2p.NileStaticTransport, f *staticTransportFixture, src p2p.NileSyncSource, at time.Time, want error) {
	t.Helper()
	s := f.stream
	events, deadlines, sent := slices.Clone(s.events), slices.Clone(s.deadlines), bytes.Clone(s.out.Bytes())
	unread, active, gates, closes := s.in.Len(), s.active, f.gates, s.closes
	before := owner.Snapshot()
	msg, err := owner.ReadValidatedClassifiedUntil(src, at)
	requireStaticValidatedEmpty(t, msg, err, want)
	if owner.Snapshot() != before || !slices.Equal(s.events, events) || !slices.Equal(s.deadlines, deadlines) ||
		!bytes.Equal(s.out.Bytes(), sent) || s.in.Len() != unread || s.active != active || f.gates != gates || s.closes != closes {
		t.Fatalf("rejected read changed bound state: snapshot=%+v events=%v unread=%d gates=%d",
			owner.Snapshot(), s.events, s.in.Len(), f.gates)
	}
}

func TestNileStaticTransportValidatedReadSeparatesLayersOnBoundFlow(t *testing.T) {
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	id := [64]byte{2}
	for _, tc := range []struct {
		name  string
		split bool
	}{
		{"prefetched", false},
		{"segmented", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// v1, hand-framed: uncompressed Ping, Pong, opaque Status, and
			// two upper-layer messages. Positive ts=1 has no lower age bound.
			pending := []byte{
				5, 0x12, 3, 0xff, 0x08, 1,
				5, 0x12, 3, 0xfe, 0x08, 1,
				4, 0x12, 2, 0xfc, 0x08,
				4, 0x12, 2, 0x22, 0xc0,
				4, 0x12, 2, 0x23, 0xc0,
			}
			f := newStaticTransportFixture(t, id, id, pending)
			stream := &staticValidatedSegmented{staticTransportMemory: f.stream}
			if tc.split {
				stream.caps = []int{len(f.hello) + 1, 2}
			}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			at := time.Now().Add(time.Minute)
			requireStaticValidatedInert(t, owner, f, src, at, p2p.ErrNileStaticTransportWrongSource)
			if err := owner.Bind(src, stream, f.cfg, f.local, id[:], func(h nilewire.TransportHello) (bool, error) {
				f.gates++
				stream.events = append(stream.events, "gate")
				return h.From.NodeID == id && h.NetworkID == 201910292, nil
			}, at); err != nil {
				t.Fatal(err)
			}
			wrong := p2p.NileSyncSource{Peer: "B", Connection: 101}
			requireStaticValidatedInert(t, &alias, f, wrong, at, p2p.ErrNileStaticTransportWrongSource)
			requireStaticValidatedInert(t, owner, f, p2p.NileSyncSource{}, at, p2p.ErrNileStaticTransportInvalidSource)
			if _, err := alias.ExchangeHello(src); err != nil || f.gates != 1 || !bytes.Equal(stream.out.Bytes(), f.hello) ||
				!slices.Equal(stream.events, []string{"set", "write", "write", "read", "gate", "clear"}) ||
				owner.Snapshot().Stage != nilewire.OutboundPayloads {
				t.Fatalf("admission: err=%v gate=%d events=%v", err, f.gates, stream.events)
			}
			requireStaticValidatedInert(t, owner, f, wrong, time.Time{}, p2p.ErrNileStaticTransportWrongSource)
			requireStaticValidatedInert(t, &alias, f, src, time.Time{}, nilewire.ErrOutboundReadDeadlineRequired)

			for i, tag := range []byte{0xff, 0xfe, 0xfc, 0x22, 0x23} {
				start, sets := len(stream.events), len(stream.deadlines)
				until := at.Add(time.Duration(i+1) * time.Second)
				msg, err := owner.ReadValidatedClassifiedUntil(src, until)
				if err != nil {
					t.Fatalf("delivery 0x%02x: %v", tag, err)
				}
				switch tag {
				case 0xff, 0xfe:
					if msg.KeepAlive == nil || msg.KeepAlive.Kind != nilewire.TransportControlKind(tag) ||
						msg.KeepAlive.TimestampMillis != 1 || msg.UnverifiedControl != nil || msg.UpperPayload != nil {
						t.Fatalf("keepalive 0x%02x: %+v", tag, msg)
					}
				case 0xfc:
					if msg.KeepAlive != nil || msg.UpperPayload != nil || msg.UnverifiedControl == nil ||
						msg.UnverifiedControl.Kind != nilewire.TransportStatus || !bytes.Equal(msg.UnverifiedControl.Body, []byte{8}) {
						t.Fatalf("unverified status: %+v", msg)
					}
				default:
					if msg.KeepAlive != nil || msg.UnverifiedControl != nil || !bytes.Equal(msg.UpperPayload, []byte{tag, 0xc0}) {
						t.Fatalf("upper 0x%02x: %+v", tag, msg)
					}
				}
				want := []string{"set", "clear"}
				if i == 0 && tc.split {
					want = []string{"set", "read", "read", "clear"}
				}
				if !slices.Equal(stream.events[start:], want) ||
					!slices.Equal(stream.deadlines[sets:], []time.Time{until, {}}) ||
					alias.Snapshot().Stage != nilewire.OutboundPayloads || f.gates != 1 || stream.closes != 0 ||
					!bytes.Equal(stream.out.Bytes(), f.hello) {
					t.Fatalf("frame 0x%02x trace=%v deadline=%v extra sent=%d",
						tag, stream.events[start:], stream.deadlines[sets:], stream.out.Len()-len(f.hello))
				}
				t.Logf("tag=%02x operations=%v upper=%x validated=%t unverified=%t extra_writes=0",
					tag, stream.events[start:], msg.UpperPayload, msg.KeepAlive != nil, msg.UnverifiedControl != nil)
			}
			msg, err := alias.ReadValidatedClassifiedUntil(src, at)
			requireStaticValidatedEmpty(t, msg, err, io.EOF)
			if owner.Snapshot().Stage != nilewire.OutboundStopped || !bytes.Equal(stream.out.Bytes(), f.hello) {
				t.Fatalf("stream did not end without replay: snapshot=%+v bytes=%d", owner.Snapshot(), stream.out.Len())
			}
		})
	}
}

func TestNileStaticTransportValidatedReadFailureStopsAliasesAndAllowsFreshGeneration(t *testing.T) {
	old := p2p.NileSyncSource{Peer: "A", Connection: 101}
	next := p2p.NileSyncSource{Peer: "A", Connection: 102}
	id := [64]byte{2}
	for _, tc := range []struct {
		name    string
		frame   []byte
		cause   error
		expired bool
	}{
		{"zero_timestamp", []byte{5, 0x12, 3, 0xff, 8, 0}, nilewire.ErrTransportKeepAliveTimestamp, false},
		{"malformed_scalar", []byte{5, 0x12, 3, 0xfe, 8, 0x80}, nilewire.ErrTransportKeepAliveProto, false},
		{"already_expired", []byte{5, 0x12, 3, 0xff, 8, 1}, os.ErrDeadlineExceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Now().Add(time.Minute)
			f := newStaticTransportFixture(t, id, id, append(bytes.Clone(tc.frame), 4, 0x12, 2, 0x22, 0xc0))
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if err := f.bind(owner, old, at); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, &alias, old, f, at)
			until, wantTrace := at, []string{"set", "clear"}
			var wantDeadlines []time.Time
			if tc.expired {
				until, wantTrace = time.Unix(1, 0), nil
			} else {
				wantDeadlines = []time.Time{until, {}}
			}
			msg, err := owner.ReadValidatedClassifiedUntil(old, until)
			requireStaticValidatedEmpty(t, msg, err, tc.cause)
			s := f.stream
			snap := alias.Snapshot()
			if snap.Stage != nilewire.OutboundStopped || snap.BoundGeneration != 101 ||
				snap.HighestReservedGeneration != 101 || !snap.CanBindNewGeneration ||
				!slices.Equal(s.events[6:], wantTrace) || !slices.Equal(s.deadlines[2:], wantDeadlines) ||
				f.gates != 1 || !bytes.Equal(s.out.Bytes(), f.hello) || s.closes != 0 {
				t.Fatalf("failure snapshot=%+v trace=%v extra_sent=%d", snap, s.events[6:], s.out.Len()-len(f.hello))
			}
			requireStaticValidatedInert(t, &alias, f, old, at, tc.cause)
			requireStaticValidatedInert(t, owner, f, old, at, tc.cause)
			rejectStaticTransportOperations(t, &alias, old, tc.cause, f, at)
			requireStaticNotifyNoIO(t, owner, old, at, tc.cause, f)
			t.Logf("generation=101 cause=%v trace=%v extra_writes=0 no_cached_delivery", tc.cause, s.events[6:])

			fresh := newStaticTransportFixture(t, id, id, []byte{5, 0x12, 3, 0xfe, 8, 1, 4, 0x12, 2, 0x23, 0xc0})
			if err := fresh.bind(owner, old, at); err != p2p.ErrNileStaticTransportGeneration {
				t.Fatalf("retired generation reused: %v", err)
			}
			if err := fresh.bind(owner, next, at); err != nil {
				t.Fatal(err)
			}
			requireStaticValidatedInert(t, &alias, fresh, old, at, p2p.ErrNileStaticTransportWrongSource)
			requireStaticTransportExchange(t, &alias, next, fresh, at)
			requireStaticValidatedInert(t, owner, fresh, old, at, p2p.ErrNileStaticTransportWrongSource)
			if m, err := alias.ReadValidatedClassifiedUntil(next, at); err != nil || m.KeepAlive == nil ||
				m.KeepAlive.Kind != nilewire.TransportPong || m.KeepAlive.TimestampMillis != 1 {
				t.Fatalf("fresh keepalive: %+v err=%v", m, err)
			}
			if m, err := owner.ReadValidatedClassifiedUntil(next, at); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x23, 0xc0}) ||
				!slices.Equal(fresh.stream.events[6:], []string{"set", "clear", "set", "clear"}) ||
				!bytes.Equal(fresh.stream.out.Bytes(), fresh.hello) {
				t.Fatalf("fresh upper: %+v err=%v trace=%v", m, err, fresh.stream.events)
			}
			t.Log("generation=102 recovered: validated pong then upper=23c0; late source rejected without I/O")
		})
	}
}

func TestNileStaticTransportValidatedReadLeavesLegacyClassificationUnchanged(t *testing.T) {
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	id := [64]byte{2}
	at := time.Now().Add(time.Minute)
	f := newStaticTransportFixture(t, id, id, []byte{5, 0x12, 3, 0xff, 8, 0, 4, 0x12, 2, 0x22, 0xc0})
	owner := p2p.NewNileStaticTransport()
	if err := f.bind(owner, src, at); err != nil {
		t.Fatal(err)
	}
	requireStaticTransportExchange(t, owner, src, f, at)
	m, err := owner.ReadClassifiedUntil(src, at)
	if err != nil || m.Control == nil || m.Control.Kind != nilewire.TransportPing || !bytes.Equal(m.Control.Body, []byte{8, 0}) || m.UpperPayload != nil {
		t.Fatalf("legacy zero timestamp: %+v err=%v", m, err)
	}
	n, err := owner.ReadClassifiedUntil(src, at)
	if err != nil || n.Control != nil || !bytes.Equal(n.UpperPayload, []byte{0x22, 0xc0}) ||
		!slices.Equal(f.stream.events[6:], []string{"set", "clear", "set", "clear"}) ||
		!bytes.Equal(f.stream.out.Bytes(), f.hello) || owner.Snapshot().Stage != nilewire.OutboundPayloads {
		t.Fatalf("legacy upper frame: %+v err=%v trace=%v", n, err, f.stream.events)
	}
	t.Logf("classification only: kind=%x body=%x next-opaque=%x", byte(m.Control.Kind), m.Control.Body, n.UpperPayload)
}
