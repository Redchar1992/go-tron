//go:build nile_p79_probe

package p2p_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type p79Stream struct {
	*staticTransportMemory
	writes  int
	shortAt int
	last    int
	after   func()
	cleared func()
}

func (s *p79Stream) Write(p []byte) (int, error) {
	s.writes++
	if s.writes == s.shortAt {
		n, err := s.staticTransportMemory.Write(p[:1])
		if s.after != nil {
			f := s.after
			s.after = nil
			f()
		}
		return n, err
	}
	n, err := s.staticTransportMemory.Write(p)
	if err == nil && n == len(p) && s.writes == s.last && s.after != nil {
		f := s.after
		s.after = nil
		f() // change only the fixture view or local clock
	}
	return n, err
}

func (s *p79Stream) SetDeadline(at time.Time) error {
	err := s.staticTransportMemory.SetDeadline(at)
	if err == nil && at.IsZero() && s.cleared != nil {
		f := s.cleared
		s.cleared = nil
		f()
	}
	return err
}

type p79Flow struct {
	*p69Fixture
	s       *p79Stream
	initial *p2p.NileInitialSync
	history *nileInitialFixture
	policy  p2p.NileSyncPolicy
	phase   string
	version byte
}

func p79Open(t *testing.T, owner *p2p.NileStaticTransport, initial *p2p.NileInitialSync, src p2p.NileSyncSource,
	phase string, version byte, until time.Time) p79Flow {
	t.Helper()
	h := newNileInitialFixture(t)
	id := [64]byte{2}
	app := p68App(h.ids, id[:], 201910292)
	var queued []byte
	if phase == "hello" {
		queued = p68Wrap(version, []byte{0xff, 8, 1}, app)
	} else {
		queued = p68Wrap(version, app, []byte{0xfe, 8, 1}, h.reply(2, 3))
	}
	f := p67Fixture(t, version, queued)
	view := newLocalHelloView(h.ids, 0, 1, 2)
	s := &p79Stream{staticTransportMemory: f.stream}
	if err := owner.Bind(src, s, f.cfg, f.local, id[:], func(h nilewire.TransportHello) (bool, error) {
		f.gates++
		s.events = append(s.events, "gate")
		return h.From.NodeID == id && bytes.Equal(s.out.Bytes(), f.hello), nil
	}, until); err != nil {
		t.Fatal(err)
	}
	requireStaticTransportExchange(t, owner, src, f, until)
	policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}
	w := &p69Fixture{staticTransportFixture: f, src: src, view: view}
	if phase == "summary" {
		if err := owner.WriteApplicationHelloUntil(src, initial, view, policy, until); err != nil {
			t.Fatal(err)
		}
		w.handoff(t, owner, until)
	}
	return p79Flow{w, s, initial, h, policy, phase, version}
}

func (f p79Flow) send(owner *p2p.NileStaticTransport, until time.Time) error {
	if f.phase == "hello" {
		return owner.WriteApplicationHelloUntil(f.src, f.initial, f.view, f.policy, until)
	}
	return owner.WriteInitialSummaryUntil(f.src, until)
}

func (f p79Flow) checkFrame(t *testing.T, bytesOnWire []byte) {
	t.Helper()
	raw, rest := p67Frame(t, bytesOnWire)
	body := p69Payload(t, f.version, raw)
	if len(rest) != 0 {
		t.Fatal("outbound operation emitted more than one frame")
	}
	if f.phase == "hello" {
		if body[0] != 0x20 {
			t.Fatalf("not the application HELLO: %x", body[0])
		}
		return
	}
	if !slices.Equal(decodeNileSummary(t, body), []p2p.NileChainPoint{f.view.local.Solid, f.view.local.Head}) {
		t.Fatal("summary did not use the original pinned points")
	}
}

func (f p79Flow) checkBlocked(t *testing.T, owner *p2p.NileStaticTransport, until time.Time, want error) {
	t.Helper()
	trace := slices.Clone(f.s.events)
	if f.phase == "hello" {
		r, err := owner.ReadPeerApplicationHelloUntil(f.src, until)
		p68Zero(t, r, err, want)
	} else {
		r, err := owner.ReadInitialInventoryUntil(f.src, until)
		p70Zero(t, r, err, want)
	}
	if err := f.send(owner, until); !errors.Is(err, want) || !slices.Equal(trace, f.s.events) {
		t.Fatalf("stopped binding sent or consumed another frame: %v", err)
	}
}

func (f p79Flow) checkNext(t *testing.T, owner *p2p.NileStaticTransport, until time.Time) {
	t.Helper()
	sent := f.s.out.Len()
	if f.phase == "hello" {
		r, err := owner.ReadPeerApplicationHelloUntil(f.src, until)
		if err != nil || r.KeepAlive == nil || r.KeepAlive.Kind != nilewire.TransportPing || r.Summary != nil {
			t.Fatalf("control progressed HELLO: %+v %v", r, err)
		}
		r, err = owner.ReadPeerApplicationHelloUntil(f.src, until)
		if err != nil || r.Summary == nil || r.Summary.Source != f.src || r.Summary.ViewRevision != f.view.local.Revision {
			t.Fatalf("fresh summary missing: %+v %v", r, err)
		}
		r, err = owner.ReadPeerApplicationHelloUntil(f.src, until)
		p68Zero(t, r, err, p2p.ErrNileStaticPeerHelloNotPending)
	} else {
		r, err := owner.ReadInitialInventoryUntil(f.src, until)
		if err != nil || r.KeepAlive.Kind != nilewire.TransportPong || r.Ready {
			t.Fatalf("control progressed inventory: %+v %v", r, err)
		}
		r, err = owner.ReadInitialInventoryUntil(f.src, until)
		if err != nil || !r.Ready || r.Source != f.src || r.ViewRevision != f.view.local.Revision {
			t.Fatalf("fresh inventory missing: %+v %v", r, err)
		}
		r, err = owner.ReadInitialInventoryUntil(f.src, until)
		p70Zero(t, r, err, p2p.ErrNileStaticInventoryNotPending)
	}
	if sent != f.s.out.Len() {
		t.Fatal("next-stage control or payload caused a write")
	}
}

func TestNileStaticWriteHandoffFencesWireCallback(t *testing.T) {
	for _, phase := range []string{"hello", "summary"} {
		for _, tc := range []struct {
			name    string
			version byte
		}{{"revision_on_body_write", 0}, {"expiry_on_clear", 1}} {
			t.Run(phase+"/"+tc.name, func(t *testing.T) {
				base := time.Now()
				now := base
				until := base.Add(20 * time.Second) // earlier than the attempt's 40s
				initial := p2p.NewNileInitialSync(func() time.Time { return now })
				owner := p2p.NewNileStaticTransport()
				alias := *owner
				src := p2p.NileSyncSource{Peer: "A", Connection: 101}
				f := p79Open(t, owner, initial, src, phase, tc.version, base.Add(time.Minute))
				before, offset := len(f.s.events), f.s.out.Len()
				if tc.name == "revision_on_body_write" {
					f.s.last = f.s.writes + 2
					f.s.after = func() { f.view.current++ }
				} else {
					f.s.cleared = func() { now = until }
				}
				err := f.send(&alias, until)
				wire := f.s.out.Bytes()[offset:]
				f.checkFrame(t, wire)
				if delta := f.s.events[before:]; !slices.Equal(delta, []string{"set", "write", "write", "clear"}) {
					t.Fatalf("write events: %v", delta)
				}
				t.Logf("%s %s v%d frame_bytes=%d stage=%v err=%v events=%v",
					phase, tc.name, tc.version, len(wire), owner.Snapshot().Stage, err, f.s.events[before:])
				if err == nil {
					// Diagnose false success: a later read may still
					// protect itself, but only after this incorrect return.
					if phase == "hello" {
						r, nextErr := owner.ReadPeerApplicationHelloUntil(src, base.Add(time.Minute))
						t.Logf("false success: subsequent keepalive=%t summary=%t err=%v", r.KeepAlive != nil, r.Summary != nil, nextErr)
					} else {
						r, nextErr := owner.ReadInitialInventoryUntil(src, base.Add(time.Minute))
						t.Logf("false success: subsequent keepalive=%t ready=%t err=%v", r.KeepAlive.Kind != 0, r.Ready, nextErr)
					}
					t.Fatal("published a waiting state after a complete but invalidated write")
				}
				if tc.name == "revision_on_body_write" {
					wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
				} else if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("earlier handoff deadline: %v", err)
				}
				if owner.Snapshot().Stage != nilewire.OutboundStopped {
					t.Fatal("invalidated write did not stop the old connection")
				}
				f.checkBlocked(t, owner, until, nilewire.ErrOutboundStoppedLocally)
			})
		}
	}
}

func TestNileStaticWriteHandoffChecksPostWriteViewAndKeepsFirstError(t *testing.T) {
	for _, phase := range []string{"hello", "summary"} {
		for _, kind := range []string{"healthy", "view_error", "check_expires", "check_changes_revision", "short_write", "independent_advance", "independent_reselection"} {
			t.Run(phase+"/"+kind, func(t *testing.T) {
				base := time.Now()
				now := base
				until := base.Add(20 * time.Second)
				initial := p2p.NewNileInitialSync(func() time.Time { return now })
				owner := p2p.NewNileStaticTransport()
				src := p2p.NileSyncSource{Peer: "A", Connection: 101}
				version := byte(1)
				if phase == "summary" {
					version = 0
				}
				f := p79Open(t, owner, initial, src, phase, version, base.Add(time.Minute))
				viewErr := errors.New("test: local index unavailable after write")
				next := p2p.NileSyncSource{Peer: "B", Connection: 102}
				checks := 0
				switch kind {
				case "short_write":
					f.s.shortAt = f.s.writes + 2
					// This local change must not replace the first I/O error.
					f.s.after = func() { f.view.current++ }
				case "healthy":
				default:
					f.s.cleared = func() {
						f.view.beforeCheck = func() {
							f.view.beforeCheck = nil
							checks++
							switch kind {
							case "view_error":
								f.view.revisionErr = viewErr
							case "check_expires":
								now = until
							case "check_changes_revision":
								f.view.current++
							case "independent_advance":
								if phase == "hello" {
									r, err := initial.ReceivePeerHello(src, f.history.hello)
									if err != nil || r == nil {
										t.Fatalf("independent HELLO: %+v %v", r, err)
									}
								} else if err := initial.ReceiveInventory(src, f.history.reply(2, 3)); err != nil {
									t.Fatal(err)
								}
							case "independent_reselection":
								v := newLocalHelloView(f.history.ids, 0, 1, 2)
								if err := initial.PrepareLocalHello(next, v, localHelloFixtureEndpoint(), localHelloStartMillis,
									p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}); err != nil {
									t.Fatal(err)
								}
							}
						}
					}
				}
				before, offset := len(f.s.events), f.s.out.Len()
				err := f.send(owner, until)
				wire := f.s.out.Bytes()[offset:]
				if kind == "short_write" {
					if !errors.Is(err, io.ErrShortWrite) || len(wire) < 2 ||
						!slices.Equal(f.s.events[before:], []string{"set", "write", "write"}) {
						t.Fatalf("short write: %v %x %v", err, wire, f.s.events[before:])
					}
					f.checkBlocked(t, owner, until, io.ErrShortWrite)
				} else {
					f.checkFrame(t, wire)
					if !slices.Equal(f.s.events[before:], []string{"set", "write", "write", "clear"}) {
						t.Fatalf("unexpected extra I/O: %v", f.s.events[before:])
					}
					switch kind {
					case "healthy":
						if err != nil {
							t.Fatalf("healthy write: %v", err)
						}
						f.checkNext(t, owner, until)
					case "view_error":
						wantNileViewError(t, err, p2p.NileLocalReadFailed, p2p.NileInspectLocalView)
						if !errors.Is(err, viewErr) {
							t.Fatalf("lost view cause: %v", err)
						}
					case "check_expires":
						if !errors.Is(err, os.ErrDeadlineExceeded) {
							t.Fatalf("callback expiry: %v", err)
						}
					case "check_changes_revision":
						wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
					case "independent_advance", "independent_reselection":
						if phase == "hello" {
							wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
						} else if !errors.Is(err, p2p.ErrNileStaticSummaryNotPending) {
							t.Fatalf("independent state handoff: %v", err)
						}
					}
				}
				switch kind {
				case "healthy":
					t.Logf("%s healthy v%d frame=%d next-stage control and single handoff passed", phase, version, len(wire))
					return
				case "view_error", "check_expires", "check_changes_revision":
					f.checkBlocked(t, owner, until, nilewire.ErrOutboundStoppedLocally)
				case "independent_advance":
					if owner.Snapshot().Stage != nilewire.OutboundPayloads {
						t.Fatal("same binding stopped after independent advance")
					}
					if phase == "hello" {
						if err := initial.ReceiveInventory(src, f.history.reply(2, 3)); err != nil {
							t.Fatalf("independent summary was revoked: %v", err)
						}
					} else if p, err := initial.TakePlan(src); err != nil || p == nil {
						t.Fatalf("independent checked plan was revoked: %+v %v", p, err)
					}
					owner.StopLocally(src)
				case "independent_reselection":
					r, err := initial.TakeLocalHello(next)
					if err != nil || r == nil || r.Source != next {
						t.Fatalf("new attempt was revoked: %+v %v", r, err)
					}
					owner.StopLocally(src)
				}
				if kind != "short_write" && checks != 1 {
					t.Fatalf("post-write callback count=%d", checks)
				}
				// Only the fixture's core revision is changed in callbacks.
				// Rebind a new wire normally, after the call has returned.
				freshSrc := p2p.NileSyncSource{Peer: "B", Connection: 103}
				freshAt := now.Add(time.Minute)
				fresh := p79Open(t, owner, initial, freshSrc, phase, version, freshAt)
				trace := slices.Clone(fresh.s.events)
				if err := f.send(owner, freshAt); err != p2p.ErrNileStaticTransportWrongSource || !slices.Equal(trace, fresh.s.events) {
					t.Fatalf("old generation affected replacement: %v", err)
				}
				if err := fresh.send(owner, freshAt); err != nil {
					t.Fatal(err)
				}
				fresh.checkNext(t, owner, freshAt)
				t.Logf("%s %s v%d old_frame=%d replacement=%d recovered", phase, kind, version, len(wire), freshSrc.Connection)
			})
		}
	}
}
