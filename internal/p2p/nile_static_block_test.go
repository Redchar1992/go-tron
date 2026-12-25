package p2p_test

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func p72Send(t *testing.T, owner *p2p.NileStaticTransport, f *p69Fixture, initial *p2p.NileInitialSync,
	policy p2p.NileSyncPolicy, limits p2p.NileFetchLimits, until time.Time, split int) p2p.NileStaticFetchResult {
	t.Helper()
	if split == 0 {
		p70Open(t, owner, f, initial, policy, until)
	} else {
		p68Bind(t, owner, f.src, f.staticTransportFixture, &p68Stream{staticTransportMemory: f.stream, chunk: split}, until)
		p68Send(t, owner, f.src, f.staticTransportFixture, initial, f.view, policy, until)
		f.handoff(t, owner, until)
		if err := owner.WriteInitialSummaryUntil(f.src, until); err != nil {
			t.Fatal(err)
		}
	}
	p71Ready(t, owner, f, until)
	r, err := owner.WriteInitialFetchUntil(f.src, limits, until)
	if err != nil || r.Source != f.src || r.BatchNumber != 1 || r.Requested == 0 {
		t.Fatalf("first write: %+v %v", r, err)
	}
	return r
}

func p72Zero(t *testing.T, got p2p.NileStaticBlockResult, err, want error) {
	t.Helper()
	if got != (p2p.NileStaticBlockResult{}) || !errors.Is(err, want) {
		t.Fatalf("block result=%+v error=%v want=%v", got, err, want)
	}
}

func TestNileStaticInitialBlockChecksOutOfOrderBatchWithoutTakingIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		chunk   int
		full    bool
	}{
		{"v0_full_page_prefetch", 0, 0, true},
		{"v1_bytewise_nonempty_body", 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 2003, Timeout: 45 * time.Second}
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			h := newNileInitialFixture(t)
			blocks := nileFetchFixtureBlocks(t)
			b3 := blocks[3]
			id3 := h.ids[3]
			if tc.version == 1 {
				b3.Transactions = []*core.Transaction{{RawData: &core.TransactionRaw{Timestamp: 1}}}
				root, err := block.CalcTxTrieRoot(b3.Transactions)
				if err != nil {
					t.Fatal(err)
				}
				b3.BlockHeader.RawData.TxTrieRoot = root
				id3 = nileFetchComputedID(t, b3)
			}
			wire2, wire3 := nileFetchWireBlock(t, blocks[2]), nileFetchWireBlock(t, b3)
			points := []nileWirePoint{{number: 1, hash: h.ids[1][:]}, {number: 2, hash: h.ids[2][:]}, {number: 3, hash: id3[:]}}
			last := int64(4)
			var remaining int64
			if tc.full {
				last, remaining = 2001, 1
			}
			for i := int64(4); i <= last; i++ {
				id := syntheticNileID(i)
				points = append(points, nileWirePoint{number: i, hash: id[:]})
			}
			reply := nileInventoryBytes(points, remaining)
			ping, pong, next := []byte{0xff, 8, 1}, []byte{0xfe, 8, 2}, []byte{0x22, 0xc0}
			f := p70Fixture(t, src, h, tc.version, p68Wrap(tc.version, reply, ping, wire3, wire3, pong, wire2, next))
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			ticket := p72Send(t, owner, f, initial, policy, p2p.NileFetchLimits{MaxBlocks: 2, MaxBlockBytes: 1024, MaxBatchBytes: 2048}, until, tc.chunk)
			if ticket.Requested != 2 || ticket.DeferredIDs != len(points)-3 || ticket.InventoryRemaining != remaining {
				t.Fatalf("wrong prefix: %+v", ticket)
			}
			s := f.stream
			sent, trace := bytes.Clone(s.out.Bytes()), slices.Clone(s.events)
			raw := sent
			for _, tag := range []byte{0xfd, 0x20, 0x08, 0x07} {
				frame, rest := p67Frame(t, raw)
				if tag != 0xfd {
					frame = p69Payload(t, tc.version, frame)
				}
				if frame[0] != tag || (tag == 0x07 && !slices.Equal(decodeNileFetchRequest(t, frame), [][32]byte{h.ids[2], id3})) {
					t.Fatalf("outbound request mismatch at %02x", tag)
				}
				raw = rest
			}
			if len(raw) != 0 {
				t.Fatal("extra outgoing frames")
			}
			for _, wrong := range []p2p.NileSyncSource{{Peer: "A", Connection: 100}, {Peer: "B", Connection: 101}} {
				r, err := alias.ReadInitialBlockUntil(wrong, until)
				p72Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			}
			r, err := owner.ReadInitialBlockUntil(src, time.Time{})
			p72Zero(t, r, err, nilewire.ErrOutboundReadDeadlineRequired)
			if !slices.Equal(s.events, trace) {
				t.Fatal("invalid source/deadline touched stream")
			}
			baseline, history := f.view.local, maps.Clone(f.view.history)
			attemptAt, short := base.Add(policy.Timeout), base.Add(20*time.Second)
			at := len(s.deadlines)
			for i, want := range []struct {
				kind           nilewire.TransportControlKind
				received, size int
				duplicate      bool
				ready          bool
			}{
				{kind: nilewire.TransportPing}, {received: 1, size: len(wire3)},
				{received: 1, size: len(wire3), duplicate: true}, {kind: nilewire.TransportPong},
				{received: 2, size: len(wire3) + len(wire2), ready: true},
			} {
				call := until
				if i == 4 {
					call = short
				}
				r, err = owner.ReadInitialBlockUntil(src, call)
				if err != nil || r.KeepAlive.Kind != want.kind || r.Received != want.received ||
					r.BufferedBytes != want.size || r.Duplicate != want.duplicate || r.Ready != want.ready {
					t.Fatalf("step %d: %+v %v", i, r, err)
				}
				if want.kind == 0 && (r.Source != src || r.ViewRevision != f.view.local.Revision ||
					r.BatchNumber != 1 || r.Requested != 2 || r.DeferredIDs != ticket.DeferredIDs || r.InventoryRemaining != remaining) {
					t.Fatalf("wrong association: %+v", r)
				}
				if i == 1 {
					if batch, err := initial.TakeFetchedBlocks(src); batch != nil || err == nil {
						t.Fatal("partial batch escaped")
					}
				}
			}
			if !slices.Equal(s.deadlines[at:], []time.Time{attemptAt, {}, attemptAt, {}, attemptAt, {}, attemptAt, {}, short, {}}) {
				t.Fatalf("receive deadlines: %v", s.deadlines[at:])
			}
			reads := 0
			for _, ev := range s.events[len(trace):] {
				if ev == "read" {
					reads++
				}
			}
			if (tc.chunk == 1 && reads != len(p68Wrap(tc.version, ping, wire3, wire3, pong, wire2))) ||
				!bytes.Equal(sent, s.out.Bytes()) {
				t.Fatalf("unexpected receive I/O: reads=%d", reads)
			}
			trace = slices.Clone(s.events)
			r, err = alias.ReadInitialBlockUntil(src, until)
			p72Zero(t, r, err, p2p.ErrNileStaticBlockNotPending)
			if !slices.Equal(trace, s.events) {
				t.Fatal("read after readiness consumed successor")
			}
			batch, err := initial.TakeFetchedBlocks(src)
			if err != nil || batch == nil || batch.Receipt == (p2p.NileFetchReceipt{}) || batch.BatchNumber != 1 ||
				batch.Source != src || batch.ViewRevision != f.view.local.Revision || batch.Anchor.ID != h.ids[1] ||
				batch.DeferredIDs != ticket.DeferredIDs || batch.InventoryRemaining != remaining || len(batch.Blocks) != 2 ||
				batch.Blocks[0].ID != h.ids[2] || batch.Blocks[0].Number != 2 || !bytes.Equal(batch.Blocks[0].Payload, wire2[1:]) ||
				batch.Blocks[1].ID != id3 || batch.Blocks[1].Number != 3 || !bytes.Equal(batch.Blocks[1].Payload, wire3[1:]) {
				t.Fatalf("ordered handoff: %+v %v", batch, err)
			}
			if again, err := initial.TakeFetchedBlocks(src); again != nil || err == nil {
				t.Fatal("second handoff succeeded")
			}
			m, err := alias.ReadClassifiedUntil(src, until)
			if err != nil || !bytes.Equal(next, m.UpperPayload) {
				t.Fatalf("next frame: %+v %v", m, err)
			}
			if err := alias.StopLocally(src); err != nilewire.ErrOutboundStoppedLocally {
				t.Fatal(err)
			}
			progress, err := initial.FetchProgress(src)
			if err != nil || !progress.AwaitingConsumer || !bytes.Equal(sent, s.out.Bytes()) ||
				baseline != f.view.local || !maps.Equal(history, f.view.history) {
				t.Fatalf("receipt or local chain affected by dedicated read and stop: %+v %v", progress, err)
			}
			t.Logf("v%d first-batch reads=%d buffered=%d ordered=2,3 deferred=%d remaining=%d extra_writes=0",
				tc.version, reads, len(wire2)+len(wire3), ticket.DeferredIDs, remaining)
		})
	}
}

func TestNileStaticInitialBlockRequiresSuccessfulFetchSend(t *testing.T) {
	base := time.Now()
	until := base.Add(time.Minute)
	initial := p2p.NewNileInitialSync(func() time.Time { return base })
	policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
	h := newNileInitialFixture(t)
	src := p2p.NileSyncSource{Peer: "A", Connection: 101}
	wire := nileFetchWireBlock(t, nileFetchFixtureBlocks(t)[3])
	f := p70Fixture(t, src, h, 1, p68Wrap(1, h.reply(2, 3), wire))
	owner := p2p.NewNileStaticTransport()
	p70Open(t, owner, f, initial, policy, until)
	p71Ready(t, owner, f, until)
	before := slices.Clone(f.stream.events)
	r, err := owner.ReadInitialBlockUntil(src, until)
	p72Zero(t, r, err, p2p.ErrNileStaticBlockNotPending)
	if !slices.Equal(before, f.stream.events) {
		t.Fatal("read before write touched the stream")
	}
	f.fault.armed, f.fault.cutAt, f.fault.bytes = true, 2, 1
	if _, err := owner.WriteInitialFetchUntil(src, p2p.NileFetchLimits{}, until); err != io.ErrShortWrite {
		t.Fatal(err)
	}
	before = slices.Clone(f.stream.events)
	r, err = owner.ReadInitialBlockUntil(src, until)
	p72Zero(t, r, err, io.ErrShortWrite)
	if !slices.Equal(before, f.stream.events) {
		t.Fatal("failed send opened a receive")
	}
}

func TestNileStaticInitialBlockDropsOnlyFailedOwnedBatch(t *testing.T) {
	for _, name := range []string{"unrequested", "deferred", "wrong_parent", "wrong_root", "conflicting_duplicate",
		"wrong_type", "status", "half_frame", "over_budget", "partial_stop", "partial_deadline", "stale_after_final_block"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			now := base
			until := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return now })
			policy := p2p.NileSyncPolicy{MaxHeight: 5, Timeout: 45 * time.Second}
			h := newNileInitialFixture(t)
			bs := nileFetchFixtureBlocks(t)
			b2, b3 := nileFetchWireBlock(t, bs[2]), nileFetchWireBlock(t, bs[3])
			body, claim := b3, h.ids[3]
			var reason p2p.NileSyncReason
			want := p2p.ErrNileStaticBlockFrame
			terminal := nilewire.ErrOutboundStoppedLocally
			maxBlock := max(len(b2), len(b3))
			switch name {
			case "unrequested":
				body = nileFetchWireBlock(t, bs[1])
				reason = p2p.NileFetchUnrequested
			case "wrong_parent":
				bs[3].BlockHeader.RawData.ParentHash[31] ^= 1
				body, claim = nileFetchWireBlock(t, bs[3]), nileFetchComputedID(t, bs[3])
				maxBlock = max(maxBlock, len(body))
				reason = p2p.NileFetchWrongParent
			case "wrong_root":
				bs[3].Transactions = []*core.Transaction{{RawData: &core.TransactionRaw{Timestamp: 1}}}
				body = nileFetchWireBlock(t, bs[3])
				maxBlock = max(maxBlock, len(body))
				reason = p2p.NileFetchWrongRoot
			case "conflicting_duplicate":
				body = p68Varint(bytes.Clone(b2), 31, 1)
				maxBlock = max(maxBlock, len(body))
				reason = p2p.NileFetchConflicting
			case "wrong_type":
				body = []byte{0x07, 0x08, 1}
			case "status":
				body = []byte{0xfc, 8, 1}
			case "half_frame":
				want, terminal = io.ErrUnexpectedEOF, io.ErrUnexpectedEOF
			case "over_budget":
				body = p68Bytes(bytes.Clone(b3), 31, bytes.Repeat([]byte{1}, maxBlock))
				reason = p2p.NileFetchSizeLimit
			case "partial_stop":
				want = terminal
			case "partial_deadline":
				want = os.ErrDeadlineExceeded
			}
			points := []nileWirePoint{{number: 1, hash: h.ids[1][:]}, {number: 2, hash: h.ids[2][:]}, {number: 3, hash: claim[:]}}
			if name == "deferred" {
				b4 := proto.Clone(bs[3]).(*core.Block)
				b4.BlockHeader.RawData.Number = 4
				b4.BlockHeader.RawData.ParentHash = h.ids[3][:]
				id4 := nileFetchComputedID(t, b4)
				points = append(points, nileWirePoint{number: 4, hash: id4[:]})
				body = nileFetchWireBlock(t, b4)
				maxBlock = max(maxBlock, len(body))
				reason = p2p.NileFetchUnrequested
			}
			tail := p68Wrap(1, nileInventoryBytes(points, 0), b2, body)
			if name == "half_frame" {
				tail = tail[:len(tail)-1]
			}
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			f := p70Fixture(t, src, h, 1, tail)
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			p72Send(t, owner, f, initial, policy, p2p.NileFetchLimits{MaxBlocks: 2, MaxBlockBytes: maxBlock, MaxBatchBytes: 2 * maxBlock}, until, 0)
			r, err := owner.ReadInitialBlockUntil(src, until)
			if err != nil || r.Received != 1 || r.Ready {
				t.Fatalf("first partial: %+v %v", r, err)
			}
			switch name {
			case "partial_stop":
				if err := alias.StopLocally(src); err != terminal {
					t.Fatal(err)
				}
			case "partial_deadline":
				now = base.Add(policy.Timeout)
			case "stale_after_final_block":
				checks := 0
				f.view.beforeCheck = func() {
					checks++
					if checks == 4 {
						f.view.current++
					}
				}
			}
			sent, trace := f.stream.out.Len(), slices.Clone(f.stream.events)
			r, err = alias.ReadInitialBlockUntil(src, until)
			if r != (p2p.NileStaticBlockResult{}) {
				t.Fatalf("invalid batch escaped: %+v", r)
			}
			switch {
			case reason != "":
				wantNileSyncError(t, err, reason, p2p.NileSelectAnotherPeer)
			case name == "stale_after_final_block":
				wantNileViewError(t, err, p2p.NileStaleLocalView, p2p.NileRefreshLocalView)
			default:
				p72Zero(t, r, err, want)
			}
			if (name == "partial_stop" || name == "partial_deadline") && !slices.Equal(trace, f.stream.events) {
				t.Fatal("stopped receive touched the stream")
			}
			trace = slices.Clone(f.stream.events)
			r, err = alias.ReadInitialBlockUntil(src, until)
			p72Zero(t, r, err, terminal)
			if !slices.Equal(trace, f.stream.events) || f.stream.out.Len() != sent || owner.Snapshot().Stage != nilewire.OutboundStopped {
				t.Fatal("fatal receive retried or wrote")
			}
			if progress, err := initial.FetchProgress(src); err == nil || progress != (p2p.NileFetchProgress{}) {
				t.Fatalf("failed batch retained buffers: %+v %v", progress, err)
			}
			fresh := p70Fixture(t, p2p.NileSyncSource{Peer: "A", Connection: 102}, h, 0, p68Wrap(0, h.reply(2, 3), b3))
			until = now.Add(time.Minute)
			p72Send(t, owner, fresh, initial, policy, p2p.NileFetchLimits{}, until, 0)
			trace = slices.Clone(fresh.stream.events)
			r, err = alias.ReadInitialBlockUntil(src, until)
			p72Zero(t, r, err, p2p.ErrNileStaticTransportWrongSource)
			if !slices.Equal(trace, fresh.stream.events) {
				t.Fatal("old generation touched fresh stream")
			}
			r, err = owner.ReadInitialBlockUntil(fresh.src, until)
			if err != nil || !r.Ready || r.Source != fresh.src || r.Received != 1 {
				t.Fatalf("new binding did not recover: %+v %v", r, err)
			}
			t.Logf("%s released owned partial; sticky=%v replacement=%d", name, terminal, r.Source.Connection)
		})
	}
}

func TestNileStaticInitialBlockDoesNotClearIndependentOrReselectedProgress(t *testing.T) {
	for _, name := range []string{"standalone_advanced", "replacement_during_core_check"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			initial := p2p.NewNileInitialSync(func() time.Time { return base })
			policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
			h := newNileInitialFixture(t)
			bs := nileFetchFixtureBlocks(t)
			b2, b3 := nileFetchWireBlock(t, bs[2]), nileFetchWireBlock(t, bs[3])
			src := p2p.NileSyncSource{Peer: "A", Connection: 101}
			f := p70Fixture(t, src, h, 0, p68Wrap(0, h.reply(1, 3), b2, b3))
			owner := p2p.NewNileStaticTransport()
			alias := *owner
			p72Send(t, owner, f, initial, policy, p2p.NileFetchLimits{}, until, 0)
			if name == "standalone_advanced" {
				// This is an intentional standalone competitor, not the
				// source of any successful dedicated result.
				if err := initial.ReceiveBlock(src, b3); err != nil {
					t.Fatal(err)
				}
				trace := slices.Clone(f.stream.events)
				r, err := alias.ReadInitialBlockUntil(src, until)
				p72Zero(t, r, err, p2p.ErrNileStaticBlockNotPending)
				if err := owner.StopLocally(src); err != nilewire.ErrOutboundStoppedLocally ||
					!slices.Equal(trace, f.stream.events) {
					t.Fatalf("independent progress touched wire: %v", err)
				}
				if p, err := initial.FetchProgress(src); err != nil || p.Received != 1 || p.BufferedBytes != len(b3) {
					t.Fatalf("standalone buffer lost: %+v %v", p, err)
				}
				return
			}
			r, err := owner.ReadInitialBlockUntil(src, until)
			if err != nil || r.Received != 1 || r.Ready {
				t.Fatalf("first partial: %+v %v", r, err)
			}
			fresh := p70Fixture(t, p2p.NileSyncSource{Peer: "B", Connection: 102}, h, 1, p68Wrap(1, h.reply(2, 3), b3))
			checks := 0
			var freshTrace []string
			f.view.beforeCheck = func() {
				checks++
				if checks != 3 {
					return
				}
				f.view.beforeCheck = nil
				if err := owner.StopLocally(src); err != nilewire.ErrOutboundStoppedLocally {
					t.Fatal(err)
				}
				p72Send(t, owner, fresh, initial, policy, p2p.NileFetchLimits{}, until, 0)
				freshTrace = slices.Clone(fresh.stream.events)
			}
			sent := f.stream.out.Len()
			r, err = alias.ReadInitialBlockUntil(src, until)
			if r != (p2p.NileStaticBlockResult{}) || err == nil || freshTrace == nil ||
				!slices.Equal(freshTrace, fresh.stream.events) || f.stream.out.Len() != sent {
				t.Fatalf("old in-flight block escaped or affected replacement: %+v %v", r, err)
			}
			r, err = alias.ReadInitialBlockUntil(fresh.src, until)
			if err != nil || !r.Ready || r.Source != fresh.src || r.Received != 1 {
				t.Fatalf("replacement lost state: %+v %v", r, err)
			}
		})
	}
}
