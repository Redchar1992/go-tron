package p2p_test

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

func continuityView(ids [4][32]byte, revision uint64, lowest, solid, head int64) *localHelloViewFixture {
	v := newLocalHelloView(ids, lowest, solid, head)
	v.local.Revision, v.current = revision, revision
	return v
}

func continuityModeFixture(t *testing.T) *sourceFixture {
	t.Helper()
	x := newSourceFixture(t, 2)
	x.opts.Sync.MaxHeight = 4 // a window at #3 must leave room for a successor
	c, err := p2p.NewNileSourceCoordinator([]string{"fixture-A", "fixture-B"}, x.opts, func() time.Time { return x.f.now },
		func() (p2p.NileHelloChainView, error) {
			x.acquired++
			return x.current, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	x.coord = c
	return x
}

func assertNileContinuityViewUnchanged(t *testing.T, v *localHelloViewFixture) {
	t.Helper()
	local, index, bodies := v.local, maps.Clone(v.history), maps.Clone(v.bodies)
	t.Cleanup(func() {
		if v.local != local || !maps.Equal(v.history, index) || !maps.Equal(v.bodies, bodies) {
			t.Fatalf("HELLO transition changed the read-only chain: %s", nileViewSummary(local))
		}
	})
}

func wantNileHelloContinuityPause(t *testing.T, c *p2p.NileSourceCoordinator, err error) {
	t.Helper()
	for i := 0; i < 3; i++ {
		status := c.Poll()
		if status.Stage != p2p.NileSourcePaused || status.Choice != nil || status.Last.Kind != p2p.NileStopLocal ||
			status.Last.Err != err || status.Progress != (p2p.NileFetchProgress{}) {
			t.Fatalf("local HELLO failure did not stop as local work: %+v", status)
		}
	}
}

func TestNileHelloContinuityAcrossSources(t *testing.T) {
	for _, mode := range []string{"stable", "advance", "regress", "same_height_other_id", "advance_over_conflict", "reused_revision", "pruned_anchor"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c := x.coord
			x.current = continuityView(x.f.ids, 41, 0, 2, 2)
			assertNileContinuityViewUnchanged(t, x.current)
			from := x.current.local
			a := x.attach(t, x.choose(t, "fixture-A"), 1)
			requireLocalHelloWire(t, a.Message, localHelloFixtureEndpoint(), x.f.ids, 0, 2, 2)
			if err := c.Disconnect(a.Source); err != nil {
				t.Fatal(err)
			}
			choice := x.choose(t, "fixture-B")
			ids, revision, low, solid := x.f.ids, uint64(42), int64(0), int64(2)
			switch mode {
			case "advance":
				solid = 3
			case "regress":
				solid = 1
			case "same_height_other_id":
				ids[2][31] ^= 1
			case "advance_over_conflict":
				solid = 3
				ids[2][31] ^= 1
			case "reused_revision":
				revision = 41
			case "pruned_anchor":
				low, solid = 3, 3
			}
			x.current = continuityView(ids, revision, low, solid, 3)
			assertNileContinuityViewUnchanged(t, x.current)
			hello, err := c.Attach(choice, p2p.NileSyncSource{Peer: choice.Peer, Connection: 2}, localHelloFixtureEndpoint(), localHelloStartMillis)
			p := c.Poll()
			t.Logf("%s from=%s to=%s second_HELLO=%t stage=%s err=%v views=%d requests=0 reads=%v", mode,
				nileViewSummary(from), nileViewSummary(x.current.local), hello != nil, p.Stage, err, x.acquired, x.current.reads)
			if mode == "stable" || mode == "advance" {
				if err != nil || hello == nil || p.Stage != p2p.NileSourceHello {
					t.Fatalf("compatible view did not hand out exactly one HELLO: %+v, %v, %+v", hello, err, p)
				}
				requireLocalHelloWire(t, hello.Message, localHelloFixtureEndpoint(), ids, low, solid, 3)
				return
			}
			if err == nil || hello != nil || p.Stage != p2p.NileSourcePaused || p.Choice != nil {
				t.Fatalf("incompatible transition handed out local HELLO: %+v, %v, stage=%s", hello, err, p.Stage)
			}
			reason := p2p.NileSolidConflict
			if mode == "reused_revision" {
				reason = p2p.NileInvalidLocalView
			} else if mode == "pruned_anchor" {
				reason = p2p.NileMissingHistory
				if slices.Contains(x.current.reads, "canonical:2@42") {
					t.Fatalf("pruned solid was read outside the retained range: %v", x.current.reads)
				}
			}
			wantNileViewError(t, err, reason, p2p.NileInspectLocalView)
			wantNileHelloContinuityPause(t, c, err)
		})
	}
}

func TestNileHelloContinuityTimeoutAndExplicitRecovery(t *testing.T) {
	x := newSourceFixture(t, 2)
	c := x.coord
	x.current = continuityView(x.f.ids, 41, 0, 2, 2)
	assertNileContinuityViewUnchanged(t, x.current)
	start := x.current.local
	a := x.attach(t, x.choose(t, "fixture-A"), 1)
	x.f.now = a.Deadline
	p := c.Poll() // no new frame is required to time out A
	if p.Choice == nil || p.Choice.Peer != "fixture-B" || p.Last.Kind != p2p.NileStopSourceTimeout ||
		p.Last.Source != a.Source || p.Progress != (p2p.NileFetchProgress{}) || c.Poll().Choice != nil {
		t.Fatalf("silent A did not rotate once to B: %+v", p)
	}
	bad := continuityView(x.f.ids, 42, 0, 1, 3)
	assertNileContinuityViewUnchanged(t, bad)
	x.current = bad
	b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 2}
	denied, err := c.Attach(*p.Choice, b, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
	if denied != nil {
		t.Fatal("B received a HELLO after local solid regressed")
	}
	wantNileHelloContinuityPause(t, c, err)
	peerHello := sourcePeerHello(t).Message
	wantNileKeepaliveRejected(t, c, a.Source, peerHello, p2p.NileSyncWrongSource)
	wantNileKeepaliveRejected(t, c, b, peerHello, p2p.NileSyncWrongSource)
	x.current = continuityView(x.f.ids, 7, 0, 2, 2)
	assertNileContinuityViewUnchanged(t, x.current)
	// An improved local view is not itself a request to resume.
	wantNileHelloContinuityPause(t, c, err)
	if len(x.current.reads) != 0 || x.acquired != 2 {
		t.Fatal("late events or polling implicitly acquired the replacement view")
	}
	c.Resume()
	fresh := x.attach(t, x.choose(t, b.Peer), 3) // local error did not cool B
	requireLocalHelloWire(t, fresh.Message, localHelloFixtureEndpoint(), x.f.ids, 0, 2, 2)
	if r := c.Poll(); r.Stage != p2p.NileSourceHello || r.Source != fresh.Source || r.Choice != nil ||
		r.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("recovery skipped admission or opened another selection: %+v", r)
	}
	wantNileKeepaliveRejected(t, c, b, peerHello, p2p.NileSyncWrongSource)
	summary, err := c.ReceiveWithKeepalive(fresh.Source, peerHello)
	if err != nil || summary.Summary == nil || summary.Fetch != nil || summary.Summary.ViewRevision != 7 ||
		!slices.Equal(decodeNileSummary(t, summary.Summary.Message), []p2p.NileChainPoint{x.current.local.Solid}) {
		t.Fatalf("did not use the exact restored solid/head #2: %+v, %v", summary, err)
	}
	request, err := c.ReceiveWithKeepalive(fresh.Source, x.f.reply(2, 3))
	if err != nil || request.Fetch == nil || request.Fetch.Source != fresh.Source ||
		!slices.Equal(decodeNileFetchRequest(t, request.Fetch.Message), [][32]byte{x.f.ids[3]}) {
		t.Fatalf("more than the missing successor was requested: %+v, %v", request, err)
	}
	raw := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	wantNileKeepaliveRejected(t, c, a.Source, raw, p2p.NileSyncWrongSource)
	if got, err := c.ReceiveWithKeepalive(fresh.Source, raw); err != nil || got != (p2p.NileSessionMessages{}) {
		t.Fatalf("successor did not enter the actual fetch path: %+v, %v", got, err)
	}
	batch, err := c.TakeBatch(fresh.Source)
	if err != nil || batch == nil || len(batch.Blocks) != 1 || batch.Blocks[0].ID != x.f.ids[3] ||
		batch.Anchor != x.current.local.Head || batch.Source != fresh.Source || c.Poll().Progress.BufferedBytes != 0 {
		t.Fatalf("wrong successor or duplicate progress on recovery: %+v, %v", batch, err)
	}
	if duplicate, err := c.TakeBatch(fresh.Source); duplicate != nil || err == nil || x.acquired != 3 {
		t.Fatalf("duplicate handoff or unexpected acquisition: %+v, %v; views=%d", duplicate, err, x.acquired)
	}
	t.Logf("A=%s B_rejected=%s B_resumed=%s B_reads=%v choices=3 HELLOs=2 summary=%x fetch=%x handoffs=1",
		nileViewSummary(start), nileViewSummary(bad.local), nileViewSummary(x.current.local), bad.reads, summary.Summary.Message, request.Fetch.Message)
}

func TestNileHelloContinuityFailedReadCannotAdvanceCheckpoint(t *testing.T) {
	for _, mode := range []string{"old_row_unavailable", "old_row_io_error", "revision_changes_after_old_row", "deadline_after_old_row"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c := x.coord
			x.current = continuityView(x.f.ids, 41, 0, 2, 2)
			assertNileContinuityViewUnchanged(t, x.current)
			a := x.attach(t, x.choose(t, "fixture-A"), 1)
			if err := c.Disconnect(a.Source); err != nil {
				t.Fatal(err)
			}
			choice := x.choose(t, "fixture-B")
			high := continuityView(x.f.ids, 42, 0, 3, 3)
			checks := 0
			due := x.f.now.Add(x.opts.Sync.Timeout)
			high.beforeCheck = func() {
				checks++
				switch {
				case mode == "old_row_io_error" && checks == 2:
					// Both new boundaries were read by P06. Fail the
					// extra read of #2, not those boundary reads.
					high.lookupErr = errors.New("fixture old solid row reader failed")
				case mode == "revision_changes_after_old_row" && checks == 3:
					high.current++
				case mode == "deadline_after_old_row" && checks == 3:
					x.f.now = due
				}
			}
			if mode == "old_row_unavailable" {
				delete(high.history, 2) // inside the advertised range, not a pruning conflict
			}
			assertNileContinuityViewUnchanged(t, high)
			x.current = high
			out, err := c.Attach(choice, p2p.NileSyncSource{Peer: choice.Peer, Connection: 2}, localHelloFixtureEndpoint(), localHelloStartMillis)
			switch mode {
			case "old_row_unavailable":
				wantNileViewError(t, err, p2p.NileMissingHistory, p2p.NileInspectLocalView)
			case "old_row_io_error":
				wantNileViewError(t, err, p2p.NileLocalReadFailed, p2p.NileInspectLocalView)
			case "revision_changes_after_old_row":
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			case "deadline_after_old_row":
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
			}
			if out != nil || checks != 3 || !slices.Contains(high.reads, "canonical:2@42") {
				t.Fatalf("failed late read advanced the checkpoint or did not exercise the old row: %+v, checks=%d reads=%v", out, checks, high.reads)
			}
			wantNileHelloContinuityPause(t, c, err)
			// These opposite controls require us to retain #2, neither
			// clearing it on failure nor promoting the unverified #3.
			x.current = continuityView(x.f.ids, 6, 0, 1, 2)
			assertNileContinuityViewUnchanged(t, x.current)
			c.Resume()
			choice = x.choose(t, "fixture-B")
			out, err = c.Attach(choice, p2p.NileSyncSource{Peer: choice.Peer, Connection: 3}, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
			if out != nil {
				t.Fatal("the failed read cleared the old solid")
			}
			wantNileHelloContinuityPause(t, c, err)
			x.current = continuityView(x.f.ids, 7, 0, 2, 2)
			assertNileContinuityViewUnchanged(t, x.current)
			c.Resume()
			good := x.attach(t, x.choose(t, "fixture-B"), 4)
			requireLocalHelloWire(t, good.Message, localHelloFixtureEndpoint(), x.f.ids, 0, 2, 2)
			if x.acquired != 4 || c.Poll().Progress != (p2p.NileFetchProgress{}) {
				t.Fatal("an unsuccessful check skipped ahead or queued a block request")
			}
			t.Logf("%s rejected=%s reads=%v retained=%s choices=4 HELLOs=2 requests=0", mode,
				nileViewSummary(high.local), high.reads, nileViewSummary(x.current.local))
		})
	}
}

func TestNileHelloContinuityAcrossModes(t *testing.T) {
	for _, mode := range []string{"history_to_announcements", "announcements_to_history", "prepared_window_without_hello", "old_row_changes_before_live_hello"} {
		t.Run(mode, func(t *testing.T) {
			x := continuityModeFixture(t)
			c := x.coord
			start := continuityView(x.f.ids, 41, 0, 2, 2)
			assertNileContinuityViewUnchanged(t, start)
			x.current = start
			a := p2p.NileSyncSource{Peer: "fixture-A", Connection: 1}
			b := p2p.NileSyncSource{Peer: "fixture-B", Connection: 2}
			if mode == "announcements_to_history" {
				beginNileAnnouncements(t, x)
				attachNileAnnouncer(t, x, a) // no peer HELLO or consumer handoff
				c.StopAnnouncements()
			} else {
				out := x.attach(t, x.choose(t, a.Peer), a.Connection)
				requireLocalHelloWire(t, out.Message, localHelloFixtureEndpoint(), x.f.ids, 0, 2, 2)
				if err := c.Cancel(a); err != nil {
					t.Fatal(err)
				}
			}
			bad := continuityView(x.f.ids, 42, 0, 1, 2)
			var err error
			switch mode {
			case "history_to_announcements":
				x.current = bad
				err = c.StartAnnouncements()
				wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
			case "announcements_to_history":
				// Even advancing to #3 may not replace the earlier solid ID.
				ids := x.f.ids
				ids[2][31] ^= 1
				bad = continuityView(ids, 42, 0, 3, 3)
				x.current = bad
				c.Resume()
				choice := x.choose(t, a.Peer)
				var out *p2p.NileLocalHello
				out, err = c.Attach(choice, p2p.NileSyncSource{Peer: choice.Peer, Connection: 2}, localHelloFixtureEndpoint(), localHelloStartMillis)
				wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
				if out != nil {
					t.Fatal("history forgot the announcement checkpoint")
				}
			case "prepared_window_without_hello", "old_row_changes_before_live_hello":
				// An open but silent window must neither publish nor learn
				// a new solid point. Recheck the old #2 at actual handoff.
				x.current = continuityView(x.f.ids, 42, 0, 3, 3)
				beginNileAnnouncements(t, x)
				bad = x.current
				reason, next := p2p.NileStaleLocalView, p2p.NileRefreshLocalView
				if mode == "prepared_window_without_hello" {
					bad.current++
				} else {
					other := x.f.ids[2]
					other[31] ^= 1
					bad.history[2] = other
					reason, next = p2p.NileSolidConflict, p2p.NileInspectLocalView
				}
				var out *p2p.NileLocalHello
				out, err = c.AttachAnnouncer(b, localHelloFixtureEndpoint(), localHelloStartMillis)
				wantNileViewError(t, err, reason, next)
				if out != nil {
					t.Fatal("changed window handed out its unverified local HELLO")
				}
			}
			assertNileContinuityViewUnchanged(t, bad)
			wantNileHelloContinuityPause(t, c, err)
			x.current = continuityView(x.f.ids, 7, 0, 2, 2)
			assertNileContinuityViewUnchanged(t, x.current)
			if mode == "announcements_to_history" {
				c.Resume()
				hello := x.attach(t, x.choose(t, a.Peer), 3)
				requireLocalHelloWire(t, hello.Message, localHelloFixtureEndpoint(), x.f.ids, 0, 2, 2)
			} else {
				beginNileAnnouncements(t, x)
				b.Connection = 3
				attachNileAnnouncer(t, x, b)
			}
			if c.Poll().Progress != (p2p.NileFetchProgress{}) {
				t.Fatal("a handoff or mode switch invented block progress")
			}
			t.Logf("%s start=%s rejected=%s reads=%v restored=%s HELLOs=2 requests=0", mode,
				nileViewSummary(start.local), nileViewSummary(bad.local), bad.reads, nileViewSummary(x.current.local))
		})
	}
}

func TestNileHelloContinuityDoesNotFreezeUnfinalizedHeadOrTrustPeerSolid(t *testing.T) {
	x := newSourceFixture(t, 2) // local head #2, solid #1
	c := x.coord
	first := x.current
	assertNileContinuityViewUnchanged(t, first)
	a := x.attach(t, x.choose(t, "fixture-A"), 1)
	peer, err := c.Receive(a.Source, sourcePeerHello(t).Message) // peer claims solid #2
	if err != nil || peer.Summary == nil || peer.Fetch != nil {
		t.Fatalf("fixture peer was not admitted for a summary: %+v, %v", peer, err)
	}
	if err := c.Disconnect(a.Source); err != nil {
		t.Fatal(err)
	}
	fork := x.f.ids
	fork[2][31] ^= 1
	x.current = continuityView(fork, 7, 0, 1, 2)
	assertNileContinuityViewUnchanged(t, x.current)
	b := x.attach(t, x.choose(t, "fixture-B"), 2)
	requireLocalHelloWire(t, b.Message, localHelloFixtureEndpoint(), fork, 0, 1, 2)
	if c.Poll().Progress != (p2p.NileFetchProgress{}) {
		t.Fatal("the new unfixed head inherited old peer work")
	}
	if err := c.Cancel(b.Source); err != nil {
		t.Fatal(err)
	}
	c.Resume()
	confirmed := continuityView(x.f.ids, 8, 0, 3, 3)
	assertNileContinuityViewUnchanged(t, confirmed)
	x.current = confirmed
	fresh := x.attach(t, x.choose(t, b.Source.Peer), 3)
	requireLocalHelloWire(t, fresh.Message, localHelloFixtureEndpoint(), x.f.ids, 0, 3, 3)
	if err := c.Cancel(fresh.Source); err != nil {
		t.Fatal(err)
	}
	c.Resume()
	choice := x.choose(t, b.Source.Peer)
	x.current = continuityView(x.f.ids, 9, 0, 2, 3)
	assertNileContinuityViewUnchanged(t, x.current)
	denied, err := c.Attach(choice, p2p.NileSyncSource{Peer: choice.Peer, Connection: 4}, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileSolidConflict, p2p.NileInspectLocalView)
	if denied != nil {
		t.Fatal("a real #3 HELLO did not replace the old checkpoint")
	}
	wantNileHelloContinuityPause(t, c, err)
	t.Logf("first=%s offered_fork_head=%x last_handoff=%s regression=%s choices=4 HELLOs=3 summaries=1 requests=0",
		nileViewSummary(first.local), fork[2], nileViewSummary(confirmed.local), nileViewSummary(x.current.local))
}
