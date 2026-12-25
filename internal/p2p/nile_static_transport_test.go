package p2p_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type staticTransportMemory struct {
	in        *bytes.Reader
	out       bytes.Buffer
	events    []string
	deadlines []time.Time
	active    time.Time
	closes    int
}

func (s *staticTransportMemory) Read(p []byte) (int, error) {
	s.events = append(s.events, "read")
	if s.active.IsZero() {
		return 0, errors.New("unexpected unbounded memory read")
	}
	return s.in.Read(p)
}

func (s *staticTransportMemory) Write(p []byte) (int, error) {
	s.events = append(s.events, "write")
	if s.active.IsZero() {
		return 0, errors.New("unexpected unbounded memory write")
	}
	return s.out.Write(p)
}

func (s *staticTransportMemory) SetDeadline(at time.Time) error {
	s.active = at
	s.deadlines = append(s.deadlines, at)
	if at.IsZero() {
		s.events = append(s.events, "clear")
	} else {
		s.events = append(s.events, "set")
	}
	return nil
}

func (s *staticTransportMemory) Close() error {
	s.closes++
	return nil
}

// Hand-built Nile transport HELLO: framed body with a literal IPv4
// endpoint, port 42, a 64-byte ID, network 201910292, time 13, version 1.
func staticTransportHELLO(id [64]byte, ipLast byte) []byte {
	p := []byte{0xfd, 0x0a, 79, 0x0a, 9}
	p = append(p, "192.0.2."...)
	p = append(p, ipLast, 0x10, 42, 0x1a, 64)
	p = append(p, id[:]...)
	p = append(p, 0x10, 0x94, 0xd0, 0xa3, 0x60, 0x20, 13, 0x28, 1)
	return append([]byte{byte(len(p))}, p...)
}

type staticTransportFixture struct {
	cfg     *config.Config
	local   nilewire.TransportHello
	wantID  [64]byte
	hello   []byte
	stream  *staticTransportMemory
	gates   int
	allow   bool
	wantEnd int
}

func newStaticTransportFixture(t *testing.T, target, claimed [64]byte, queued []byte) *staticTransportFixture {
	t.Helper()
	b, err := os.ReadFile("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	if err = json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	local := nilewire.TransportHello{
		From:      nilewire.HelloEndpoint{IPv4: "192.0.2.1", Port: 42, NodeID: [64]byte{1}},
		NetworkID: 201910292, Version: 1, Timestamp: 13,
	}
	in := append(staticTransportHELLO(claimed, '2'), queued...)
	return &staticTransportFixture{
		cfg: &cfg, local: local, wantID: target, hello: staticTransportHELLO(local.From.NodeID, '1'),
		stream: &staticTransportMemory{in: bytes.NewReader(in)}, allow: true, wantEnd: len(in),
	}
}

func (f *staticTransportFixture) bind(t *p2p.NileStaticTransport, source p2p.NileSyncSource, until time.Time) error {
	return t.Bind(source, f.stream, f.cfg, f.local, f.wantID[:], func(h nilewire.TransportHello) (bool, error) {
		f.gates++
		f.stream.events = append(f.stream.events, "gate")
		return f.allow && h.From.NodeID == f.wantID && h.NetworkID == 201910292 &&
			bytes.Equal(f.stream.out.Bytes(), f.hello), nil
	}, until)
}

func (f *staticTransportFixture) assertUntouched(t *testing.T) {
	t.Helper()
	if len(f.stream.events) != 0 || f.stream.out.Len() != 0 || f.stream.in.Len() != f.wantEnd ||
		f.gates != 0 || !f.stream.active.IsZero() || f.stream.closes != 0 {
		t.Fatalf("untouched flow used: events=%v sent=%d unread=%d gates=%d closes=%d",
			f.stream.events, f.stream.out.Len(), f.stream.in.Len(), f.gates, f.stream.closes)
	}
}

func rejectStaticTransportOperations(t *testing.T, owner *p2p.NileStaticTransport, source p2p.NileSyncSource, cause error, f *staticTransportFixture, deadline time.Time) {
	t.Helper()
	s := f.stream
	events := slices.Clone(s.events)
	deadlines, sent, active := slices.Clone(s.deadlines), bytes.Clone(s.out.Bytes()), s.active
	unread, gates, closes := s.in.Len(), f.gates, s.closes
	if h, err := owner.ExchangeHello(source); h != (nilewire.TransportHello{}) || err != cause {
		t.Fatalf("rejected exchange: err=%v want=%v", err, cause)
	}
	if m, err := owner.ReadClassifiedUntil(source, deadline); m.Control != nil || m.UpperPayload != nil || err != cause {
		t.Fatalf("rejected read: msg=%+v err=%v want=%v", m, err, cause)
	}
	if err := owner.WriteUpperPayloadUntil(source, []byte{0x20, 1, 2}, deadline); err != cause {
		t.Fatalf("rejected write: err=%v want=%v", err, cause)
	}
	if err := owner.StopLocally(source); err != cause {
		t.Fatalf("rejected stop: err=%v want=%v", err, cause)
	}
	if !slices.Equal(s.events, events) || !slices.Equal(s.deadlines, deadlines) ||
		!bytes.Equal(s.out.Bytes(), sent) || s.in.Len() != unread || s.active != active ||
		f.gates != gates || s.closes != closes {
		t.Fatalf("rejected operations touched stream: events=%v sent=%d unread=%d gates=%d closes=%d",
			s.events, s.out.Len(), s.in.Len(), f.gates, s.closes)
	}
}

func requireStaticTransportExchange(t *testing.T, owner *p2p.NileStaticTransport, source p2p.NileSyncSource, f *staticTransportFixture, deadline time.Time) {
	t.Helper()
	s := f.stream
	if h, err := owner.ExchangeHello(source); err != nil || h.From.NodeID != f.wantID ||
		!slices.Equal(s.events, []string{"set", "write", "write", "read", "gate", "clear"}) ||
		!slices.Equal(s.deadlines, []time.Time{deadline, {}}) || !bytes.Equal(s.out.Bytes(), f.hello) ||
		f.gates != 1 || s.in.Len() != 0 || !s.active.IsZero() {
		t.Fatalf("exchange %v: err=%v events=%v bytes=%d unread=%d gates=%d",
			source, err, s.events, s.out.Len(), s.in.Len(), f.gates)
	}
}

func TestNileStaticTransportRejectsOldHandoffAcrossReconnect(t *testing.T) {
	a101 := p2p.NileSyncSource{Peer: "A", Connection: 101}
	a102 := p2p.NileSyncSource{Peer: "A", Connection: 102}
	b103 := p2p.NileSyncSource{Peer: "B", Connection: 103}
	target := [64]byte{2}
	deadline := time.Now().Add(time.Minute)
	f101 := newStaticTransportFixture(t, target, target, []byte{5, 0x12, 3, 0x20, 1, 2})
	f102 := newStaticTransportFixture(t, target, target, []byte{5, 0x12, 3, 0x20, 3, 4})
	secondTarget := [64]byte{3}
	f103 := newStaticTransportFixture(t, secondTarget, secondTarget, []byte{5, 0x12, 3, 0x20, 5, 6})
	owner := p2p.NewNileStaticTransport()
	alias := *owner // a copy before the first bind must track all later binds
	if err := owner.Bind(p2p.NileSyncSource{}, f101.stream, f101.cfg, f101.local, target[:], nil, deadline); err != p2p.ErrNileStaticTransportInvalidSource {
		t.Fatalf("empty bind: %v", err)
	}
	f101.assertUntouched(t)
	if err := f101.bind(owner, a101, deadline); err != nil {
		t.Fatal(err)
	}
	f101.assertUntouched(t)
	if err := f103.bind(&alias, b103, deadline); err != p2p.ErrNileStaticTransportActive {
		t.Fatalf("active attach superseded previous binding: %v", err)
	}
	f103.assertUntouched(t)
	requireStaticTransportExchange(t, &alias, a101, f101, deadline)
	m, err := owner.ReadClassifiedUntil(a101, deadline)
	if err != nil || m.Control != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) {
		t.Fatalf("old handoff: %+v err=%v", m, err)
	}
	oldHandoff := bytes.Clone(m.UpperPayload)
	if err := alias.WriteUpperPayloadUntil(a101, oldHandoff, deadline); err != nil ||
		!bytes.Equal(f101.stream.out.Bytes()[len(f101.hello):], []byte{5, 0x12, 3, 0x20, 1, 2}) {
		t.Fatalf("first generation write: %v sent=%x", err, f101.stream.out.Bytes()[len(f101.hello):])
	}
	if err := owner.StopLocally(a101); err != nilewire.ErrOutboundStoppedLocally {
		t.Fatalf("first stop: %v", err)
	}
	rejectStaticTransportOperations(t, &alias, a101, nilewire.ErrOutboundStoppedLocally, f101, deadline)
	for _, stale := range []p2p.NileSyncSource{a101, {Peer: "B", Connection: 101}, {Peer: "B", Connection: 100}} {
		if err := f102.bind(&alias, stale, deadline); err != p2p.ErrNileStaticTransportGeneration {
			t.Fatalf("reused generation %v accepted: %v", stale, err)
		}
	}
	f102.assertUntouched(t)
	if err := f102.bind(&alias, a102, deadline); err != nil {
		t.Fatal(err)
	}
	f102.assertUntouched(t)
	otherSources := []p2p.NileSyncSource{a101, {Peer: "B", Connection: 102}, {Peer: "A", Connection: 103}}
	for _, stale := range otherSources {
		rejectStaticTransportOperations(t, owner, stale, p2p.ErrNileStaticTransportWrongSource, f102, deadline)
	}
	for _, empty := range []p2p.NileSyncSource{{}, {Peer: "A"}, {Connection: 102}} {
		rejectStaticTransportOperations(t, &alias, empty, p2p.ErrNileStaticTransportInvalidSource, f102, deadline)
	}
	requireStaticTransportExchange(t, owner, a102, f102, deadline)
	for _, stale := range otherSources {
		rejectStaticTransportOperations(t, &alias, stale, p2p.ErrNileStaticTransportWrongSource, f102, deadline)
	}
	if err := owner.WriteUpperPayloadUntil(a101, oldHandoff, deadline); err != p2p.ErrNileStaticTransportWrongSource ||
		f102.stream.out.Len() != len(f102.hello) {
		t.Fatalf("old handoff reached A/102: %v bytes=%d", err, f102.stream.out.Len()-len(f102.hello))
	}
	m, err = alias.ReadClassifiedUntil(a102, deadline)
	if err != nil || m.Control != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 3, 4}) {
		t.Fatalf("current prefetched handoff not retained: %+v %v", m, err)
	}
	if err := owner.WriteUpperPayloadUntil(a102, m.UpperPayload, deadline); err != nil {
		t.Fatal(err)
	}
	wantTrace := []string{"set", "write", "write", "read", "gate", "clear", "set", "clear", "set", "write", "write", "clear"}
	if !slices.Equal(f102.stream.events, wantTrace) ||
		!slices.Equal(f102.stream.deadlines, []time.Time{deadline, {}, deadline, {}, deadline, {}}) ||
		!bytes.Equal(f102.stream.out.Bytes()[len(f102.hello):], []byte{5, 0x12, 3, 0x20, 3, 4}) {
		t.Fatalf("new flow trace=%v written=%x deadlines=%v", f102.stream.events, f102.stream.out.Bytes()[len(f102.hello):], f102.stream.deadlines)
	}
	t.Logf("A/101 sent=%x; A/102 old handoff=%x blocked with zero side effects; current sent=%x trace=%v",
		f101.stream.out.Bytes()[len(f101.hello):], oldHandoff, f102.stream.out.Bytes()[len(f102.hello):], f102.stream.events)
	if err := alias.StopLocally(a102); err != nilewire.ErrOutboundStoppedLocally {
		t.Fatal(err)
	}
	if err := f103.bind(owner, p2p.NileSyncSource{Peer: "B", Connection: 102}, deadline); err != p2p.ErrNileStaticTransportGeneration {
		t.Fatalf("new peer could roll the floor back: %v", err)
	}
	if err := f103.bind(owner, b103, deadline); err != nil {
		t.Fatal(err)
	}
	requireStaticTransportExchange(t, &alias, b103, f103, deadline)
	rejectStaticTransportOperations(t, &alias, a102, p2p.ErrNileStaticTransportWrongSource, f103, deadline)
	if m, err := owner.ReadClassifiedUntil(b103, deadline); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 5, 6}) {
		t.Fatalf("new peer read: %+v err=%v", m, err)
	}
	if err := alias.StopLocally(b103); err != nilewire.ErrOutboundStoppedLocally || f101.stream.closes+f102.stream.closes+f103.stream.closes != 0 {
		t.Fatalf("new peer stop: %v", err)
	}
	t.Log("B/103 uses a fresh flow and target ID; prior A/102 cannot read, write, exchange or stop it")
}

func TestNileStaticTransportRetainsTerminalCausesAndRequiresFreshBind(t *testing.T) {
	target := [64]byte{2}
	wrong := target
	wrong[63] = 1
	for _, tc := range []struct {
		name    string
		claimed [64]byte
		allow   bool
		expired bool
		cause   error
		gates   int
		events  []string
	}{
		{"wrong_static_id", wrong, true, false, nilewire.ErrOutboundStaticPeerMismatch, 0, []string{"set", "write", "write", "read"}},
		{"admission_refused", target, false, false, nilewire.ErrOutboundAdmissionRefused, 1, []string{"set", "write", "write", "read", "gate"}},
		{"expired", target, true, true, os.ErrDeadlineExceeded, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := p2p.NileSyncSource{Peer: "A", Connection: 101}
			b := p2p.NileSyncSource{Peer: "B", Connection: 102}
			deadline := time.Now().Add(time.Minute)
			oldDeadline := deadline
			if tc.expired {
				oldDeadline = time.Unix(1, 0)
			}
			queued := []byte{5, 0x12, 3, 0x20, 1, 2}
			f := newStaticTransportFixture(t, target, tc.claimed, queued)
			f.allow = tc.allow
			fresh := newStaticTransportFixture(t, target, target, queued)
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if err := f.bind(owner, a, oldDeadline); err != nil {
				t.Fatal(err)
			}
			if h, err := owner.ExchangeHello(a); h != (nilewire.TransportHello{}) || err != tc.cause ||
				!slices.Equal(f.stream.events, tc.events) || f.gates != tc.gates {
				t.Fatalf("first terminal cause=%v want=%v trace=%v gates=%d", err, tc.cause, f.stream.events, f.gates)
			}
			rejectStaticTransportOperations(t, &alias, a, tc.cause, f, deadline)
			bad := newStaticTransportFixture(t, target, target, queued)
			bad.cfg = nil
			if err := bad.bind(owner, b, deadline); err != nilewire.ErrOutboundNileConfigRequired {
				t.Fatalf("underlying constructor error lost: %v", err)
			}
			bad.assertUntouched(t)
			rejectStaticTransportOperations(t, &alias, a, tc.cause, f, deadline)
			if err := fresh.bind(&alias, b, deadline); err != p2p.ErrNileStaticTransportGeneration {
				t.Fatalf("generation reserved by failed construction was reused: %v", err)
			}
			fresh.assertUntouched(t)
			b.Connection++
			if err := fresh.bind(&alias, b, deadline); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, owner, b, fresh, deadline)
			rejectStaticTransportOperations(t, &alias, a, p2p.ErrNileStaticTransportWrongSource, fresh, deadline)
			if m, err := owner.ReadClassifiedUntil(b, deadline); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) {
				t.Fatalf("fresh flow after failure: %+v err=%v", m, err)
			}
			if err := owner.StopLocally(b); err != nilewire.ErrOutboundStoppedLocally || f.stream.closes+fresh.stream.closes != 0 {
				t.Fatalf("fresh stop: %v", err)
			}
			t.Logf("cause=%v trace=%v gates=%d old_wire_bytes=%d fresh B/103 deliveries=1", tc.cause, f.stream.events, f.gates, f.stream.out.Len())
		})
	}
}

func TestNileStaticTransportNilAndUnboundCannotOperate(t *testing.T) {
	target := [64]byte{2}
	deadline := time.Now().Add(time.Minute)
	f := newStaticTransportFixture(t, target, target, nil)
	source := p2p.NileSyncSource{Peer: "A", Connection: 101}
	var zero p2p.NileStaticTransport
	for _, owner := range []*p2p.NileStaticTransport{nil, &zero} {
		if err := f.bind(owner, source, deadline); err != p2p.ErrNileStaticTransportUninitialized {
			t.Fatalf("uninitialized bind: %v", err)
		}
		rejectStaticTransportOperations(t, owner, source, p2p.ErrNileStaticTransportUninitialized, f, deadline)
	}
	rejectStaticTransportOperations(t, p2p.NewNileStaticTransport(), source, p2p.ErrNileStaticTransportWrongSource, f, deadline)
	f.assertUntouched(t)
}

// A notification attempt that rejects locally (or already stopped) must
// leave both the underlying stream and the admission counter as they were.
func requireStaticNotifyNoIO(t *testing.T, owner *p2p.NileStaticTransport, source p2p.NileSyncSource, at time.Time, want error, f *staticTransportFixture) {
	t.Helper()
	s := f.stream
	events, deadlines, sent := slices.Clone(s.events), slices.Clone(s.deadlines), bytes.Clone(s.out.Bytes())
	active, unread, closes, gates := s.active, s.in.Len(), s.closes, f.gates
	if got := owner.RequestDisconnectUntil(source, at); got != want {
		t.Fatalf("notification for %v: cause=%v want=%v", source, got, want)
	}
	if !slices.Equal(s.events, events) || !slices.Equal(s.deadlines, deadlines) || !bytes.Equal(s.out.Bytes(), sent) ||
		s.active != active || s.in.Len() != unread || s.closes != closes || f.gates != gates {
		t.Fatalf("rejected notification touched flow: events=%v deadlines=%v bytes=%d unread=%d closes=%d gates=%d",
			s.events, s.deadlines, s.out.Len(), s.in.Len(), s.closes, f.gates)
	}
}

func requireStaticNotifySent(t *testing.T, f *staticTransportFixture, events, sets int, at time.Time, notice []byte) {
	t.Helper()
	s := f.stream
	if !bytes.Equal(s.out.Bytes(), append(bytes.Clone(f.hello), notice...)) ||
		!slices.Equal(s.events[events:], []string{"set", "write", "write", "clear"}) ||
		!slices.Equal(s.deadlines[sets:], []time.Time{at, {}}) || s.in.Len() != 0 ||
		s.closes != 0 || f.gates != 1 || !s.active.IsZero() {
		t.Fatalf("notification trace=%v deadline=%v sent=%x unread=%d closes=%d gates=%d",
			s.events[events:], s.deadlines[sets:], s.out.Bytes(), s.in.Len(), s.closes, f.gates)
	}
	t.Logf("notice=%x read_delta=0 write_delta=2 set_delta=2 installed_absolute_deadline=true closes=0", notice)
}

func TestNileStaticTransportNotifyCurrentSourceOnce(t *testing.T) {
	source := p2p.NileSyncSource{Peer: "A", Connection: 101}
	id := [64]byte{2}
	for _, tc := range []struct {
		name    string
		version int32
		cached  []byte
		notice  []byte
	}{
		{"raw_v0", 0, []byte{3, 0x20, 1, 2}, []byte{3, 0xfb, 8, 15}},
		{"envelope_v1", 1, []byte{5, 0x12, 3, 0x20, 1, 2}, []byte{5, 0x12, 3, 0xfb, 8, 15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helloAt := time.Now().Add(time.Minute)
			exitAt := helloAt.Add(time.Second)
			f := newStaticTransportFixture(t, id, id, tc.cached)
			if tc.version == 0 {
				withoutVersion := func(wire []byte) []byte {
					p := bytes.Clone(wire[:len(wire)-2]) // proto3 omits version 0
					p[0] -= 2
					return p
				}
				f.local.Version = 0
				f.hello = withoutVersion(f.hello)
				in := append(withoutVersion(staticTransportHELLO(id, '2')), tc.cached...)
				f.stream.in.Reset(in)
				f.wantEnd = len(in)
			}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			requireStaticNotifyNoIO(t, owner, source, exitAt, p2p.ErrNileStaticTransportWrongSource, f)
			if err := f.bind(owner, source, helloAt); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, &alias, source, f, helloAt)
			requireStaticNotifyNoIO(t, owner, source, time.Time{}, nilewire.ErrOutboundWriteDeadlineRequired, f)
			events, sets := len(f.stream.events), len(f.stream.deadlines)
			if err := alias.RequestDisconnectUntil(source, exitAt); err != nil {
				t.Fatal(err)
			}
			requireStaticNotifySent(t, f, events, sets, exitAt, tc.notice)
			for _, h := range []*p2p.NileStaticTransport{owner, &alias} {
				requireStaticNotifyNoIO(t, h, source, exitAt, nilewire.ErrOutboundDisconnectRequested, f)
				rejectStaticTransportOperations(t, h, source, nilewire.ErrOutboundDisconnectRequested, f, exitAt)
			}
			t.Logf("both copies retired; known prefetch=%d bytes not delivered; repeat notifications=0", len(tc.cached))
		})
	}
}

func TestNileStaticTransportNotifyCannotCrossReconnect(t *testing.T) {
	a101 := p2p.NileSyncSource{Peer: "A", Connection: 101}
	a102 := p2p.NileSyncSource{Peer: "A", Connection: 102}
	b103 := p2p.NileSyncSource{Peer: "B", Connection: 103}
	at := time.Now().Add(time.Minute)
	id, otherID := [64]byte{2}, [64]byte{3}
	queued := []byte{5, 0x12, 3, 0x20, 1, 2}
	owner := p2p.NewNileStaticTransport()
	alias := *owner

	f101 := newStaticTransportFixture(t, id, id, queued)
	if err := f101.bind(owner, a101, at); err != nil {
		t.Fatal(err)
	}
	requireStaticTransportExchange(t, owner, a101, f101, at)
	if err := alias.StopLocally(a101); err != nilewire.ErrOutboundStoppedLocally {
		t.Fatal(err)
	}
	if !bytes.Equal(f101.stream.out.Bytes(), f101.hello) || len(f101.stream.deadlines) != 2 {
		t.Fatal("silent stop attempted a notification")
	}
	requireStaticNotifyNoIO(t, owner, a101, at, nilewire.ErrOutboundStoppedLocally, f101)

	f102 := newStaticTransportFixture(t, id, id, queued)
	if err := f102.bind(&alias, a102, at); err != nil {
		t.Fatal(err)
	}
	requireStaticNotifyNoIO(t, owner, a101, at, p2p.ErrNileStaticTransportWrongSource, f102)
	requireStaticNotifyNoIO(t, &alias, p2p.NileSyncSource{}, at, p2p.ErrNileStaticTransportInvalidSource, f102)
	requireStaticTransportExchange(t, owner, a102, f102, at)
	requireStaticNotifyNoIO(t, &alias, a101, at, p2p.ErrNileStaticTransportWrongSource, f102)
	requireStaticNotifyNoIO(t, owner, p2p.NileSyncSource{Peer: "B", Connection: 102}, at, p2p.ErrNileStaticTransportWrongSource, f102)
	if err := owner.WriteUpperPayloadUntil(a102, []byte{0xfb, 8, 15}, at); !errors.Is(err, nilewire.ErrOutboundUpperTransportTag) ||
		len(f102.stream.events) != 6 || !bytes.Equal(f102.stream.out.Bytes(), f102.hello) {
		t.Fatalf("old upper tag policy changed: err=%v events=%v", err, f102.stream.events)
	}
	if p, err := alias.ReadClassifiedUntil(a102, at); err != nil || p.Control != nil ||
		!bytes.Equal(p.UpperPayload, []byte{0x20, 1, 2}) ||
		!slices.Equal(f102.stream.events[6:], []string{"set", "clear"}) {
		t.Fatalf("A/102 prefetch disturbed: %+v err=%v events=%v", p, err, f102.stream.events)
	}
	if err := owner.RequestDisconnectUntil(a102, at); err != nil {
		t.Fatal(err)
	}
	requireStaticNotifySent(t, f102, 8, 4, at, []byte{5, 0x12, 3, 0xfb, 8, 15})

	f103 := newStaticTransportFixture(t, otherID, otherID, queued)
	if err := f103.bind(owner, p2p.NileSyncSource{Peer: "B", Connection: 102}, at); err != p2p.ErrNileStaticTransportGeneration {
		t.Fatalf("equal generation after notification: %v", err)
	}
	if err := f103.bind(&alias, b103, at); err != nil {
		t.Fatal(err)
	}
	requireStaticNotifyNoIO(t, owner, a102, at, p2p.ErrNileStaticTransportWrongSource, f103)
	requireStaticTransportExchange(t, &alias, b103, f103, at)
	requireStaticNotifyNoIO(t, owner, a101, at, p2p.ErrNileStaticTransportWrongSource, f103)
	requireStaticNotifyNoIO(t, &alias, a102, at, p2p.ErrNileStaticTransportWrongSource, f103)
	if err := owner.RequestDisconnectUntil(b103, at); err != nil {
		t.Fatal(err)
	}
	requireStaticNotifySent(t, f103, 6, 2, at, []byte{5, 0x12, 3, 0xfb, 8, 15})
	rejectStaticTransportOperations(t, &alias, b103, nilewire.ErrOutboundDisconnectRequested, f103, at)
	t.Log("A/101 silent; A/102 retained 200102 then notified once; B/103 ignores both older sources and notifies only when explicitly requested")
}

func TestNileStaticTransportNotifyRequiresAdmission(t *testing.T) {
	id := [64]byte{2}
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	at := time.Now().Add(time.Minute)
	for _, tc := range []struct {
		name string
		want error
	}{
		{"before_hello", nilewire.ErrOutboundOrder},
		{"denied", nilewire.ErrOutboundAdmissionRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStaticTransportFixture(t, id, id, []byte{5, 0x12, 3, 0x20, 1, 2})
			f.allow = false
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if err := f.bind(owner, src, at); err != nil {
				t.Fatal(err)
			}
			if tc.name == "denied" {
				if _, err := owner.ExchangeHello(src); err != tc.want || f.gates != 1 {
					t.Fatalf("expected refusal, err=%v gates=%d", err, f.gates)
				}
			}
			requireStaticNotifyNoIO(t, &alias, src, at, tc.want, f)
			requireStaticNotifyNoIO(t, owner, src, at, tc.want, f)
			rejectStaticTransportOperations(t, &alias, src, tc.want, f, at)
			t.Logf("notice bytes=0, new deadline operations=0, cause=%v", tc.want)
		})
	}
}

// Inject only notification write faults, leaving the old fixture and the
// actual HELLO path unchanged.
type staticNotifyFault struct {
	*staticTransportMemory
	armed    bool
	setErr   error
	writeErr error
	cutAt    int
	bytes    int
	calls    int
}

func (s *staticNotifyFault) SetDeadline(at time.Time) error {
	if s.armed && !at.IsZero() && s.setErr != nil {
		s.events = append(s.events, "set")
		s.deadlines = append(s.deadlines, at)
		return s.setErr
	}
	return s.staticTransportMemory.SetDeadline(at)
}

func (s *staticNotifyFault) Write(p []byte) (int, error) {
	if s.armed {
		s.calls++
		if s.calls == s.cutAt {
			n, err := s.staticTransportMemory.Write(p[:s.bytes])
			if err != nil {
				return n, err
			}
			return n, s.writeErr
		}
	}
	return s.staticTransportMemory.Write(p)
}

func TestNileStaticTransportNotifyRetainsWriteFailureAndRecovers(t *testing.T) {
	id := [64]byte{2}
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	next := p2p.NileSyncSource{Peer: "A", Connection: 102}
	install := errors.New("test: notification deadline install failed")
	partial := errors.New("test: notification body write failed")
	for _, tc := range []struct {
		name   string
		want   error
		setup  func(*staticNotifyFault)
		events []string
		bytes  []byte
	}{
		{"expired", os.ErrDeadlineExceeded, nil, nil, nil},
		{"setting_failure", install, func(s *staticNotifyFault) { s.setErr = install }, []string{"set"}, nil},
		{"short_prefix", io.ErrShortWrite, func(s *staticNotifyFault) { s.cutAt = 1 }, []string{"set", "write"}, nil},
		{"partial_body_error", partial, func(s *staticNotifyFault) { s.cutAt, s.bytes, s.writeErr = 2, 1, partial }, []string{"set", "write", "write"}, []byte{5, 0x12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helloAt := time.Now().Add(time.Minute)
			at := helloAt.Add(time.Second)
			if tc.name == "expired" {
				at = time.Unix(1, 0)
			}
			f := newStaticTransportFixture(t, id, id, []byte{5, 0x12, 3, 0x20, 1, 2})
			s := &staticNotifyFault{staticTransportMemory: f.stream}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			if err := owner.Bind(src, s, f.cfg, f.local, f.wantID[:], func(h nilewire.TransportHello) (bool, error) {
				f.gates++
				s.events = append(s.events, "gate")
				return h.From.NodeID == f.wantID, nil
			}, helloAt); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, owner, src, f, helloAt)
			s.armed = true
			if tc.setup != nil {
				tc.setup(s)
			}
			cause := alias.RequestDisconnectUntil(src, at)
			var wantDeadlines []time.Time
			if len(tc.events) != 0 {
				wantDeadlines = []time.Time{at}
			}
			if !errors.Is(cause, tc.want) || !slices.Equal(s.events[6:], tc.events) ||
				!slices.Equal(s.deadlines[2:], wantDeadlines) ||
				!bytes.Equal(s.out.Bytes()[len(f.hello):], tc.bytes) || s.closes != 0 {
				t.Fatalf("cause=%v want=%v events=%v bytes=%x deadlines=%v closes=%d",
					cause, tc.want, s.events[6:], s.out.Bytes()[len(f.hello):], s.deadlines[2:], s.closes)
			}
			requireStaticNotifyNoIO(t, owner, src, helloAt, cause, f)
			rejectStaticTransportOperations(t, &alias, src, cause, f, helloAt)
			t.Logf("notice attempt trace=%v bytes=%x first_cause=%v; no retry or delivery", s.events[6:], tc.bytes, cause)
			fresh := newStaticTransportFixture(t, id, id, []byte{5, 0x12, 3, 0x20, 1, 2})
			if err := fresh.bind(owner, src, helloAt); err != p2p.ErrNileStaticTransportGeneration {
				t.Fatalf("retired generation reused: %v", err)
			}
			if err := fresh.bind(owner, next, helloAt); err != nil {
				t.Fatal(err)
			}
			requireStaticNotifyNoIO(t, &alias, src, helloAt, p2p.ErrNileStaticTransportWrongSource, fresh)
			requireStaticTransportExchange(t, &alias, next, fresh, helloAt)
			if m, err := owner.ReadClassifiedUntil(next, helloAt); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) {
				t.Fatalf("fresh flow did not recover: %+v %v", m, err)
			}
			if err := alias.StopLocally(next); err != nilewire.ErrOutboundStoppedLocally || fresh.stream.closes != 0 {
				t.Fatalf("fresh flow stop: %v", err)
			}
		})
	}
}

// Assert the public value through both handles without using an operation
// that probes the wire or changes its phase.
func requireStaticTransportSnapshot(t *testing.T, owner, alias *p2p.NileStaticTransport, f *staticTransportFixture, want p2p.NileStaticTransportSnapshot) p2p.NileStaticTransportSnapshot {
	t.Helper()
	s := f.stream
	events, deadlines, sent := slices.Clone(s.events), slices.Clone(s.deadlines), bytes.Clone(s.out.Bytes())
	unread, active, gates, closes := s.in.Len(), s.active, f.gates, s.closes
	got, copyGot := owner.Snapshot(), alias.Snapshot()
	if got != want || copyGot != want || owner.Snapshot() != want {
		t.Fatalf("snapshot=%+v alias=%+v want=%+v", got, copyGot, want)
	}
	if !slices.Equal(s.events, events) || !slices.Equal(s.deadlines, deadlines) || !bytes.Equal(s.out.Bytes(), sent) ||
		s.in.Len() != unread || s.active != active || s.closes != closes || f.gates != gates {
		t.Fatalf("snapshot changed I/O/admission: events=%v deadlines=%v sent=%d unread=%d gates=%d closes=%d",
			s.events, s.deadlines, s.out.Len(), s.in.Len(), f.gates, s.closes)
	}
	t.Logf("snapshot=%+v; read/write/deadline/admission/close deltas=0", got)
	return got
}

func TestNileStaticTransportSnapshotShowsRetainedBindingAndReservedGeneration(t *testing.T) {
	a101 := p2p.NileSyncSource{Peer: "A", Connection: 101}
	a102 := p2p.NileSyncSource{Peer: "A", Connection: 102}
	b103 := p2p.NileSyncSource{Peer: "B", Connection: 103}
	id, otherID := [64]byte{2}, [64]byte{3}
	at := time.Now().Add(time.Minute)
	queued := []byte{5, 0x12, 3, 0x20, 1, 2}
	f101 := newStaticTransportFixture(t, id, id, queued)
	bad := newStaticTransportFixture(t, id, id, queued)
	bad.cfg = nil
	f103 := newStaticTransportFixture(t, otherID, otherID, queued)
	var zero p2p.NileStaticTransport
	requireStaticTransportSnapshot(t, nil, &zero, f101, p2p.NileStaticTransportSnapshot{})
	owner := p2p.NewNileStaticTransport()
	alias := *owner
	requireStaticTransportSnapshot(t, owner, &alias, f101, p2p.NileStaticTransportSnapshot{
		Initialized: true, Stage: nilewire.OutboundUninitialized, CanBindNewGeneration: true,
	})

	if err := f101.bind(owner, a101, at); err != nil {
		t.Fatal(err)
	}
	pending := p2p.NileStaticTransportSnapshot{
		Initialized: true, Stage: nilewire.OutboundNew, HighestReservedGeneration: 101, BoundGeneration: 101,
	}
	savedPending := requireStaticTransportSnapshot(t, owner, &alias, f101, pending)
	if err := bad.bind(&alias, a102, at); err != p2p.ErrNileStaticTransportActive {
		t.Fatalf("active bind: %v", err)
	}
	bad.assertUntouched(t)
	requireStaticTransportSnapshot(t, owner, &alias, f101, pending)

	requireStaticTransportExchange(t, &alias, a101, f101, at)
	admitted := pending
	admitted.Stage = nilewire.OutboundPayloads
	savedAdmitted := requireStaticTransportSnapshot(t, owner, &alias, f101, admitted)
	if m, err := owner.ReadClassifiedUntil(a101, at); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) ||
		!slices.Equal(f101.stream.events[6:], []string{"set", "clear"}) {
		t.Fatalf("snapshot consumed prefetch: %+v err=%v events=%v", m, err, f101.stream.events)
	}
	if err := owner.StopLocally(a101); err != nilewire.ErrOutboundStoppedLocally {
		t.Fatal(err)
	}
	stopped := admitted
	stopped.Stage, stopped.CanBindNewGeneration = nilewire.OutboundStopped, true
	requireStaticTransportSnapshot(t, owner, &alias, f101, stopped)
	if err := bad.bind(&alias, a102, at); err != nilewire.ErrOutboundNileConfigRequired {
		t.Fatalf("invalid config cause: %v", err)
	}
	bad.assertUntouched(t)
	failed := stopped
	failed.HighestReservedGeneration = 102
	savedFailed := requireStaticTransportSnapshot(t, owner, &alias, f101, failed)
	if err := f103.bind(owner, a102, at); err != p2p.ErrNileStaticTransportGeneration {
		t.Fatalf("same reserved generation rebound: %v", err)
	}
	f103.assertUntouched(t)
	rejectStaticTransportOperations(t, &alias, a101, nilewire.ErrOutboundStoppedLocally, f101, at)
	requireStaticTransportSnapshot(t, owner, &alias, f101, failed)

	if err := f103.bind(&alias, b103, at); err != nil {
		t.Fatal(err)
	}
	newPending := pending
	newPending.HighestReservedGeneration, newPending.BoundGeneration = 103, 103
	requireStaticTransportSnapshot(t, owner, &alias, f103, newPending)
	requireStaticTransportExchange(t, owner, b103, f103, at)
	newAdmitted := newPending
	newAdmitted.Stage = nilewire.OutboundPayloads
	requireStaticTransportSnapshot(t, owner, &alias, f103, newAdmitted)
	if err := alias.RequestDisconnectUntil(b103, at); err != nil {
		t.Fatal(err)
	}
	requireStaticNotifySent(t, f103, 6, 2, at, []byte{5, 0x12, 3, 0xfb, 8, 15})
	newStopped := newAdmitted
	newStopped.Stage, newStopped.CanBindNewGeneration = nilewire.OutboundStopped, true
	requireStaticTransportSnapshot(t, owner, &alias, f103, newStopped)
	rejectStaticTransportOperations(t, &alias, b103, nilewire.ErrOutboundDisconnectRequested, f103, at)
	if savedPending != pending || savedAdmitted != admitted || savedFailed != failed {
		t.Fatal("a previously returned value was changed by handshake or replacement")
	}
}

func TestNileStaticTransportSnapshotDoesNotReplaceFailureCause(t *testing.T) {
	id := [64]byte{2}
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	at := time.Now().Add(time.Minute)
	f := newStaticTransportFixture(t, id, id, []byte{5, 0x12, 3, 0x20, 1, 2})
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
	requireStaticTransportExchange(t, owner, src, f, at)
	requireStaticTransportSnapshot(t, owner, &alias, f, p2p.NileStaticTransportSnapshot{
		Initialized: true, Stage: nilewire.OutboundPayloads, HighestReservedGeneration: 101, BoundGeneration: 101,
	})
	s.armed, s.cutAt, s.bytes = true, 2, 1
	cause := alias.RequestDisconnectUntil(src, at)
	if cause != io.ErrShortWrite || !bytes.Equal(f.stream.out.Bytes()[len(f.hello):], []byte{5, 0x12}) {
		t.Fatalf("expected a partial notification: cause=%v sent=%x", cause, f.stream.out.Bytes()[len(f.hello):])
	}
	requireStaticTransportSnapshot(t, owner, &alias, f, p2p.NileStaticTransportSnapshot{
		Initialized: true, Stage: nilewire.OutboundStopped, HighestReservedGeneration: 101,
		BoundGeneration: 101, CanBindNewGeneration: true,
	})
	requireStaticNotifyNoIO(t, &alias, src, at, cause, f)
	rejectStaticTransportOperations(t, owner, src, cause, f, at)
}

func TestNileStaticTransportSnapshotNeverWrapsTheGenerationFloor(t *testing.T) {
	id := [64]byte{2}
	max := p2p.NileSyncSource{Peer: "A", Connection: math.MaxUint64}
	at := time.Now().Add(time.Minute)
	for _, tc := range []struct {
		name  string
		valid bool
		bound uint64
		stage nilewire.OutboundStage
	}{
		{"stopped_at_maximum", true, math.MaxUint64, nilewire.OutboundStopped},
		{"failed_first_binding_at_maximum", false, 0, nilewire.OutboundUninitialized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			f := newStaticTransportFixture(t, id, id, nil)
			if !tc.valid {
				f.cfg = nil
			}
			err := f.bind(owner, max, at)
			if tc.valid {
				if err != nil || alias.StopLocally(max) != nilewire.ErrOutboundStoppedLocally {
					t.Fatalf("maximum attachment: %v", err)
				}
			} else if err != nilewire.ErrOutboundNileConfigRequired {
				t.Fatalf("maximum reservation did not retain construction failure: %v", err)
			}
			exhausted := p2p.NileStaticTransportSnapshot{
				Initialized: true, Stage: tc.stage, HighestReservedGeneration: math.MaxUint64,
				BoundGeneration: tc.bound, CanBindNewGeneration: false,
			}
			requireStaticTransportSnapshot(t, owner, &alias, f, exhausted)
			fresh := newStaticTransportFixture(t, id, id, nil)
			for _, source := range []p2p.NileSyncSource{{Peer: "B", Connection: 1}, {Peer: "B", Connection: math.MaxUint64}} {
				if err := fresh.bind(&alias, source, at); err != p2p.ErrNileStaticTransportGeneration {
					t.Fatalf("generation rolled over: source=%+v err=%v", source, err)
				}
			}
			f.assertUntouched(t)
			fresh.assertUntouched(t)
			requireStaticTransportSnapshot(t, owner, &alias, f, exhausted)
		})
	}
}
