package p2p_test

import (
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type p80BoundaryStream struct {
	*staticTransportMemory
	afterPayload func()
	afterClear   func()
	prefixSeen   bool
}

func (s *p80BoundaryStream) Write(p []byte) (int, error) {
	n, err := s.staticTransportMemory.Write(p)
	if err == nil && n == len(p) && s.afterPayload != nil {
		if s.prefixSeen {
			update := s.afterPayload
			s.afterPayload = nil
			update()
		} else {
			s.prefixSeen = true
		}
	}
	return n, err
}

func (s *p80BoundaryStream) SetDeadline(at time.Time) error {
	err := s.staticTransportMemory.SetDeadline(at)
	if err == nil && at.IsZero() && s.afterClear != nil {
		update := s.afterClear
		s.afterClear = nil
		update()
	}
	return err
}

func TestNileStaticPostWriteRevisionAndDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		summary bool
		expiry  bool
		version byte
	}{
		{"hello_v0_stale", false, false, 0},
		{"hello_v1_expired", false, true, 1},
		{"summary_v0_stale", true, false, 0},
		{"summary_v1_expired", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			now := base
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			viewData := newNileInitialFixture(t)
			view := newLocalHelloView(viewData.ids, 0, 1, 2)
			id := [64]byte{2}
			app := p68App(viewData.ids, id[:], 201910292)
			var input []byte
			if tc.summary {
				input = p68Wrap(tc.version, app, viewData.reply(2, 3))
			} else {
				input = p68Wrap(tc.version, []byte{0xff, 8, 1}, app)
			}
			f := p67Fixture(t, tc.version, input)
			s := &p80BoundaryStream{staticTransportMemory: f.stream}
			deadline := base.Add(time.Minute)
			if err := owner.Bind(src, s, f.cfg, f.local, id[:], func(peer nilewire.TransportHello) (bool, error) {
				f.gates++
				s.events = append(s.events, "gate")
				return peer.From.NodeID == id, nil
			}, deadline); err != nil {
				t.Fatal(err)
			}
			requireStaticTransportExchange(t, owner, src, f, deadline)
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}
			if tc.summary {
				if err := owner.WriteApplicationHelloUntil(src, initial, view, policy, deadline); err != nil {
					t.Fatal(err)
				}
				if r, err := owner.ReadPeerApplicationHelloUntil(src, deadline); err != nil || r.Summary == nil {
					t.Fatalf("paired HELLO: %+v %v", r, err)
				}
			}
			until := base.Add(20 * time.Second)
			if tc.expiry {
				s.afterClear = func() { now = until }
			} else {
				s.afterPayload = func() { view.current++ }
			}
			trace, offset := len(s.events), s.out.Len()
			send := func() error {
				if tc.summary {
					return alias.WriteInitialSummaryUntil(src, until)
				}
				return alias.WriteApplicationHelloUntil(src, initial, view, policy, until)
			}
			err := send()
			if tc.expiry {
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("expired completed write: %v", err)
				}
			} else {
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			}
			p, rest := p67Frame(t, s.out.Bytes()[offset:])
			body := p69Payload(t, tc.version, p)
			if len(rest) != 0 || !slices.Equal(s.events[trace:], []string{"set", "write", "write", "clear"}) ||
				owner.Snapshot().Stage != nilewire.OutboundStopped {
				t.Fatalf("complete write followed by invalid handoff: %x %v", body, s.events[trace:])
			}
			if tc.summary {
				if !slices.Equal(decodeNileSummary(t, body), []p2p.NileChainPoint{view.local.Solid, view.local.Head}) {
					t.Fatal("incorrect sent summary")
				}
			} else if body[0] != 0x20 {
				t.Fatal("incorrect sent HELLO")
			}
			events := slices.Clone(s.events)
			if err := send(); !errors.Is(err, nilewire.ErrOutboundStoppedLocally) {
				t.Fatalf("retry: %v", err)
			}
			if tc.summary {
				r, err := owner.ReadInitialInventoryUntil(src, deadline)
				p70Zero(t, r, err, nilewire.ErrOutboundStoppedLocally)
			} else {
				r, err := owner.ReadPeerApplicationHelloUntil(src, deadline)
				p68Zero(t, r, err, nilewire.ErrOutboundStoppedLocally)
			}
			if !slices.Equal(events, s.events) {
				t.Fatal("expired binding wrote or read again")
			}
			t.Logf("one frame=%d bytes, invalid claimed handoff stopped, no replay/read", s.out.Len()-offset)
		})
	}
}
