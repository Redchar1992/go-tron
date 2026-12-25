package p2p_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

const (
	longNileStart      int64 = 3
	longNileGoal       int64 = 10003
	longNileEnd              = longNileGoal + 3
	longNilePage             = 2000 // successors, excluding the repeated anchor
	longNileBatch            = 100
	longNileBlockBytes       = 128
	longNileBatchBytes       = longNileBatch * longNileBlockBytes
	longNileIdle             = 8 * time.Second
)

// The immutable index is computed before the coordinator sees any messages.
// A harness publication installs a new snapshot; advancing that fixture's
// revision invalidates old handles. There is no node, execution or database.
type longNileView struct {
	local   p2p.NileChainSnapshot
	ids     [][32]byte
	current *uint64
}

func (v *longNileView) Snapshot() (p2p.NileChainSnapshot, error) { return v.local, nil }

func (v *longNileView) CheckRevision(revision uint64) error {
	if revision != v.local.Revision || revision != *v.current {
		return p2p.ErrNileViewStale
	}
	return nil
}

func (v *longNileView) CanonicalID(revision uint64, height int64) ([32]byte, bool, error) {
	if err := v.CheckRevision(revision); err != nil {
		return [32]byte{}, false, err
	}
	if height < v.local.Lowest || height > v.local.Head.Number {
		return [32]byte{}, false, nil
	}
	return v.ids[height], true, nil
}

func (v *longNileView) HasRetainedBlocks(revision uint64, low, high int64) (bool, error) {
	if err := v.CheckRevision(revision); err != nil {
		return false, err
	}
	return v.local.Lowest <= low && low <= high && high <= v.local.Head.Number, nil // fixture prefix only
}

type longNileCount struct{ requests, received, handed int }

type longNileRecovery struct {
	t                    *testing.T
	ids                  [][32]byte
	counts               []longNileCount
	envelope             *core.HelloMessage
	current              *longNileView
	coord                *p2p.NileSourceCoordinator
	now                  time.Time
	revision, generation uint64
	handedThrough        int64
	fetches, handed      int // request and handoff events, not individual block IDs
	peak, released       int // accepted deframed bytes as counted by the coordinator
	maxPage, maxSummary  int
	lost                 p2p.NileSyncSource
}

func newLongNileRecovery(t *testing.T) *longNileRecovery {
	t.Helper()
	x := &longNileRecovery{t: t, ids: make([][32]byte, longNileEnd+1), counts: make([]longNileCount, longNileEnd+1),
		envelope: firstNileHello(t), now: time.Unix(1700000000, 0), revision: 40, handedThrough: longNileStart}
	known := nileFixtureIDs(t)
	copy(x.ids, known[:])
	for n := longNileStart + 1; n <= longNileEnd; n++ {
		// Independent oracle: wire tags for BlockHeader.raw (#2 zero root,
		// #3 parent, #7 number), standard hash and height prefix. Fetch
		// input uses generated protobufs below; never use block.ID or a
		// coordinator response to populate these expectations.
		header := append([]byte{0x12, 32}, make([]byte, 32)...)
		header = append(header, 0x1a, 32)
		header = append(header, x.ids[n-1][:]...)
		header = binary.AppendUvarint(append(header, 0x38), uint64(n))
		id := sha256.Sum256(header)
		binary.BigEndian.PutUint64(id[:8], uint64(n))
		x.ids[n] = id
	}
	x.publish(longNileStart)
	var err error
	x.coord, err = p2p.NewNileGuardedHistoryCoordinator([]string{"fixture-A", "fixture-B"},
		p2p.NileSourceOptions{
			Sync:     p2p.NileSyncPolicy{MaxHeight: longNileEnd, Timeout: 3 * time.Second},
			Fetch:    p2p.NileFetchLimits{MaxBlocks: longNileBatch, MaxBlockBytes: longNileBlockBytes, MaxBatchBytes: longNileBatchBytes},
			Cooldown: time.Minute,
		}, func() time.Time { return x.now }, func() (p2p.NileHelloChainView, error) { return x.current, nil })
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *longNileRecovery) point(n int64) p2p.NileChainPoint {
	return p2p.NileChainPoint{Number: n, ID: x.ids[n]}
}

func (x *longNileRecovery) publish(head int64) {
	x.t.Helper()
	if head != x.handedThrough {
		x.t.Fatalf("test attempted to publish #%d before independently checking handoffs through #%d", head, x.handedThrough)
	}
	x.revision++
	x.current = &longNileView{local: p2p.NileChainSnapshot{Revision: x.revision, GenesisID: x.ids[0],
		Solid: x.point(max(1, head-35)), Head: x.point(head)}, ids: x.ids, current: &x.revision}
}

func (x *longNileRecovery) block(n int64) []byte {
	return nileFetchWireBlock(x.t, &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: n, TxTrieRoot: make([]byte, 32), ParentHash: x.ids[n-1][:],
	}}})
}

func (x *longNileRecovery) peerHello(head int64) []byte {
	peer := proto.CloneOf(x.envelope)
	solid := max(1, head-35)
	peer.SolidBlockId = &core.HelloMessage_BlockId{Number: solid, Hash: x.ids[solid][:]}
	peer.HeadBlockId = &core.HelloMessage_BlockId{Number: head, Hash: x.ids[head][:]}
	return helloBytes(x.t, peer)
}

func (x *longNileRecovery) source(peer string) p2p.NileSyncSource {
	x.generation++
	return p2p.NileSyncSource{Peer: peer, Connection: x.generation}
}

func (x *longNileRecovery) checkLocalHello(hello *p2p.NileLocalHello, source p2p.NileSyncSource, err error) {
	x.t.Helper()
	if err != nil || hello == nil || hello.Source != source || hello.ViewRevision != x.revision || !x.now.Before(hello.Deadline) {
		x.t.Fatalf("local HELLO at %s on %+v: %+v, %v", nileViewSummary(x.current.local), source, hello, err)
	}
	raw, err := p2p.InspectNileHello(hello.Message)
	view := x.current.local
	if err != nil || raw == nil || raw.Head != (p2p.PeerBlock{Number: view.Head.Number, ID: fmt.Sprintf("%x", view.Head.ID)}) ||
		raw.Solid != (p2p.PeerBlock{Number: view.Solid.Number, ID: fmt.Sprintf("%x", view.Solid.ID)}) {
		x.t.Fatalf("HELLO did not represent the given snapshot: %+v, %v", raw, err)
	}
}

func (x *longNileRecovery) attachHistory() p2p.NileSyncSource {
	x.t.Helper()
	x.coord.Resume()
	p := x.coord.Poll()
	if p.Stage != p2p.NileSourceConnecting || p.Choice == nil || p.Progress != (p2p.NileFetchProgress{}) {
		x.t.Fatalf("no fresh historical choice at %s: %+v", nileViewSummary(x.current.local), p)
	}
	source := x.source(p.Choice.Peer)
	out, err := x.coord.Attach(*p.Choice, source, localHelloFixtureEndpoint(), localHelloStartMillis)
	x.checkLocalHello(out, source, err)
	return source
}

func (x *longNileRecovery) request(source p2p.NileSyncSource, req *p2p.NileFetchRequest, first, last int64) {
	x.t.Helper()
	if req == nil || req.Source != source || req.ViewRevision != x.revision || req.Requested != int(last-first+1) ||
		req.Requested > longNileBatch || !x.now.Before(req.Deadline) ||
		!slices.Equal(decodeNileFetchRequest(x.t, req.Message), x.ids[first:last+1]) {
		x.t.Fatalf("request not bound to the expected #%d..#%d at revision %d from %+v: %+v", first, last, x.revision, source, req)
	}
	x.fetches++
	for n := first; n <= last; n++ {
		x.counts[n].requests++
	}
}

func (x *longNileRecovery) beginHistory(source p2p.NileSyncSource, peerHead int64) int64 {
	x.t.Helper()
	local := x.current.local
	out, err := x.coord.ReceiveWithKeepalive(source, x.peerHello(peerHead))
	if err != nil || out.Summary == nil || out.Summary.Source != source || out.Summary.ViewRevision != local.Revision ||
		out.Fetch != nil || out.History != nil || out.Pong != nil || out.Departure != nil {
		x.t.Fatalf("summary at local #%d, peer #%d on %+v: %+v, %v", local.Head.Number, peerHead, source, out, err)
	}
	summary := decodeNileSummary(x.t, out.Summary.Message)
	if len(summary) == 0 || len(summary) > 30 || summary[0] != local.Solid || summary[len(summary)-1] != local.Head {
		x.t.Fatalf("incorrect summary bounds at %s: %+v", nileViewSummary(local), summary)
	}
	for i, p := range summary {
		if p.Number < local.Solid.Number || p.Number > local.Head.Number || p != x.point(p.Number) ||
			(i > 0 && p.Number <= summary[i-1].Number) {
			x.t.Fatalf("incorrect summary point #%d on %+v", p.Number, source)
		}
	}
	x.maxSummary = max(x.maxSummary, len(summary))
	anchor := local.Head.Number
	end := min(peerHead, anchor+longNilePage)
	page := make([]nileWirePoint, 0, end-anchor+1)
	for n := anchor; n <= end; n++ {
		page = append(page, nileWirePoint{n, x.ids[n][:]})
	}
	x.maxPage = max(x.maxPage, len(page)-1)
	out, err = x.coord.ReceiveWithKeepalive(source, nileInventoryBytes(page, peerHead-end))
	if err != nil || out.Fetch == nil || out.Summary != nil || out.History != nil || out.Pong != nil || out.Departure != nil {
		x.t.Fatalf("inventory #%d..#%d (remaining=%d) on %+v: %+v, %v", anchor, end, peerHead-end, source, out, err)
	}
	last := min(anchor+longNileBatch, end)
	x.request(source, out.Fetch, anchor+1, last)
	if out.Fetch.DeferredIDs != int(end-last) || out.Fetch.InventoryRemaining != peerHead-end {
		x.t.Fatalf("page #%d..#%d lost its unrequested IDs or remaining count: %+v", anchor, end, out.Fetch)
	}
	return last
}

func (x *longNileRecovery) receiveBlock(source p2p.NileSyncSource, n int64) int {
	x.t.Helper()
	wire := x.block(n)
	out, err := x.coord.ReceiveWithKeepalive(source, wire)
	if err != nil || out != (p2p.NileSessionMessages{}) || len(wire) > longNileBlockBytes {
		x.t.Fatalf("receiving #%d on %+v: bytes=%d %+v, %v", n, source, len(wire), out, err)
	}
	x.counts[n].received++
	return len(wire)
}

func (x *longNileRecovery) buffered(source p2p.NileSyncSource, wanted, received, wireBytes int) {
	x.t.Helper()
	r := x.coord.Poll()
	want := p2p.NileFetchProgress{Requested: wanted, Received: received, BufferedBytes: wireBytes}
	if r.Source != source || r.Progress != want || wireBytes > longNileBatchBytes {
		x.t.Fatalf("buffer on %+v at #%d: got %+v, need %+v", source, x.current.local.Head.Number, r, want)
	}
	x.peak = max(x.peak, r.Progress.BufferedBytes)
}

func (x *longNileRecovery) handoff(source p2p.NileSyncSource, batch *p2p.NileFetchedBatch, last int64, wireBytes int) {
	x.t.Helper()
	local := x.current.local
	first := local.Head.Number + 1
	if batch == nil || batch.Source != source || batch.ViewRevision != local.Revision || batch.Anchor != local.Head ||
		len(batch.Blocks) != int(last-first+1) || batch.Receipt != (p2p.NileFetchReceipt{}) || x.handedThrough+1 != first {
		x.t.Fatalf("handoff #%d..#%d does not match %+v at %s: %+v", first, last, source, nileViewSummary(local), batch)
	}
	for i, b := range batch.Blocks {
		n := first + int64(i)
		if b.Number != n || b.ID != x.ids[n] || x.counts[n].handed != 0 || !bytes.Equal(b.Payload, x.block(n)[1:]) {
			x.t.Fatalf("candidate #%d mismatch, skip, or replay on %+v: height=%d id=%x want=%x", n, source, b.Number, b.ID, x.ids[n])
		}
		x.counts[n].handed++
	}
	if p := x.coord.Poll(); p.Progress != (p2p.NileFetchProgress{AwaitingConsumer: true}) || p.Choice != nil ||
		x.current.local != local {
		x.t.Fatalf("consumer handoff retained bytes, selected a source or moved the view: %+v", p)
	}
	x.handedThrough = last
	x.released += wireBytes
	x.handed++
}

func (x *longNileRecovery) finishHistory(source p2p.NileSyncSource, last int64, loseReport bool) {
	x.t.Helper()
	local := x.current.local
	first := local.Head.Number + 1
	var wireBytes int
	for n := last; n >= first; n-- { // peer responses may arrive out of order; handoffs may not
		wireBytes += x.receiveBlock(source, n)
	}
	size := int(last - first + 1)
	x.buffered(source, size, size, wireBytes)
	h, err := x.coord.TakeGuardedHistoryBatch(source)
	if err != nil || h == nil || h.Receipt == (p2p.NileHistoryHandoffReceipt{}) {
		x.t.Fatalf("history handoff #%d..#%d on %+v: %+v, %v", first, last, source, h, err)
	}
	x.handoff(source, h.Batch, last, wireBytes)
	if loseReport {
		x.loseHistoryReport(source, h)
	} else {
		r, err := x.coord.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
		if err != nil || r.Status != p2p.NileHistoryNeedsRecheck || r.Matched != 0 || r.Next != p2p.NileRefreshLocalView ||
			r.Local != local || x.current.local != local {
			x.t.Fatalf("a report claimed unverified progress at #%d: %+v, %v", local.Head.Number, r, err)
		}
	}
	x.publish(last)
	r, err := x.coord.RecheckGuardedHistoryResult()
	if err != nil || r.Status != p2p.NileHistoryIncluded || !r.ViewChecked || r.Matched != size ||
		r.Source != source || r.FromRevision != local.Revision || r.Anchor != local.Head ||
		r.Local != x.current.local || r.Next != p2p.NileVerifyAncestor {
		x.t.Fatalf("independent view over #%d..#%d did not reconcile: %+v, %v", first, last, r, err)
	}
	if p := x.coord.Poll(); p.Stage != p2p.NileSourcePaused || p.Choice != nil || p.Progress != (p2p.NileFetchProgress{}) {
		x.t.Fatalf("checked history did not require explicit continuation at #%d: %+v", last, p)
	}
	if loseReport {
		if r.Reported != "" {
			x.t.Fatalf("lost report unexpectedly supplied outcome: %+v", r)
		}
		_, err := x.coord.ReportGuardedHistoryResult(h.Receipt, p2p.NileHistoryReportedCommitted)
		wantNileSyncError(x.t, err, p2p.NileHistoryGuardBadReceipt, p2p.NileIgnoreSyncMessage)
		x.t.Logf("lost receipt resolved independently: source=%+v requested/handed #%d..#%d, old report inert, %s",
			source, first, last, nileViewSummary(r.Local))
	}
}

func (x *longNileRecovery) loseHistoryReport(source p2p.NileSyncSource, h *p2p.NileGuardedHistoryBatch) {
	x.t.Helper()
	before := x.current.local
	x.now = h.ResultDue // one report never arrives within its original deadline
	p := x.coord.Poll()
	if p.Stage != p2p.NileSourceHistoryGuardReview || p.Choice != nil || !p.Until.IsZero() {
		x.t.Fatalf("lost report did not expire into a local recheck: %+v", p)
	}
	r, err := x.coord.RecheckGuardedHistoryResult()
	if err != nil || r.Status != p2p.NileHistoryNeedsRecheck || r.Reported != "" || r.Next != p2p.NileRefreshLocalView ||
		r.Local != before || r.Matched != 0 || x.current.local != before {
		x.t.Fatalf("read without new canonical evidence did not remain unresolved: %+v, %v", r, err)
	}
	x.coord.Resume()
	again, err := x.coord.TakeGuardedHistoryBatch(source)
	wantNileSyncError(x.t, err, p2p.NileHistoryGuardPending, p2p.NileIgnoreSyncMessage)
	p = x.coord.Poll()
	if again != nil || p.Stage != p2p.NileSourceHistoryGuardReview || p.Choice != nil ||
		p.Progress != (p2p.NileFetchProgress{}) {
		x.t.Fatalf("expired/unknown history report allowed replay or new work: %+v, %+v", again, p)
	}
	x.t.Logf("lost report: source=%+v parent #%d, candidate through #%d, held at %s, requests=%d",
		source, before.Head.Number, x.handedThrough, r.Status, x.fetches)
}

func (x *longNileRecovery) enterLive() p2p.NileSyncSource {
	x.t.Helper()
	local := x.current.local
	old := x.attachHistory()
	hello := x.peerHello(local.Head.Number)
	match, err := x.coord.ReceiveHistoryHelloForTransition(old, hello)
	if err != nil || match.HeadMatch == nil || match.Summary != nil || match.HeadMatch.Source != old ||
		match.HeadMatch.Local != local || match.HeadMatch.Peer.Head.ID != fmt.Sprintf("%x", local.Head.ID) {
		x.t.Fatalf("same-head transition at %s on %+v: %+v, %v", nileViewSummary(local), old, match, err)
	}
	if p := x.coord.Poll(); p.Stage != p2p.NileSourceHeadMatched || p.Progress != (p2p.NileFetchProgress{}) {
		x.t.Fatalf("same-head match became implicit progress or work: %+v", p)
	}
	if err := x.coord.StartAnnouncementsFromHeadMatch(*match.HeadMatch, longNileIdle); err != nil {
		x.t.Fatalf("start limited announcements on %+v: %v", old, err)
	}
	fresh := x.source(old.Peer)
	out, err := x.coord.AttachAnnouncer(fresh, localHelloFixtureEndpoint(), localHelloStartMillis)
	x.checkLocalHello(out, fresh, err)
	wantNileKeepaliveRejected(x.t, x.coord, old, hello, p2p.NileSyncWrongSource)
	r, err := x.coord.ReceiveWithKeepalive(fresh, hello)
	p := x.coord.Poll()
	if err != nil || r != (p2p.NileSessionMessages{}) || p.Stage != p2p.NileSourceAnnouncements ||
		p.Choice != nil || !p.Until.Equal(x.now.Add(longNileIdle)) || x.current.local != local {
		x.t.Fatalf("new limited window did not admit exact head without fetch: %+v, %+v, %v", r, p, err)
	}
	x.t.Logf("P21 one-peer same head, no readiness: history=%+v live=%+v %s deadline=%s",
		old, fresh, nileViewSummary(local), p.Until.UTC())
	return fresh
}

func TestNileLongGuardedRecovery(t *testing.T) {
	x := newLongNileRecovery(t)
	c := x.coord
	t.Logf("initial_gap=%d remote_head=%d %s", longNileGoal-longNileStart, longNileGoal, nileViewSummary(x.current.local))
	const dropAt, partial, loseAt = 1003, 11, 5003
	// Bounds are scripted by the oracle and the request cap, not by a
	// returned head, ID list, or consumer's claim.
	for head := longNileStart; head < longNileGoal; head += longNileBatch {
		if x.current.local.Head != x.point(head) {
			t.Fatalf("bulk loop reached unexpected head before starting #%d: %s", head, nileViewSummary(x.current.local))
		}
		source := x.attachHistory()
		last := x.beginHistory(source, longNileGoal)
		if head == dropAt {
			if source.Peer != "fixture-A" {
				t.Fatalf("expected primary before scripted disconnect, got %+v", source)
			}
			var bytes int
			for n := head + 1; n <= head+partial; n++ {
				bytes += x.receiveBlock(source, n)
			}
			wantNileKeepaliveRejected(t, c, source, x.block(head+1), p2p.NileFetchDuplicate)
			x.buffered(source, longNileBatch, partial, bytes)
			x.lost = source
			if err := c.Disconnect(source); err != nil {
				t.Fatal(err)
			}
			choice := c.Poll()
			if choice.Choice == nil || choice.Choice.Peer != "fixture-B" || choice.Last.Source != source ||
				choice.Last.Kind != p2p.NileStopSourceDisconnected || choice.Progress != (p2p.NileFetchProgress{}) ||
				x.current.local.Head != x.point(head) {
				t.Fatalf("partial fetch not discarded/reselected at the same anchor: %+v", choice)
			}
			x.released += bytes
			source = x.source(choice.Choice.Peer)
			out, err := c.Attach(*choice.Choice, source, localHelloFixtureEndpoint(), localHelloStartMillis)
			x.checkLocalHello(out, source, err)
			retryLast := x.beginHistory(source, longNileGoal)
			if retryLast != last {
				t.Fatalf("new source uses a shifted range #%d..#%d", head+1, retryLast)
			}
			wantNileKeepaliveRejected(t, c, x.lost, x.block(head+1), p2p.NileSyncWrongSource)
			x.buffered(source, longNileBatch, 0, 0)
			t.Logf("partial disconnect source=%+v discarded_bytes=%d received=%d duplicate/late=ignored retry_source=%+v range=%d..%d anchor=%x",
				x.lost, bytes, partial, source, head+1, last, x.ids[head])
		}
		x.finishHistory(source, last, last == loseAt)
		if (last-longNileStart)%longNilePage == 0 {
			t.Logf("bulk segment #%d/%x .. #%d/%x end_source=%+v fetches=%d handoffs=%d peak=%d released=%d %s",
				last-longNilePage+1, x.ids[last-longNilePage+1], last, x.ids[last], source, x.fetches, x.handed,
				x.peak, x.released, nileViewSummary(x.current.local))
		}
	}

	live := x.enterLive()
	hint := x.point(longNileGoal + 2)
	gap := nileAnnouncementWire(1, hint.ID[:])
	out, err := c.ReceiveWithKeepalive(live, gap)
	p := c.Poll()
	if err != nil || out.History == nil || out.History.Source != live || out.History.ViewRevision != x.revision ||
		out.History.LocalHead != x.point(longNileGoal) || out.History.Announced != hint ||
		out.History.Reason != p2p.NileAnnouncementGap || out.Fetch != nil || out.Summary != nil ||
		p.Stage != p2p.NileSourcePaused || p.Choice != nil || p.Last.Kind != p2p.NileStopAnnouncementHistory ||
		x.current.local.Head != x.point(longNileGoal) || x.counts[hint.Number] != (longNileCount{}) {
		t.Fatalf("ahead H+2 hint was treated as a block or allowed to skip the missing H+1: %+v, %+v, %v", out, p, err)
	}
	wantNileKeepaliveRejected(t, c, live, gap, p2p.NileSyncWrongSource)
	history := x.attachHistory()
	last := x.beginHistory(history, longNileGoal+2)
	wantNileKeepaliveRejected(t, c, live, x.block(hint.Number), p2p.NileSyncWrongSource)
	x.finishHistory(history, last, false)
	t.Logf("missing-parent recovery: old=%+v hint=%d/%x new_history=%+v requested_exactly=%d/%x,%d/%x %s",
		live, hint.Number, hint.ID, history, longNileGoal+1, x.ids[longNileGoal+1], hint.Number, hint.ID, nileViewSummary(x.current.local))

	live = x.enterLive()
	next := x.point(longNileEnd)
	ann := nileAnnouncementWire(1, next.ID[:])
	out, err = c.ReceiveWithKeepalive(live, ann)
	if err != nil || out.Summary != nil || out.History != nil {
		t.Fatalf("direct successor #%d on new window: %+v, %v", next.Number, out, err)
	}
	x.request(live, out.Fetch, next.Number, next.Number)
	if repeat, err := c.ReceiveWithKeepalive(live, ann); err != nil || repeat != (p2p.NileSessionMessages{}) {
		t.Fatalf("duplicate live announcement emitted work: %+v, %v", repeat, err)
	}
	wireBytes := x.receiveBlock(live, next.Number)
	x.buffered(live, 1, 1, wireBytes)
	h, err := c.TakeAnnouncedCandidate(live)
	if err != nil || h == nil || h.Receipt == (p2p.NileAnnouncementReceipt{}) {
		t.Fatalf("live handoff: %+v, %v", h, err)
	}
	x.handoff(live, h.Batch, next.Number, wireBytes)
	again, err := c.TakeAnnouncedCandidate(live)
	wantNileSyncError(t, err, p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
	if again != nil {
		t.Fatal("live candidate handed out twice")
	}
	local := x.current.local
	r, err := c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
	if err != nil || r.Status != p2p.NileAnnouncementWaitingView || r.Next != p2p.NileRefreshLocalView ||
		r.Local != local || x.current.local != local {
		t.Fatalf("report alone verified the direct successor: %+v, %v", r, err)
	}
	x.publish(next.Number)
	r, err = c.RecheckAnnouncementResult()
	if err != nil || !r.ViewChecked || r.Status != p2p.NileAnnouncementCanonicalIncluded || r.Next != p2p.NileOpenAnnouncementWindow ||
		r.Source != live || r.FromRevision != local.Revision || r.Parent != local.Head || r.Candidate != next || r.Local != x.current.local {
		t.Fatalf("independent resumed-live check: %+v, %v", r, err)
	}
	_, err = c.ReportAnnouncementResult(h.Receipt, p2p.NileAnnouncementReportedCommitted)
	wantNileSyncError(t, err, p2p.NileAnnouncementBadReceipt, p2p.NileIgnoreSyncMessage)
	t.Logf("verified direct successor %d/%x source=%+v %s", next.Number, next.ID, live, nileViewSummary(x.current.local))

	var requested, received, handed int
	for n := longNileStart + 1; n <= longNileEnd; n++ {
		before := x.counts[n]
		want := longNileCount{requests: 1, received: 1, handed: 1}
		if n > dropAt && n <= dropAt+longNileBatch {
			want.requests++
		}
		if n > dropAt && n <= dropAt+partial {
			want.received++
		}
		if before != want {
			t.Fatalf("height #%d has missing, repeated or unexpected activity: %+v want %+v", n, before, want)
		}
		requested, received, handed = requested+before.requests, received+before.received, handed+before.handed
	}
	p = c.Poll()
	var acceptedBytes int
	for n := longNileStart + 1; n <= longNileEnd; n++ {
		acceptedBytes += x.counts[n].received * len(x.block(n))
	}
	if x.handedThrough != longNileEnd || x.fetches != 103 || x.handed != 102 || x.maxPage != longNilePage ||
		x.released != acceptedBytes || p.Progress != (p2p.NileFetchProgress{}) || p.Choice != nil {
		t.Fatalf("aggregate mismatch: fetches=%d handoffs=%d released=%d accepted=%d through=%d max_page=%d poll=%+v",
			x.fetches, x.handed, x.released, acceptedBytes, x.handedThrough, x.maxPage, p)
	}
	t.Logf("total requests=%d requested_ids=%d received_blocks=%d handoff_batches=%d handed_blocks=%d re_requested_ids=%d redelivered_blocks=%d max_page=%d max_summary=%d peak_bytes=%d released_bytes=%d buffered_bytes=%d %s",
		x.fetches, requested, received, x.handed, handed, requested-handed, received-handed, x.maxPage, x.maxSummary,
		x.peak, x.released, p.Progress.BufferedBytes, nileViewSummary(x.current.local))
}
