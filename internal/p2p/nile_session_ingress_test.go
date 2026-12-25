package p2p_test

import (
	"bytes"
	"encoding/hex"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

type nileIngressCounts struct{ received, summaries, matches, fetches, pongs, departures int }

type nileIngressFixture struct {
	*sourceFixture
	ingress    nileIngressCounts
	calls      nileObservationCalls
	cutClockAt int
	cutTo      time.Time
}

func newNileIngressFixture(t *testing.T, head int64) *nileIngressFixture {
	t.Helper()
	x := &nileIngressFixture{sourceFixture: newSourceFixture(t, head)}
	x.opts.Sync.MaxHeight = 4
	c, err := p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B"}, x.opts, func() time.Time {
		x.calls.clock++
		if x.cutClockAt > 0 && x.calls.clock >= x.cutClockAt {
			return x.cutTo
		}
		return x.f.now
	}, func() (p2p.NileHelloChainView, error) {
		x.calls.acquire++
		return nileObservationView{x.current, &x.calls}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	return x
}

func (x *nileIngressFixture) deliver(t *testing.T, source p2p.NileSyncSource, wire []byte) (p2p.NileSessionResult, error) {
	t.Helper()
	x.ingress.received++
	out, err := x.coord.ReceiveSession(source, wire)
	outputs := 0
	for _, result := range []struct {
		present bool
		count   *int
	}{
		{out.Summary != nil, &x.ingress.summaries}, {out.HeadMatch != nil, &x.ingress.matches},
		{out.Fetch != nil, &x.ingress.fetches}, {out.Pong != nil, &x.ingress.pongs},
		{out.Departure != nil, &x.ingress.departures}, {out.History != nil, nil},
	} {
		if result.present {
			outputs++
			if result.count != nil {
				*result.count++
			}
		}
	}
	if outputs > 1 || (err != nil && outputs != 0) {
		t.Fatalf("one delivery yielded competing or rejected outputs: %+v, %v", out, err)
	}
	return out, err
}

func (x *nileIngressFixture) wantIgnored(t *testing.T, source p2p.NileSyncSource, wire []byte, reason p2p.NileSyncReason) {
	t.Helper()
	out, err := x.deliver(t, source, wire)
	wantNileSyncError(t, err, reason, p2p.NileIgnoreSyncMessage)
	if out != (p2p.NileSessionResult{}) {
		t.Fatalf("ignored event produced output: %+v", out)
	}
}

func (x *nileIngressFixture) wantNoOutput(t *testing.T, source p2p.NileSyncSource, wire []byte) {
	t.Helper()
	if out, err := x.deliver(t, source, wire); err != nil || out != (p2p.NileSessionResult{}) {
		t.Fatalf("unexpected output from %d/%x: %+v, %v", source.Connection, wire[0], out, err)
	}
}

func wantNileIngressFetch(t *testing.T, req *p2p.NileFetchRequest, source p2p.NileSyncSource, revision uint64, id [32]byte) {
	t.Helper()
	if req == nil || req.Source != source || req.ViewRevision != revision || req.Requested != 1 ||
		!slices.Equal(decodeNileFetchRequest(t, req.Message), [][32]byte{id}) {
		t.Fatalf("incorrect request for %x from %+v at rev %d: %+v", id, source, revision, req)
	}
}

func TestNileReceiveSessionHistoryThenAnnouncement(t *testing.T) {
	for _, mode := range []string{"direct_successor", "departure_with_stored_backup"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileIngressFixture(t, 1)
			c, f := x.coord, x.f
			start := x.current.local
			assertNileTransitionViewUnchanged(t, x.current)
			blocks := nileFetchFixtureBlocks(t)
			raw2, raw3 := nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, blocks[3])
			peerAt2 := nileAnnouncerHello(t, 2)
			ann := nileAnnouncementWire(1, f.ids[3][:])
			a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
			out, err := x.deliver(t, a, peerAt2)
			if err != nil || out.Summary == nil || out.Summary.Source != a || out.Summary.ViewRevision != start.Revision ||
				!slices.Equal(decodeNileSummary(t, out.Summary.Message), []p2p.NileChainPoint{start.Head}) {
				t.Fatalf("leading HELLO did not offer one summary from #1: %+v, %v", out, err)
			}
			out, err = x.deliver(t, a, f.reply(1, 2))
			if err != nil {
				t.Fatal(err)
			}
			wantNileIngressFetch(t, out.Fetch, a, start.Revision, f.ids[2])
			x.wantNoOutput(t, a, raw2)
			h2 := takeNileGuardedHistoryFixture(t, x.sourceFixture, a, 2, 2)
			again2, err := c.TakeGuardedHistoryBatch(a)
			wantNileSyncError(t, err, p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
			claimed, err := c.ReportGuardedHistoryResult(h2.Receipt, p2p.NileHistoryReportedCommitted)
			if again2 != nil || err != nil || claimed.Status != p2p.NileHistoryNeedsRecheck || claimed.Local != start || claimed.Matched != 0 {
				t.Fatalf("consumer claim or duplicate Take altered guarded history: %+v, %v", claimed, err)
			}
			wantNileGuardPending(t, c, a)
			x.wantIgnored(t, a, peerAt2, p2p.NileSyncWrongSource)
			x.current = freshNileHistoryGuardView(x.sourceFixture, 42, 0, 1, 2)
			local := x.current.local
			assertNileTransitionViewUnchanged(t, x.current)
			resolved, err := c.RecheckGuardedHistoryResult()
			if err != nil || !resolved.ViewChecked || resolved.Status != p2p.NileHistoryIncluded || resolved.Local != local || resolved.Matched != 1 {
				t.Fatalf("independent canonical #2 did not release history: %+v, %v", resolved, err)
			}
			c.Resume()
			check := x.attach(t, x.choose(t, a.Peer), 29)
			requireLocalHelloWire(t, check.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 2)
			out, err = x.deliver(t, check.Source, peerAt2)
			match := out.HeadMatch
			if err != nil || match == nil || match.Source != check.Source || match.Local != local || match.Peer.Head.Number != 2 ||
				match.Peer.Head.ID != hex.EncodeToString(f.ids[2][:]) || !match.Deadline.Equal(check.Deadline) {
				t.Fatalf("exact #2 did not offer one bound local choice: %+v, %v", out, err)
			}
			if r := c.Poll(); r.Stage != p2p.NileSourceHeadMatched || r.Source != check.Source || r.Choice != nil ||
				r.Progress != (p2p.NileFetchProgress{}) || !r.Until.Equal(match.Deadline) {
				t.Fatalf("same head opened work without caller selection: %+v", r)
			}
			x.wantIgnored(t, check.Source, peerAt2, p2p.NileSyncNoRequest)
			x.wantIgnored(t, check.Source, ann, p2p.NileSyncNoRequest)
			out, err = x.deliver(t, check.Source, []byte{0x22, 0xc0})
			if err != nil || out.Pong == nil || out.Pong.Source != check.Source || !bytes.Equal(out.Pong.Message, []byte{0x23, 0xc0}) {
				t.Fatalf("single ingress did not control same-head heartbeat: %+v, %v", out, err)
			}
			wait := x.opts.Sync.Timeout / 2
			if err := c.StartAnnouncementsFromHeadMatch(*match, wait); err != nil {
				t.Fatal(err)
			}
			wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*match, wait), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			stale, err := c.AttachAnnouncer(check.Source, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			if stale != nil {
				t.Fatal("history choice admitted an old connection to the new window")
			}
			live := p2p.NileSyncSource{Peer: a.Peer, Connection: 31}
			liveHello := attachNileAnnouncer(t, x.sourceFixture, live)
			if liveHello.ViewRevision != local.Revision {
				t.Fatalf("new live HELLO used wrong view: %+v", liveHello)
			}
			x.wantIgnored(t, check.Source, peerAt2, p2p.NileSyncWrongSource)
			x.wantIgnored(t, live, ann, p2p.NileSyncNoRequest)
			x.wantNoOutput(t, live, peerAt2) // a live HELLO is not another history choice
			x.wantIgnored(t, live, peerAt2, p2p.NileSyncNoRequest)
			out, err = x.deliver(t, live, ann)
			if err != nil {
				t.Fatal(err)
			}
			wantNileIngressFetch(t, out.Fetch, live, local.Revision, f.ids[3])
			x.wantNoOutput(t, live, ann)
			want := nileIngressCounts{received: 16, summaries: 1, matches: 1, fetches: 2, pongs: 1}
			from, retryRequests := live, 0
			if mode == "departure_with_stored_backup" {
				from = p2p.NileSyncSource{Peer: "fixture-B", Connection: 47}
				// Admit B before giving it the one announcement. The limited
				// round keeps this same-ID offer, so B need not announce again.
				attachNileAnnouncer(t, x.sourceFixture, from)
				x.wantNoOutput(t, from, peerAt2)
				x.wantNoOutput(t, from, ann)
				leaving := []byte{0x21, 0x08, 0x08}
				out, err := x.deliver(t, live, leaving)
				if err != nil || out.Departure == nil || out.Departure.Source != live || out.Departure.Stage != p2p.NileSourceBlocks ||
					!out.Departure.HasReason || !out.Departure.KnownReason || out.Departure.Reason != 8 {
					t.Fatalf("one departure did not retire the original source: %+v, %v", out, err)
				}
				x.wantIgnored(t, live, leaving, p2p.NileSyncWrongSource)
				if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncementRetry || p.Source != from || p.Choice != nil ||
					p.Last.Kind != p2p.NileStopSourceDisconnected || p.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("stored B evidence didn't allow explicit recovery: %+v", p)
				}
				retry, err := c.TakeAnnouncementRetry()
				if err != nil {
					t.Fatal(err)
				}
				wantNileIngressFetch(t, retry, from, local.Revision, f.ids[3])
				retryRequests++
				wantNileAnnouncementNoRetry(t, c, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				x.wantIgnored(t, live, raw3, p2p.NileSyncWrongSource)
				want.received, want.departures = 21, 1
			}
			x.wantNoOutput(t, from, raw3)
			if p := c.Observe(); p.Stage != p2p.NileSourceBatch || p.Anchor != local.Head ||
				p.Progress != (p2p.NileFetchProgress{Requested: 1, Received: 1, BufferedBytes: len(raw3)}) {
				t.Fatalf("successor not bound to the exact original head: %+v", p)
			}
			h3, err := c.TakeAnnouncedCandidate(from)
			if err != nil || h3 == nil || h3.Batch.Source != from || h3.Batch.Anchor != local.Head || h3.Batch.ViewRevision != local.Revision ||
				len(h3.Batch.Blocks) != 1 || h3.Batch.Blocks[0].Number != 3 || h3.Batch.Blocks[0].ID != f.ids[3] {
				t.Fatalf("expected exactly candidate #3: %+v, %v", h3, err)
			}
			again3, err := c.TakeAnnouncedCandidate(from)
			wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			x.wantIgnored(t, from, raw3, p2p.NileSyncNoRequest)
			if again3 != nil || x.current.local != local || x.ingress != want || c.Observe().Progress.BufferedBytes != 0 {
				t.Fatalf("duplicate handoff, extra work or premature local progress: received=%+v want=%+v", x.ingress, want)
			}
			x.current = freshNileHistoryGuardView(x.sourceFixture, 43, 0, 1, 3)
			assertNileTransitionViewUnchanged(t, x.current)
			checked, err := c.RecheckAnnouncementResult()
			if err != nil || !checked.ViewChecked || checked.Status != p2p.NileAnnouncementCanonicalIncluded || checked.Local != x.current.local {
				t.Fatalf("independent #3 evidence did not resolve the candidate: %+v, %v", checked, err)
			}
			t.Logf("rev41 head=1/%x -> rev42 head=2/%x -> rev43 head=3/%x; generations=%d,%d,%d->%d ingress=%+v explicit_retry=%d history_handoffs=1 live_handoffs=1 bytes=%d->0",
				start.Head.ID, local.Head.ID, checked.Local.Head.ID, a.Connection, check.Source.Connection, live.Connection, from.Connection,
				x.ingress, retryRequests, len(raw3))
		})
	}
}

func TestNileReceiveSessionAddsNoBindingReads(t *testing.T) {
	for _, mode := range []string{"equal_last_tick", "deadline_during_validation", "already_due", "ahead", "stale_view", "same_height_fork", "live_hello", "live_ping", "live_pong"} {
		t.Run(mode, func(t *testing.T) {
			type decision struct {
				calls     nileObservationCalls
				state     p2p.NileSourceObservation
				match     bool
				summary   string
				pong      string
				rejection string
			}
			var direct decision
			for _, ingress := range []string{"direct", "session"} {
				t.Run(ingress, func(t *testing.T) {
					x := newNileIngressFixture(t, 2)
					c := x.coord
					wire := nileAnnouncerHello(t, 2)
					var bound *p2p.NileLocalHello
					live := mode == "live_hello" || mode == "live_ping" || mode == "live_pong"
					if live {
						startNileIdleRecheck(t, x.sourceFixture, 4*x.opts.Sync.Timeout)
						bound = attachNileAnnouncer(t, x.sourceFixture, p2p.NileSyncSource{Peer: "fixture-A", Connection: 17})
						if mode != "live_hello" {
							admitNileKeepaliveAnnouncer(t, x.sourceFixture, bound.Source)
							wire = []byte{0x22, 0xc0}
							if mode == "live_pong" {
								wire[0] = 0x23
							}
						}
					} else {
						bound = x.attach(t, x.choose(t, "fixture-A"), 17)
					}
					switch mode {
					case "equal_last_tick", "deadline_during_validation":
						x.f.now = bound.Deadline.Add(-time.Nanosecond)
						x.cutTo, x.cutClockAt = bound.Deadline, 4 // just after the direct handler's third check
						if mode == "deadline_during_validation" {
							x.cutClockAt = 3 // the direct publication check first sees expiry
						}
					case "already_due":
						x.f.now = bound.Deadline
					case "ahead":
						wire = sourcePeerHello(t).Message
					case "stale_view":
						x.current.current++
					case "same_height_fork":
						peer := nileTransitionPeer(t, x.sourceFixture, 1, 2)
						peer.HeadBlockId.Hash[31] ^= 1
						wire = helloBytes(t, peer)
					}
					assertNileTransitionViewUnchanged(t, x.current)
					x.calls = nileObservationCalls{}
					var out p2p.NileSessionResult
					var err error
					if ingress == "session" {
						out, err = x.deliver(t, bound.Source, wire)
					} else if live {
						out.NileSessionMessages, err = c.ReceiveWithKeepalive(bound.Source, wire)
					} else {
						var r p2p.NileHistoryHelloResult
						r, err = c.ReceiveHistoryHelloForTransition(bound.Source, wire)
						out.Summary, out.HeadMatch = r.Summary, r.HeadMatch
					}
					got := decision{calls: x.calls, state: c.Observe(), match: out.HeadMatch != nil}
					if out.Summary != nil {
						got.summary = string(out.Summary.Message)
					}
					if out.Pong != nil {
						got.pong = string(out.Pong.Message)
					}
					if err != nil {
						got.rejection = err.Error()
					}
					if out.Fetch != nil || out.Departure != nil || out.History != nil || got.calls.acquire != 0 ||
						got.match != (mode == "equal_last_tick") || (got.summary != "") != (mode == "ahead") ||
						(got.pong != "") != (mode == "live_ping") {
						t.Fatalf("unexpected output or new view for %s: %+v, %v", mode, out, err)
					}
					switch mode {
					case "deadline_during_validation", "already_due":
						wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
					case "stale_view":
						wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
					case "same_height_fork":
						wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
					default:
						if err != nil {
							t.Fatal(err)
						}
					}
					if ingress == "direct" {
						direct = got
					} else if got != direct {
						t.Fatalf("routing changed clock/view checks, outputs or retirement: %+v, direct=%+v", got, direct)
					}
					t.Logf("%s %s: stage=%s match=%t summary=%t pong=%t clock=%d snapshots=%d revision_checks=%d acquire=%d", mode,
						ingress, got.state.Stage, got.match, got.summary != "", got.pong != "", got.calls.clock,
						got.calls.snapshot, got.calls.revision, got.calls.acquire)
				})
			}
		})
	}
}

func TestNileReceiveSessionRetainsLegacyAndMaintenanceGates(t *testing.T) {
	for _, legacy := range []string{"Receive", "ReceiveWithKeepalive"} {
		t.Run(legacy, func(t *testing.T) {
			x := newNileIngressFixture(t, 2)
			c := x.coord
			a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
			peer := nileAnnouncerHello(t, 2)
			var out p2p.NileSessionMessages
			var err error
			if legacy == "Receive" {
				out.NileSourceMessages, err = c.Receive(a, peer)
			} else {
				out, err = c.ReceiveWithKeepalive(a, peer)
			}
			wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
			p := c.Poll()
			if out != (p2p.NileSessionMessages{}) || p.Last.Kind != p2p.NileStopSourceUnsuitable || p.Last.Source != a ||
				p.Choice == nil || p.Choice.Peer != "fixture-B" {
				t.Fatalf("legacy equal head behavior changed: %+v, %+v", out, p)
			}
			x.wantIgnored(t, a, peer, p2p.NileSyncWrongSource) // no fallback after the old route retires this generation
		})
	}
	t.Run("maintenance_revokes_match", func(t *testing.T) {
		x := newNileIngressFixture(t, 2)
		c := x.coord
		a := x.attach(t, x.choose(t, "fixture-A"), 17).Source
		peer := nileAnnouncerHello(t, 2)
		out, err := x.deliver(t, a, peer)
		if err != nil || out.HeadMatch == nil {
			t.Fatalf("no initial mode choice: %+v, %v", out, err)
		}
		if err := c.PauseForMaintenance(); err != nil {
			t.Fatal(err)
		}
		calls := x.calls
		x.wantIgnored(t, a, peer, p2p.NileSyncWrongSource)
		x.wantIgnored(t, a, []byte{0x22, 0xc0}, p2p.NileSyncWrongSource)
		wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*out.HeadMatch, time.Second), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
		if x.calls != calls || c.Observe().Last.Kind != p2p.NileStopMaintenance || c.Poll().Choice != nil {
			t.Fatal("ingress or a revoked choice bypassed P40 maintenance")
		}
		c.Resume()
		fresh := x.attach(t, x.choose(t, a.Peer), 29).Source
		out, err = x.deliver(t, fresh, peer)
		if err != nil || out.HeadMatch == nil || out.HeadMatch.Source != fresh || x.ingress.matches != 2 {
			t.Fatalf("fresh authorized generation did not produce its own choice: %+v, %v", out, err)
		}
	})
}
