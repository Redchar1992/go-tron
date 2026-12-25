package p2p_test

import (
	"encoding/hex"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func assertNileTransitionViewUnchanged(t *testing.T, v *localHelloViewFixture) {
	t.Helper()
	local, ids, bodies := v.local, maps.Clone(v.history), maps.Clone(v.bodies)
	t.Cleanup(func() {
		if v.local != local || !maps.Equal(v.history, ids) || !maps.Equal(v.bodies, bodies) {
			t.Fatalf("mode transition wrote to the canonical view: %s", nileViewSummary(local))
		}
	})
}

func TestNileHistoryOnlyRetainsPeerNotAhead(t *testing.T) {
	for _, mode := range []string{"equal", "fork", "behind", "ahead"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c := x.coord
			assertNileTransitionViewUnchanged(t, x.current)
			source := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			raw := nileAnnouncerHello(t, 2)
			switch mode {
			case "fork":
				peer := firstNileHello(t)
				peer.SolidBlockId.Number, peer.SolidBlockId.Hash = 1, x.f.ids[1][:]
				other := x.f.ids[2]
				other[31] ^= 1
				peer.HeadBlockId.Number, peer.HeadBlockId.Hash = 2, other[:]
				raw = helloBytes(t, peer)
			case "behind":
				raw = nileAnnouncerHello(t, 1)
			case "ahead":
				raw = sourcePeerHello(t).Message
			}
			out, err := c.Receive(source, raw)
			p := c.Poll()
			t.Logf("%s local=%s err=%v last=%s choice=%t stage=%s summary=%t fetch=%t", mode,
				nileViewSummary(x.current.local), err, p.Last.Kind, p.Choice != nil, p.Stage, out.Summary != nil, out.Fetch != nil)
			if mode == "ahead" {
				if err != nil || out.Summary == nil || out.Fetch != nil || p.Stage != p2p.NileSourceInventory || p.Choice != nil {
					t.Fatalf("legacy historical path was lost: %+v, %v, %+v", out, err, p)
				}
				return
			}
			wantNileViewError(t, err, p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer)
			if out != (p2p.NileSourceMessages{}) || p.Last.Kind != p2p.NileStopSourceUnsuitable || p.Choice == nil || p.Choice.Peer != "fixture-B" {
				t.Fatalf("legacy history generated work on a non-ahead head: %+v, %+v", out, p)
			}
		})
	}
}

func nileTransitionPeer(t *testing.T, x *sourceFixture, solid, head int64) *core.HelloMessage {
	t.Helper()
	p := firstNileHello(t)
	p.SolidBlockId = &core.HelloMessage_BlockId{Number: solid, Hash: slices.Clone(x.f.ids[solid][:])}
	p.HeadBlockId = &core.HelloMessage_BlockId{Number: head, Hash: slices.Clone(x.f.ids[head][:])}
	return p
}

func wantNileHeadMatch(t *testing.T, x *sourceFixture, source p2p.NileSyncSource, message []byte) *p2p.NileHeadMatch {
	t.Helper()
	r, err := x.coord.ReceiveHistoryHelloForTransition(source, message)
	if err != nil || r.Summary != nil || r.HeadMatch == nil || r.HeadMatch.Source != source || r.HeadMatch.Local != x.current.local ||
		r.HeadMatch.Peer.Head.ID != hex.EncodeToString(x.current.local.Head.ID[:]) || !x.f.now.Before(r.HeadMatch.Deadline) {
		t.Fatalf("HELLO did not yield a source-bound exact head choice: %+v, %v", r, err)
	}
	p := x.coord.Poll()
	if p.Stage != p2p.NileSourceHeadMatched || p.Source != source || p.Choice != nil || p.Last.Kind != p2p.NileStopHeadMatched ||
		!p.Until.Equal(r.HeadMatch.Deadline) || p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("head choice started work instead of awaiting a local decision: %+v", p)
	}
	return r.HeadMatch
}

func TestNileHeadMatchChecksNetworkExactHeadAndSolid(t *testing.T) {
	for _, mode := range []string{"solid_matches", "higher_solid_matches_interior", "higher_solid_missing", "higher_solid_conflicts", "solid_conflicts", "same_height_fork", "ahead", "behind", "wrong_genesis", "wrong_version"} {
		t.Run(mode, func(t *testing.T) {
			head := int64(2)
			if mode == "higher_solid_matches_interior" || mode == "higher_solid_missing" || mode == "higher_solid_conflicts" {
				head = 3
			}
			x := newSourceFixture(t, head)
			c := x.coord
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			peer := nileTransitionPeer(t, x, 1, head)
			switch mode {
			case "higher_solid_matches_interior", "higher_solid_missing", "higher_solid_conflicts":
				peer = nileTransitionPeer(t, x, 2, head)
				if mode == "higher_solid_missing" {
					delete(x.current.history, 2) // head/solid bounds remain present
				} else if mode == "higher_solid_conflicts" {
					peer.SolidBlockId.Hash[31] ^= 1
				}
			case "solid_conflicts":
				peer.SolidBlockId.Hash[31] ^= 1
			case "same_height_fork":
				peer.HeadBlockId.Hash[31] ^= 1
			case "ahead":
				peer = nileTransitionPeer(t, x, 2, 3)
			case "behind":
				peer = nileTransitionPeer(t, x, 1, 1)
			case "wrong_genesis":
				peer.GenesisBlockId.Hash[31] ^= 1
			case "wrong_version":
				peer.Version++
			}
			assertNileTransitionViewUnchanged(t, x.current)
			raw := helloBytes(t, peer)
			if mode == "solid_matches" || mode == "higher_solid_matches_interior" {
				m := wantNileHeadMatch(t, x, a, raw)
				if m.Peer.Solid.ID != hex.EncodeToString(peer.SolidBlockId.Hash) || m.Local.Solid.Number != 1 {
					t.Fatalf("match advanced local finality or lost actual compared solid: %+v", m)
				}
				t.Logf("%s local=%s peer_head=%d/%s peer_solid=%d/%s stage=%s summaries=0 fetches=0",
					mode, nileViewSummary(m.Local), m.Peer.Head.Number, m.Peer.Head.ID, m.Peer.Solid.Number, m.Peer.Solid.ID, c.Poll().Stage)
				return
			}
			r, err := c.ReceiveHistoryHelloForTransition(a, raw)
			p := c.Poll()
			if mode == "ahead" {
				if err != nil || r.Summary == nil || r.HeadMatch != nil || p.Stage != p2p.NileSourceInventory || p.Choice != nil {
					t.Fatalf("opt-in stopped a usable history source: %+v, %v, %+v", r, err, p)
				}
				return
			}
			reason, action := p2p.NilePeerNotAhead, p2p.NileSelectAnotherPeer
			switch mode {
			case "higher_solid_missing":
				reason, action = p2p.NileMissingHistory, p2p.NileInspectLocalView
			case "higher_solid_conflicts", "solid_conflicts":
				reason = p2p.NileSolidConflict
			case "wrong_genesis", "wrong_version":
				reason = p2p.NileInvalidHello
			}
			wantNileViewError(t, err, reason, action)
			if r.HeadMatch != nil || r.Summary != nil || (action == p2p.NileSelectAnotherPeer && (p.Choice == nil || p.Choice.Peer != "fixture-B")) ||
				(action == p2p.NileInspectLocalView && (p.Choice != nil || p.Last.Kind != p2p.NileStopLocal)) {
				t.Fatalf("an unverified exact head created a choice or wire work: %+v, %+v", r, p)
			}
			t.Logf("%s local=%s peer_head=%d/%x peer_solid=%d/%x decision=%s next_choice=%t summaries=0 fetches=0",
				mode, nileViewSummary(x.current.local), peer.HeadBlockId.Number, peer.HeadBlockId.Hash, peer.SolidBlockId.Number, peer.SolidBlockId.Hash, p.Stage, p.Choice != nil)
		})
	}
}

func TestNileHeadMatchFromGuardedHistoryToBoundedAnnouncements(t *testing.T) {
	for _, mode := range []string{"next_block", "idle_then_history"} {
		t.Run(mode, func(t *testing.T) {
			x := newNileGuardedHistoryFixture(t, 1)
			c, f := x.coord, x.f
			assertNileTransitionViewUnchanged(t, x.current)
			initial := x.current.local
			a := x.attach(t, x.choose(t, "fixture-A"), 11).Source
			r, err := c.ReceiveHistoryHelloForTransition(a, nileAnnouncerHello(t, 2))
			if err != nil || r.Summary == nil || r.HeadMatch != nil ||
				!slices.Equal(decodeNileSummary(t, r.Summary.Message), []p2p.NileChainPoint{initial.Head}) {
				t.Fatalf("history did not start at trusted #1: %+v, %v", r, err)
			}
			out, err := c.Receive(a, f.reply(1, 2))
			if err != nil || out.Fetch == nil || !slices.Equal(decodeNileFetchRequest(t, out.Fetch.Message), [][32]byte{f.ids[2]}) {
				t.Fatalf("expected only candidate #2, got %+v, %v", out, err)
			}
			raw2 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[2])
			if got, err := c.Receive(a, raw2); err != nil || got != (p2p.NileSourceMessages{}) {
				t.Fatalf("invalid candidate #2 delivery: %+v, %v", got, err)
			}
			h := takeNileGuardedHistoryFixture(t, x, a, 2, 2)
			claimed, err := c.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
			if err != nil || claimed.Status != p2p.NileHistoryNeedsRecheck || claimed.Local != initial {
				t.Fatalf("consumer claim replaced the local head: %+v, %v", claimed, err)
			}
			wantNileGuardPending(t, c, a)
			wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(p2p.NileHeadMatch{}, time.Second), p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
			// The test provider, not the coordinator, now exposes #2 as
			// canonical. Only this independent read releases P16.
			x.current = freshNileHistoryGuardView(x, 42, 0, 1, 2)
			assertNileTransitionViewUnchanged(t, x.current)
			included, err := c.RecheckGuardedHistoryResult()
			if err != nil || included.Status != p2p.NileHistoryIncluded || included.Local != x.current.local || included.Matched != 1 {
				t.Fatalf("#2 was not independently verified: %+v, %v", included, err)
			}
			c.Resume()
			checked := x.attach(t, x.choose(t, a.Peer), 19)
			requireLocalHelloWire(t, checked.Message, localHelloFixtureEndpoint(), f.ids, 0, 1, 2)
			peer := nileTransitionPeer(t, x, 2, 2) // solid higher than local, exactly comparable at head
			peerWire := helloBytes(t, peer)
			m := wantNileHeadMatch(t, x, checked.Source, peerWire)
			// A second receive and an old history reply must not reissue the choice.
			dup, err := c.ReceiveHistoryHelloForTransition(checked.Source, peerWire)
			wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			if dup.HeadMatch != nil || dup.Summary != nil {
				t.Fatal("duplicate HELLO generated work")
			}
			wantNileKeepaliveRejected(t, c, checked.Source, f.reply(1, 2), p2p.NileSyncNoRequest)
			wantNileSyncError(t, c.StartAnnouncementsWithIdleRecheck(time.Second), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*m, 0), p2p.NileSyncInvalidPolicy, p2p.NileInspectLocalView)
			wait := x.opts.Sync.Timeout / 2
			due := f.now.Add(wait)
			copyOfMatch := *m
			copyOfMatch.Peer.Solid.ID = "not-evidence"
			copyOfMatch.Local.Head = p2p.NileChainPoint{}
			if err := c.StartAnnouncementsFromHeadMatch(copyOfMatch, wait); err != nil {
				t.Fatalf("explicit transition did not use its private evidence: %v", err)
			}
			if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncements || p.Choice != nil || !p.Until.Equal(due) {
				t.Fatalf("did not open a bounded, freshly chosen observation window: %+v", p)
			}
			wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*m, wait), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			badPeer := p2p.NileSyncSource{Peer: "fixture-B", Connection: 24}
			_, err = c.AttachAnnouncer(badPeer, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			_, err = c.AttachAnnouncer(checked.Source, localHelloFixtureEndpoint(), localHelloStartMillis)
			wantNileSyncError(t, err, p2p.NileSyncNeedConnection, p2p.NileOpenFreshConnection)
			fresh := p2p.NileSyncSource{Peer: a.Peer, Connection: 25}
			localHello := attachNileAnnouncer(t, x, fresh)
			if localHello.ViewRevision != 42 || localHello.Source != fresh {
				t.Fatalf("live HELLO inherited the historic connection: %+v", localHello)
			}
			ann := nileAnnouncementWire(1, f.ids[3][:])
			wantNileKeepaliveRejected(t, c, fresh, ann, p2p.NileSyncNoRequest)
			wantNileKeepaliveRejected(t, c, checked.Source, ann, p2p.NileSyncWrongSource)
			if msg, err := c.ReceiveWithKeepalive(fresh, peerWire); err != nil || msg != (p2p.NileSessionMessages{}) {
				t.Fatalf("new announcer did not pass its own HELLO admission: %+v, %v", msg, err)
			}
			oldAnn := nileAnnouncementWire(1, f.ids[2][:])
			if msg, err := c.ReceiveWithKeepalive(fresh, oldAnn); err != nil || msg != (p2p.NileSessionMessages{}) {
				t.Fatalf("known canonical #2 was requested again: %+v, %v", msg, err)
			}
			if mode == "next_block" {
				next := fetchNileAnnouncement(t, x, fresh, nileAnnouncementWire(1, f.ids[2][:], f.ids[3][:]), f.ids[3])
				raw3 := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
				wantNileKeepaliveRejected(t, c, checked.Source, raw3, p2p.NileSyncWrongSource)
				h3 := takeNileAnnouncementForConsumer(t, x, fresh, raw3, p2p.NileChainPoint{Number: 3, ID: f.ids[3]})
				wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*m, wait), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				if h3.Batch.Anchor != included.Local.Head || h3.Batch.ViewRevision != 42 || c.Poll().Progress.BufferedBytes != 0 {
					t.Fatalf("fresh live handoff mixed with retired history: %+v", h3)
				}
				f.now = h3.ResultDue
				if p := c.Poll(); p.Stage != p2p.NileSourceAnnouncementReview || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
					t.Fatalf("expired live consumer did not keep its own unresolved handoff: %+v", p)
				}
				wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*m, wait), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
				wantNileConsumerBlocked(t, c)
				t.Logf("history %s -> candidate=%x included=%s matched=%+v peer_solid=%s fresh=%+v live_fetch=%x choices=2 HELLOs=3 summaries=1 history_fetches=1 announcement_fetches=1 handoffs=2",
					nileViewSummary(initial), f.ids[2], nileViewSummary(included.Local), m.Source, m.Peer.Solid.ID, fresh, next.Message)
				return
			}
			wantNileKeepalivePong(t, c, fresh)
			f.now = due.Add(-time.Nanosecond)
			if p := c.Poll(); !p.Until.Equal(due) || p.Stage != p2p.NileSourceAnnouncements || p.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("observation had already timed out or moved its deadline: %+v", p)
			}
			f.now = due
			idle := wantNileIdleRecheck(t, c.Poll(), included.Local, due, p2p.NileIdlePingOnly)
			wantNileKeepaliveRejected(t, c, fresh, ann, p2p.NileSyncWrongSource)
			if c.Poll().Choice != nil || !idle.OldInventorySeen {
				t.Fatal("idle cutoff automatically selected a peer or forgot prior facts")
			}
			c.Resume()
			b := x.attach(t, x.choose(t, "fixture-B"), 32).Source
			req := bufferNileHistoryGuardFixture(t, x, b, 2, 3)
			next := takeNileGuardedHistoryFixture(t, x, b, 3, 3)
			if req.Source != b || next.Batch.Anchor != included.Local.Head {
				t.Fatalf("idle recovery did not begin from trusted #2: %+v, %+v", req, next)
			}
			t.Logf("idle local=%s old_inventory=%t cutoff=%s fresh_history=%+v fetch=%x choices=3 HELLOs=4 summaries=2 history_fetches=2 announcement_fetches=0 handoffs=2",
				nileViewSummary(idle.Local), idle.OldInventorySeen, idle.CheckAt.UTC(), b, req.Message)
		})
	}
}

func TestNileHeadMatchCanDeclineAndKeepTryingHistory(t *testing.T) {
	x := newSourceFixture(t, 2)
	c := x.coord
	assertNileTransitionViewUnchanged(t, x.current)
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	m := wantNileHeadMatch(t, x, a, nileAnnouncerHello(t, 2))
	c.Resume()
	b := x.attach(t, x.choose(t, "fixture-B"), 19).Source
	wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*m, time.Second), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
	wantNileKeepaliveRejected(t, c, a, x.f.reply(2, 3), p2p.NileSyncWrongSource)
	out, err := c.ReceiveHistoryHelloForTransition(b, sourcePeerHello(t).Message)
	if err != nil || out.HeadMatch != nil || out.Summary == nil || out.Summary.Source != b || c.Poll().Stage != p2p.NileSourceInventory {
		t.Fatalf("declining a match did not preserve the next history source: %+v, %v", out, err)
	}
	t.Logf("declined choice from %+v; selected %+v and summarized rev%d; choices=2 HELLOs=2 summaries=1 fetches=0",
		a, b, out.Summary.ViewRevision)
}

func TestNileHeadMatchStaleChoiceRequiresFreshHistory(t *testing.T) {
	for _, mode := range []string{"during_hello_proof", "before_switch", "same_revision_changed_head", "before_new_hello", "expired_choice"} {
		t.Run(mode, func(t *testing.T) {
			x := newSourceFixture(t, 2)
			c := x.coord
			first := x.current.local
			assertNileTransitionViewUnchanged(t, x.current)
			a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
			raw := nileAnnouncerHello(t, 2)
			var err error
			var choice *p2p.NileHeadMatch
			reason, next := p2p.NileStaleLocalView, p2p.NileRefreshLocalView
			resumePeer := a.Peer
			if mode == "during_hello_proof" {
				old := x.current
				checks := 0
				old.beforeCheck = func() {
					checks++
					if checks == 2 {
						old.current++ // final revision check after the compared rows
					}
				}
				var r p2p.NileHistoryHelloResult
				r, err = c.ReceiveHistoryHelloForTransition(a, raw)
				if r.HeadMatch != nil || r.Summary != nil || checks != 2 {
					t.Fatalf("expired local view published HELLO work: %+v checks=%d", r, checks)
				}
			} else {
				choice = wantNileHeadMatch(t, x, a, raw)
				switch mode {
				case "before_switch":
					x.current = freshNileHistoryGuardView(x, 42, 0, 1, 2)
					err = c.StartAnnouncementsFromHeadMatch(*choice, time.Second)
				case "same_revision_changed_head":
					x.current = freshNileHistoryGuardView(x, first.Revision, 0, 1, 2)
					x.current.local.Head.ID[31] ^= 1
					x.current.history[2] = x.current.local.Head.ID
					err = c.StartAnnouncementsFromHeadMatch(*choice, time.Second)
					reason, next = p2p.NileInvalidLocalView, p2p.NileInspectLocalView
				case "before_new_hello":
					if err := c.StartAnnouncementsFromHeadMatch(*choice, time.Second); err != nil {
						t.Fatal(err)
					}
					x.current = freshNileHistoryGuardView(x, 42, 0, 1, 2)
					var h *p2p.NileLocalHello
					h, err = c.AttachAnnouncer(p2p.NileSyncSource{Peer: a.Peer, Connection: 19}, localHelloFixtureEndpoint(), localHelloStartMillis)
					if h != nil {
						t.Fatal("stale window emitted the first live HELLO")
					}
					resumePeer = "fixture-B" // successful switch had not cooled either peer
				case "expired_choice":
					x.f.now = choice.Deadline
					err = c.StartAnnouncementsFromHeadMatch(*choice, time.Second)
				}
			}
			if mode == "expired_choice" {
				wantNileSyncError(t, err, p2p.NileSyncTimedOut, p2p.NileOpenFreshConnection)
			} else {
				wantNileViewError(t, err, reason, next)
			}
			if p := c.Poll(); p.Stage != p2p.NileSourcePaused || p.Last.Kind != p2p.NileStopLocal || p.Last.Err != err ||
				p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("invalid choice left an active mode, punished a peer, or started work: %+v", p)
			}
			rejected := x.current.local
			reads := slices.Clone(x.current.reads)
			assertNileTransitionViewUnchanged(t, x.current)
			x.current = freshNileHistoryGuardView(x, 43, 0, 1, 2)
			assertNileTransitionViewUnchanged(t, x.current)
			if choice != nil {
				wantNileSyncError(t, c.StartAnnouncementsFromHeadMatch(*choice, time.Second), p2p.NileSyncWrongSource, p2p.NileIgnoreSyncMessage)
			}
			if c.Poll().Choice != nil || len(x.current.reads) != 0 {
				t.Fatal("a replaced view implicitly revived the old choice")
			}
			c.Resume()
			b := x.attach(t, x.choose(t, resumePeer), 29).Source
			out, err := c.Receive(b, sourcePeerHello(t).Message)
			if err != nil || out.Summary == nil || out.Summary.Source != b || out.Summary.ViewRevision != 43 || out.Fetch != nil {
				t.Fatalf("fresh history did not reacquire canonical state: %+v, %v", out, err)
			}
			t.Logf("%s first=%s rejected=%s reads=%v fresh_history=%s source=%+v choices=2 HELLOs=2 summaries=1 fetches=0",
				mode, nileViewSummary(first), nileViewSummary(rejected), reads, nileViewSummary(x.current.local), b)
		})
	}
}

func TestNileHeadMatchCannotSubstituteForNewAnnouncerAdmission(t *testing.T) {
	x := newSourceFixture(t, 2)
	c := x.coord
	assertNileTransitionViewUnchanged(t, x.current)
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	m := wantNileHeadMatch(t, x, a, nileAnnouncerHello(t, 2))
	wait := x.opts.Sync.Timeout / 2
	due := x.f.now.Add(wait)
	if err := c.StartAnnouncementsFromHeadMatch(*m, wait); err != nil {
		t.Fatal(err)
	}
	fresh := p2p.NileSyncSource{Peer: a.Peer, Connection: 19}
	attachNileAnnouncer(t, x, fresh)
	peer := nileTransitionPeer(t, x, 1, 2)
	peer.HeadBlockId.Hash[31] ^= 1
	got, err := c.ReceiveWithKeepalive(fresh, helloBytes(t, peer))
	wantNileSyncError(t, err, p2p.NileAnnouncementUnaligned, p2p.NileVerifyAncestor)
	if got != (p2p.NileSessionMessages{}) {
		t.Fatalf("new fork inherited the old connection's admission: %+v", got)
	}
	wantNileKeepaliveRejected(t, c, fresh, nileAnnouncementWire(1, x.f.ids[3][:]), p2p.NileSyncWrongSource)
	x.f.now = due
	wantNileIdleRecheck(t, c.Poll(), m.Local, due, p2p.NileIdleAllRetired)
	t.Logf("old matched head=%s fresh conflicting head=%x choices=1 HELLOs=2 summaries=0 fetches=0 after_idle=%s",
		m.Peer.Head.ID, peer.HeadBlockId.Hash, c.Poll().Stage)
}

func TestNileHeadMatchRechecksHigherSolidBeforeNewHello(t *testing.T) {
	x := newNileGuardedHistoryFixture(t, 3)
	c := x.coord
	assertNileTransitionViewUnchanged(t, x.current)
	a := x.attach(t, x.choose(t, "fixture-A"), 9).Source
	m := wantNileHeadMatch(t, x, a, sourcePeerHello(t).Message) // solid #2 within local tail
	if err := c.StartAnnouncementsFromHeadMatch(*m, time.Second); err != nil {
		t.Fatal(err)
	}
	// Head/solid boundaries and revision still match; the earlier peer
	// solid comparison cannot be reproduced from this acquired index.
	x.current = freshNileHistoryGuardView(x, m.Local.Revision, 0, 1, 3)
	other := x.f.ids[2]
	other[31] ^= 1
	x.current.history[2] = other
	assertNileTransitionViewUnchanged(t, x.current)
	h, err := c.AttachAnnouncer(p2p.NileSyncSource{Peer: a.Peer, Connection: 19}, localHelloFixtureEndpoint(), localHelloStartMillis)
	wantNileViewError(t, err, p2p.NileInvalidLocalView, p2p.NileInspectLocalView)
	if p := c.Poll(); h != nil || p.Stage != p2p.NileSourcePaused || p.Last.Kind != p2p.NileStopLocal || p.Choice != nil ||
		p.Progress != (p2p.NileFetchProgress{}) {
		t.Fatalf("a changed higher solid comparison handed out a HELLO or blamed the peer: %+v, %+v", h, p)
	}
	t.Logf("local=%s checked_higher_solid=%s new_index=%x reads=%v choices=1 HELLOs=1 new_live_HELLOs=0 fetches=0",
		nileViewSummary(m.Local), m.Peer.Solid.ID, other, x.current.reads)
}
