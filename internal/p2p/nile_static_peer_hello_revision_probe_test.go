//go:build nile_p77_probe

package p2p_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

// The test stream may advance its fixture's chain revision after reading a
// fragment. It neither calls the holder nor changes its private state.
type p77RevisionStream struct {
	p68Stream
	afterRead func()
}

func (s *p77RevisionStream) Read(p []byte) (int, error) {
	n, err := s.p68Stream.Read(p)
	if n > 0 && s.afterRead != nil {
		update := s.afterRead
		s.afterRead = nil
		update()
	}
	return n, err
}

func TestNileStaticPeerHelloP77RevisionProbe(t *testing.T) {
	for _, tc := range []struct {
		name      string
		version   byte
		chunk     int
		tag       byte
		staleFrom string
	}{
		{"v0_prefetched_ping_pre_stale", 0, 0, 0xff, "before"},
		{"v1_prefetched_hello_pre_stale", 1, 0, 0x20, "before"},
		{"v1_split_hello_pre_stale", 1, 1, 0x20, "before"},
		{"v1_split_pong_changes_during_read", 1, 1, 0xfe, "during"},
		{"v0_split_hello_changes_during_read", 0, 1, 0x20, "during"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			deadline := base.Add(time.Minute)
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			fix := newNileInitialFixture(t)
			view := newLocalHelloView(fix.ids, 0, 1, 2)
			id := [64]byte{2}
			app := p68App(fix.ids, id[:], 201910292)
			incoming := app
			if tc.tag != 0x20 {
				incoming = []byte{tc.tag, 8, 1}
			}
			f := p67Fixture(t, tc.version, p68Wrap(tc.version, incoming, []byte{0x22, 0xc0}))
			s := &p77RevisionStream{p68Stream: p68Stream{staticTransportMemory: f.stream, chunk: tc.chunk}}
			if err := owner.Bind(src, s, f.cfg, f.local, id[:], func(h nilewire.TransportHello) (bool, error) {
				f.gates++
				s.events = append(s.events, "gate")
				return h.From.NodeID == id, nil
			}, deadline); err != nil {
				t.Fatal(err)
			}
			p68Send(t, owner, src, f, initial, view, p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 40 * time.Second}, deadline)
			if tc.staleFrom == "before" {
				view.current++
			} else {
				s.afterRead = func() { view.current++ }
			}

			trace, writes, available := slices.Clone(s.events), bytes.Clone(s.out.Bytes()), s.in.Len()
			r, err := alias.ReadPeerApplicationHelloUntil(src, deadline)
			delta := s.events[len(trace):]
			var reads, sets, clears, sent int
			for _, event := range delta {
				switch event {
				case "read":
					reads++
				case "set":
					sets++
				case "clear":
					clears++
				case "write":
					sent++
				}
			}
			t.Logf("tag=%02x revision=%d->%d reads=%d set=%d clear=%d writes=%d uncached_bytes_consumed=%d keepalive=%t summary=%t err=%v",
				tc.tag, view.local.Revision, view.current, reads, sets, clears, sent,
				available-s.in.Len(), r.KeepAlive != nil, r.Summary != nil, err)
			if sent != 0 || !bytes.Equal(writes, s.out.Bytes()) {
				t.Fatal("HELLO receive emitted a frame")
			}
			if tc.staleFrom == "before" && (len(delta) != 0 || s.in.Len() != available) {
				t.Error("already-stale attempt entered the reader")
			}
			if tc.staleFrom == "during" && (s.afterRead != nil || reads == 0) {
				t.Fatal("fixture did not change revision during a segmented read")
			}
			var failure *p2p.NileAdmissionError
			if r != (p2p.NileStaticPeerHelloResult{}) || !errors.As(err, &failure) ||
				failure.Reason != p2p.NileStaleLocalView || failure.Next != p2p.NileRefreshLocalView {
				t.Fatalf("stale receive published progress or wrong error: %+v %v", r, err)
			}
		})
	}
}
