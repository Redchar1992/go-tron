package p2p_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func requireBoundPingInert(t *testing.T, owner *p2p.NileStaticTransport, f *staticTransportFixture, src p2p.NileSyncSource, until time.Time, want error) {
	t.Helper()
	s := f.stream
	stage := owner.Snapshot()
	events, deadlines, sent := slices.Clone(s.events), slices.Clone(s.deadlines), bytes.Clone(s.out.Bytes())
	unread, gates, active, closes := s.in.Len(), f.gates, s.active, s.closes
	if err := owner.WritePingUntil(src, until); err != want {
		t.Fatalf("Ping for %v: err=%v want=%v", src, err, want)
	}
	if owner.Snapshot() != stage || !slices.Equal(s.events, events) ||
		!slices.Equal(s.deadlines, deadlines) || !bytes.Equal(s.out.Bytes(), sent) ||
		s.in.Len() != unread || f.gates != gates || s.active != active || s.closes != closes {
		t.Fatalf("rejected Ping touched flow: snapshot=%+v trace=%v", owner.Snapshot(), s.events)
	}
}

func requireBoundPingSent(t *testing.T, owner *p2p.NileStaticTransport, f *staticTransportFixture, source p2p.NileSyncSource, at time.Time) {
	t.Helper()
	s := f.stream
	events, sets, sent, state := len(s.events), len(s.deadlines), s.out.Len(), owner.Snapshot()
	unread, gates, closes := s.in.Len(), f.gates, s.closes
	before := time.Now().UnixMilli()
	err := owner.WritePingUntil(source, at)
	after := time.Now().UnixMilli()
	wire := s.out.Bytes()[sent:]
	if err != nil || len(wire) < 6 || int(wire[0]) != len(wire)-1 || wire[1] != 0x12 ||
		int(wire[2]) != len(wire)-3 || wire[3] != 0xff || wire[4] != 8 {
		t.Fatalf("expected one framed v1 Ping with field #1: err=%v wire=%x", err, wire)
	}
	ts, n := binary.Uvarint(wire[5:])
	if n <= 0 || n != len(wire)-5 || ts < uint64(before) || ts > uint64(after) ||
		!slices.Equal(s.events[events:], []string{"set", "write", "write", "clear"}) ||
		!slices.Equal(s.deadlines[sets:], []time.Time{at, {}}) || owner.Snapshot() != state ||
		s.in.Len() != unread || f.gates != gates || s.closes != closes {
		t.Fatalf("bounded Ping ts=%d local_range=%d..%d trace=%v", ts, before, after, s.events[events:])
	}
	t.Logf("source=%v Ping bytes=%d timestamp in local write interval, read_delta=0 write_delta=2 set_delta=2", source, len(wire))
}

func TestNileStaticTransportWritePingRequiresCurrentSourceAndExplicitCall(t *testing.T) {
	a101 := p2p.NileSyncSource{Peer: "A", Connection: 101}
	a102 := p2p.NileSyncSource{Peer: "A", Connection: 102}
	id := [64]byte{2}
	at := time.Now().Add(time.Minute)
	queued := []byte{5, 0x12, 3, 0xfe, 8, 7, 4, 0x12, 2, 0x22, 0xc0}
	owner := p2p.NewNileStaticTransport()
	alias := *owner
	f101 := newStaticTransportFixture(t, id, id, queued)
	requireBoundPingInert(t, owner, f101, a101, at, p2p.ErrNileStaticTransportWrongSource)
	if err := f101.bind(owner, a101, at); err != nil {
		t.Fatal(err)
	}
	requireBoundPingInert(t, &alias, f101, p2p.NileSyncSource{Peer: "B", Connection: 101}, at, p2p.ErrNileStaticTransportWrongSource)
	requireStaticTransportExchange(t, owner, a101, f101, at)
	if m, err := owner.ReadValidatedClassifiedUntil(a101, at); err != nil || m.KeepAlive == nil ||
		m.KeepAlive.Kind != nilewire.TransportPong || m.KeepAlive.TimestampMillis != 7 ||
		!bytes.Equal(f101.stream.out.Bytes(), f101.hello) {
		t.Fatalf("Pong read implicitly wrote: %+v err=%v", m, err)
	}
	events := len(f101.stream.events)
	if err := alias.WriteUpperPayloadUntil(a101, []byte{0xff, 8, 7}, at); !errors.Is(err, nilewire.ErrOutboundUpperTransportTag) ||
		len(f101.stream.events) != events || !bytes.Equal(f101.stream.out.Bytes(), f101.hello) {
		t.Fatalf("upper Ping filter changed: %v", err)
	}
	requireBoundPingInert(t, &alias, f101, a101, time.Time{}, nilewire.ErrOutboundWriteDeadlineRequired)
	requireBoundPingSent(t, &alias, f101, a101, at.Add(time.Second))
	if m, err := alias.ReadValidatedClassifiedUntil(a101, at); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x22, 0xc0}) ||
		!slices.Equal(f101.stream.events[len(f101.stream.events)-2:], []string{"set", "clear"}) {
		t.Fatalf("prefetched upper frame was consumed by Ping: %+v err=%v", m, err)
	}
	if err := owner.StopLocally(a101); err != nilewire.ErrOutboundStoppedLocally {
		t.Fatal(err)
	}
	requireBoundPingInert(t, &alias, f101, a101, at, nilewire.ErrOutboundStoppedLocally)

	f102 := newStaticTransportFixture(t, id, id, queued)
	if err := f102.bind(&alias, a101, at); err != p2p.ErrNileStaticTransportGeneration {
		t.Fatalf("retired generation reused: %v", err)
	}
	if err := f102.bind(&alias, a102, at); err != nil {
		t.Fatal(err)
	}
	requireBoundPingInert(t, owner, f102, a101, at, p2p.ErrNileStaticTransportWrongSource)
	requireStaticTransportExchange(t, &alias, a102, f102, at)
	requireBoundPingInert(t, owner, f102, a101, at, p2p.ErrNileStaticTransportWrongSource)
	requireBoundPingInert(t, &alias, f102, p2p.NileSyncSource{}, at, p2p.ErrNileStaticTransportInvalidSource)
	requireBoundPingSent(t, owner, f102, a102, at)
	if m, err := alias.ReadValidatedClassifiedUntil(a102, at); err != nil ||
		m.KeepAlive == nil || m.KeepAlive.Kind != nilewire.TransportPong || m.KeepAlive.TimestampMillis != 7 {
		t.Fatalf("fresh Ping consumed cached Pong: %+v err=%v", m, err)
	}
	t.Log("A/101 stopped, new A/102 rejects stale Ping and can explicitly send while retaining prefetch")
}

func TestNileStaticTransportWritePingPreservesFailureAndAllowsFreshBind(t *testing.T) {
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	id := [64]byte{2}
	for _, tc := range []struct {
		name   string
		cause  error
		events []string
	}{
		{"expired", os.ErrDeadlineExceeded, nil},
		{"short_write", io.ErrShortWrite, []string{"set", "write", "write"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Now().Add(time.Minute)
			f := newStaticTransportFixture(t, id, id, []byte{4, 0x12, 2, 0x22, 0xc0})
			s := &staticNotifyFault{staticTransportMemory: f.stream}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if err := owner.Bind(src, s, f.cfg, f.local, f.wantID[:], func(h nilewire.TransportHello) (bool, error) {
				f.gates++
				s.events = append(s.events, "gate")
				return h.From.NodeID == f.wantID, nil
			}, at); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, &alias, src, f, at)
			s.armed = true
			until := at
			if tc.cause == io.ErrShortWrite {
				s.cutAt, s.bytes = 2, 1
			} else {
				until = time.Unix(1, 0)
			}
			cause := owner.WritePingUntil(src, until)
			written := s.out.Bytes()[len(f.hello):]
			if cause != tc.cause || owner.Snapshot().Stage != nilewire.OutboundStopped ||
				!slices.Equal(s.events[6:], tc.events) ||
				(tc.cause == io.ErrShortWrite && (len(written) != 2 || written[1] != 0x12)) ||
				(tc.cause != io.ErrShortWrite && len(written) != 0) {
				t.Fatalf("failed Ping: cause=%v sent=%x trace=%v", cause, written, s.events[6:])
			}
			requireBoundPingInert(t, &alias, f, src, at, cause)
			requireStaticNotifyNoIO(t, owner, src, at, cause, f)
			rejectStaticTransportOperations(t, &alias, src, cause, f, at)
			t.Logf("retired source=%v sent=%x first_cause=%v no retry/output of cached upper bytes", src, written, cause)

			fresh := newStaticTransportFixture(t, id, id, nil)
			next := p2p.NileSyncSource{Peer: "A", Connection: 102}
			if err := fresh.bind(owner, next, at); err != nil {
				t.Fatal(err)
			}
			requireBoundPingInert(t, &alias, fresh, src, at, p2p.ErrNileStaticTransportWrongSource)
			requireStaticTransportExchange(t, &alias, next, fresh, at)
			requireBoundPingSent(t, owner, fresh, next, at)
		})
	}
}
