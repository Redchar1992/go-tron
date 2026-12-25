package p2p_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func requireBoundPongRejection(t *testing.T, owner *p2p.NileStaticTransport, f *staticTransportFixture, src p2p.NileSyncSource, until time.Time, want error) {
	t.Helper()
	s := f.stream
	stage := owner.Snapshot()
	events, deadlines, sent := slices.Clone(s.events), slices.Clone(s.deadlines), bytes.Clone(s.out.Bytes())
	unread, gate, active, closes := s.in.Len(), f.gates, s.active, s.closes
	if err := owner.WritePongUntil(src, until); err != want {
		t.Fatalf("source %v: err=%v want=%v", src, err, want)
	}
	if owner.Snapshot() != stage || !slices.Equal(s.events, events) ||
		!slices.Equal(s.deadlines, deadlines) || !bytes.Equal(s.out.Bytes(), sent) ||
		s.in.Len() != unread || f.gates != gate || s.active != active || s.closes != closes {
		t.Fatalf("rejected Pong touched flow: snapshot=%+v events=%v", owner.Snapshot(), s.events)
	}
}

func requireExplicitBoundPong(t *testing.T, owner *p2p.NileStaticTransport, f *staticTransportFixture, src p2p.NileSyncSource, until time.Time) {
	t.Helper()
	s := f.stream
	events, bytesBefore, sets := len(s.events), s.out.Len(), len(s.deadlines)
	state, unread, gates, closes := owner.Snapshot(), s.in.Len(), f.gates, s.closes
	before := time.Now().UnixMilli()
	err := owner.WritePongUntil(src, until)
	after := time.Now().UnixMilli()
	wire := s.out.Bytes()[bytesBefore:]
	if err != nil || len(wire) < 6 || int(wire[0]) != len(wire)-1 || wire[1] != 0x12 ||
		int(wire[2]) != len(wire)-3 || wire[3] != 0xfe || wire[4] != 0x08 {
		t.Fatalf("not one v1 framed Pong with field 1: err=%v wire=%x", err, wire)
	}
	ts, n := binary.Uvarint(wire[5:])
	if n <= 0 || n != len(wire)-5 || ts < uint64(before) || ts > uint64(after) ||
		!slices.Equal(s.events[events:], []string{"set", "write", "write", "clear"}) ||
		!slices.Equal(s.deadlines[sets:], []time.Time{until, {}}) ||
		owner.Snapshot() != state || s.in.Len() != unread || f.gates != gates || s.closes != closes {
		t.Fatalf("bounded Pong: ts=%d local range=[%d,%d] wire=%x trace=%v", ts, before, after, wire, s.events[events:])
	}
	t.Logf("source=%v v1 bytes=%d timestamp within local write interval; read_delta=0 write_delta=2 set_delta=2", src, len(wire))
}

func TestNileStaticTransportWritePongIsExplicitAndBoundToCurrentGeneration(t *testing.T) {
	a101 := p2p.NileSyncSource{Peer: "A", Connection: 101}
	a102 := p2p.NileSyncSource{Peer: "A", Connection: 102}
	id := [64]byte{2}
	at := time.Now().Add(time.Minute)
	pending := []byte{5, 0x12, 3, 0xff, 8, 9, 4, 0x12, 2, 0x23, 0xc0}
	owner := p2p.NewNileStaticTransport()
	alias := *owner
	old := newStaticTransportFixture(t, id, id, pending)
	requireBoundPongRejection(t, owner, old, a101, at, p2p.ErrNileStaticTransportWrongSource)
	if err := old.bind(owner, a101, at); err != nil {
		t.Fatal(err)
	}
	requireBoundPongRejection(t, &alias, old, p2p.NileSyncSource{Peer: "B", Connection: 101}, at, p2p.ErrNileStaticTransportWrongSource)
	requireStaticTransportExchange(t, owner, a101, old, at)
	if m, err := owner.ReadValidatedClassifiedUntil(a101, at); err != nil || m.KeepAlive == nil ||
		m.KeepAlive.Kind != nilewire.TransportPing || m.KeepAlive.TimestampMillis != 9 ||
		!bytes.Equal(old.stream.out.Bytes(), old.hello) {
		t.Fatalf("Ping unexpectedly answered: %+v %v", m, err)
	}
	pongLike := []byte{0xfe, 8, 9}
	events := len(old.stream.events)
	if err := owner.WriteUpperPayloadUntil(a101, pongLike, at); !errors.Is(err, nilewire.ErrOutboundUpperTransportTag) ||
		len(old.stream.events) != events || !bytes.Equal(old.stream.out.Bytes(), old.hello) {
		t.Fatalf("upper-layer Pong tag leaked: %v", err)
	}
	requireBoundPongRejection(t, &alias, old, a101, time.Time{}, nilewire.ErrOutboundWriteDeadlineRequired)
	requireExplicitBoundPong(t, &alias, old, a101, at)
	if m, err := alias.ReadValidatedClassifiedUntil(a101, at); err != nil ||
		!bytes.Equal(m.UpperPayload, []byte{0x23, 0xc0}) || !slices.Equal(old.stream.events[len(old.stream.events)-2:], []string{"set", "clear"}) {
		t.Fatalf("subsequent upper frame lost: %+v %v", m, err)
	}
	if err := alias.StopLocally(a101); err != nilewire.ErrOutboundStoppedLocally {
		t.Fatal(err)
	}
	requireBoundPongRejection(t, owner, old, a101, at, nilewire.ErrOutboundStoppedLocally)
	fresh := newStaticTransportFixture(t, id, id, pending)
	if err := fresh.bind(&alias, a101, at); err != p2p.ErrNileStaticTransportGeneration {
		t.Fatalf("retired generation reused: %v", err)
	}
	if err := fresh.bind(&alias, a102, at); err != nil {
		t.Fatal(err)
	}
	requireBoundPongRejection(t, owner, fresh, a101, at, p2p.ErrNileStaticTransportWrongSource)
	requireStaticTransportExchange(t, owner, a102, fresh, at)
	requireBoundPongRejection(t, &alias, fresh, a101, at, p2p.ErrNileStaticTransportWrongSource)
	requireBoundPongRejection(t, owner, fresh, p2p.NileSyncSource{}, at, p2p.ErrNileStaticTransportInvalidSource)
	requireExplicitBoundPong(t, owner, fresh, a102, at)
	if m, err := alias.ReadValidatedClassifiedUntil(a102, at); err != nil || m.KeepAlive == nil || m.KeepAlive.TimestampMillis != 9 {
		t.Fatalf("explicit write consumed current prefetch: %+v %v", m, err)
	}
	t.Log("stale A/101 and upper fe both inert; A/102 explicit Pong works without consuming its cached Ping")
}

func TestNileStaticTransportWritePongKeepsFirstFailure(t *testing.T) {
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	id := [64]byte{2}
	writeErr := errors.New("test: Pong body partially written")
	for _, tc := range []struct {
		name   string
		cause  error
		events []string
	}{
		{"expired", os.ErrDeadlineExceeded, nil},
		{"partial", writeErr, []string{"set", "write", "write"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStaticTransportFixture(t, id, id, []byte{4, 0x12, 2, 0x23, 0xc0})
			s := &staticNotifyFault{staticTransportMemory: f.stream}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			at := time.Now().Add(time.Minute)
			if err := owner.Bind(src, s, f.cfg, f.local, f.wantID[:], func(h nilewire.TransportHello) (bool, error) {
				f.gates++
				s.events = append(s.events, "gate")
				return h.From.NodeID == id, nil
			}, at); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, &alias, src, f, at)
			s.armed = true
			until := at
			if tc.cause == writeErr {
				s.cutAt, s.bytes, s.writeErr = 2, 1, writeErr
			} else {
				until = time.Unix(1, 0)
			}
			err := owner.WritePongUntil(src, until)
			wire := s.out.Bytes()[len(f.hello):]
			if err != tc.cause || !slices.Equal(s.events[6:], tc.events) ||
				owner.Snapshot().Stage != nilewire.OutboundStopped || s.closes != 0 {
				t.Fatalf("failure: err=%v trace=%v bytes=%x", err, s.events[6:], wire)
			}
			if (tc.cause == writeErr && (len(wire) != 2 || wire[1] != 0x12)) ||
				(tc.cause != writeErr && len(wire) != 0) {
				t.Fatalf("unexpected bytes after failure: %x", wire)
			}
			requireBoundPongRejection(t, &alias, f, src, at, err)
			rejectStaticTransportOperations(t, owner, src, err, f, at)
			t.Logf("source=%v written=%x first_cause=%v no retry or prefetched delivery", src, wire, err)
		})
	}
}
