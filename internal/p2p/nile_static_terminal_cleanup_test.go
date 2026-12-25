package p2p

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Build the input queue before binding. All progress below is produced by
// the real transport holder and core; the observer never writes either.
func p76Start(t *testing.T, owner *NileStaticTransport, s *NileInitialSync, src NileSyncSource, version int32, until time.Time,
	stage string, queue func(block3, block4 []byte) [][]byte) p75Flow {
	t.Helper()
	f := p75Flow{src: src, view: &p75View{}}
	v := f.view
	genesis, err := hex.DecodeString(config.NileGenesisID)
	if err != nil {
		t.Fatal(err)
	}
	v.ids[0] = [32]byte(genesis)
	for n := 1; n <= 4; n++ {
		b := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
			Number: int64(n), ParentHash: v.ids[n-1][:], TxTrieRoot: make([]byte, 32),
		}}}
		id, err := block.ID(b)
		if err != nil {
			t.Fatal(err)
		}
		v.ids[n] = [32]byte(id)
		f.body[n] = p75Encode(t, 0x02, b)
	}
	v.state = NileChainSnapshot{Revision: 41, GenesisID: v.ids[0],
		Solid: NileChainPoint{Number: 1, ID: v.ids[1]}, Head: NileChainPoint{Number: 2, ID: v.ids[2]}}
	local := nilewire.TransportHello{
		From:      nilewire.HelloEndpoint{IPv4: "192.0.2.1", Port: 42, NodeID: [64]byte{1}},
		NetworkID: config.NileP2PVersion, Version: version, Timestamp: 13,
	}
	peer := local
	peer.From.IPv4, peer.From.NodeID = "192.0.2.2", [64]byte{2}
	raw, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, peer)
	if err != nil {
		t.Fatal(err)
	}
	id := func(n int) *core.HelloMessage_BlockId {
		return &core.HelloMessage_BlockId{Hash: v.ids[n][:], Number: int64(n)}
	}
	app := p75Encode(t, 0x20, &core.HelloMessage{
		Version: config.NileP2PVersion, GenesisBlockId: id(0), SolidBlockId: id(2), HeadBlockId: id(4),
		From: &core.Endpoint{Address: []byte(peer.From.IPv4), Port: 42, NodeId: peer.From.NodeID[:]},
	})
	inv := &core.ChainInventory{}
	for n := 2; n <= 4; n++ {
		inv.Ids = append(inv.Ids, &core.ChainInventory_BlockId{Hash: v.ids[n][:], Number: int64(n)})
	}
	in := p75Frame(nil, raw, false)
	in = p75Frame(in, app, version == 1)
	in = p75Frame(in, p75Encode(t, 0x09, inv), version == 1)
	for _, msg := range queue(f.body[3], f.body[4]) {
		in = p75Frame(in, msg, version == 1)
	}
	f.m = &p75Memory{input: bytes.NewReader(in)}
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Bind(src, f.m, cfg, local, peer.From.NodeID[:], func(h nilewire.TransportHello) (bool, error) {
		return h.From.NodeID == peer.From.NodeID, nil
	}, until); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ExchangeHello(src); err != nil {
		t.Fatal(err)
	}
	if err := owner.WriteApplicationHelloUntil(src, s, v, NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}, until); err != nil {
		t.Fatal(err)
	}
	if stage == "peer_hello" {
		return f
	}
	if r, err := owner.ReadPeerApplicationHelloUntil(src, until); err != nil || r.Summary == nil {
		t.Fatalf("application HELLO: %+v %v", r, err)
	}
	if stage == "summary" {
		return f
	}
	if err := owner.WriteInitialSummaryUntil(src, until); err != nil {
		t.Fatal(err)
	}
	if stage == "inventory" {
		return f
	}
	if r, err := owner.ReadInitialInventoryUntil(src, until); err != nil || !r.Ready {
		t.Fatalf("inventory: %+v %v", r, err)
	}
	if stage == "plan" {
		return f
	}
	if r, err := owner.WriteInitialFetchUntil(src, NileFetchLimits{MaxBlocks: 2}, until); err != nil || r.Requested != 2 {
		t.Fatalf("first request: %+v %v", r, err)
	}
	return f
}

func p76Read(t *testing.T, owner *NileStaticTransport, src NileSyncSource, until time.Time, count int, ready bool) {
	t.Helper()
	r, err := owner.ReadInitialBlockUntil(src, until)
	if err != nil || r.Received != count || r.Ready != ready {
		t.Fatalf("dedicated read: %+v %v", r, err)
	}
}

type p76Ownership struct {
	hasPending, hasSent, sameAttemptBatch bool
	received, reachablePayloadBytes       int
}

func p76Inspect(owner *NileStaticTransport, s *NileInitialSync, source NileSyncSource) p76Ownership {
	o := owner.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	r := p76Ownership{
		hasPending: o.pendingPeerHello != nil || o.pendingSummary != nil || o.pendingInventory != nil || o.pendingFirstFetch != nil,
		hasSent:    o.sentFetch != nil,
	}
	if p := o.sentFetch; p != nil {
		r.sameAttemptBatch = o.source == source && p.inventory.source == source && p.inventory.exchange.initial == s &&
			s.active == p.inventory.exchange.attempt && s.active.fetch == p.batch
		r.received = p.batch.received
		for _, b := range p.batch.slots {
			r.reachablePayloadBytes += len(b.Payload)
		}
	}
	return r
}

func p76NoOwnedProgress(t *testing.T, owner *NileStaticTransport, s *NileInitialSync, f p75Flow) {
	t.Helper()
	// Diagnostic only: no Stop/Read/Bind before checking. The fixture's
	// attempt clock has not expired, so FetchProgress cannot hide a leak.
	o := p76Inspect(owner, s, f.src)
	p, err := s.FetchProgress(f.src)
	t.Logf("stage=%v source=%+v retained=%+v progress=%+v err=%v", owner.Snapshot().Stage, f.src, o, p, err)
	if owner.Snapshot().Stage != nilewire.OutboundStopped || o != (p76Ownership{}) ||
		p != (NileFetchProgress{}) || !p75SyncReason(err, NileSyncNoRequest) {
		t.Fatal("terminal delegate did not immediately retire its owned sync attempt")
	}
}

// Compare the real short-write path and the explicit StopLocally contract.
func TestNileStaticTerminalCleanupPongShortWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int32
		stop    bool
	}{{"v0_short_write", 0, false}, {"v1_short_write", 1, false}, {"explicit_stop_control", 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			s := NewNileInitialSync(func() time.Time { return base })
			owner := NewNileStaticTransport()
			alias := *owner
			src := NileSyncSource{Peer: "A", Connection: 101}
			f := p76Start(t, owner, s, src, tc.version, until, "fetch", func(b3, b4 []byte) [][]byte {
				return [][]byte{b3, {0xff, 0x08, 1}, b4}
			})
			p76Read(t, owner, src, until, 1, false)
			prior := p76Inspect(owner, s, src)
			if !prior.hasSent || !prior.sameAttemptBatch || prior.received != 1 ||
				prior.reachablePayloadBytes != len(f.body[3])-1 {
				t.Fatalf("partial dedicated roots: %+v", prior)
			}
			writes := f.m.writes
			ping, err := alias.ReadInitialBlockUntil(src, until)
			if err != nil || ping.KeepAlive.Kind != nilewire.TransportPing || ping.Received != 0 || f.m.writes != writes {
				t.Fatalf("validated ping generated I/O or progress: %+v %v", ping, err)
			}
			offset, reads, sets := f.m.out.Len(), f.m.reads, f.m.sets
			terminal := io.ErrShortWrite
			if tc.stop {
				terminal = nilewire.ErrOutboundStoppedLocally
				err = alias.StopLocally(src)
			} else {
				f.m.shortAt = f.m.writes + 2
				err = alias.WritePongUntil(src, until)
			}
			wire := f.m.out.Bytes()[offset:]
			if err != terminal || f.m.reads != reads ||
				(tc.stop && (f.m.writes != writes || f.m.sets != sets || len(wire) != 0)) ||
				(!tc.stop && (f.m.writes != writes+2 || f.m.sets != sets+1 || len(wire) != 2 || int(wire[0]) <= len(wire)-1)) {
				t.Fatalf("termination cause or I/O: %v bytes=%x reads=%d writes=%d sets=%d",
					err, wire, f.m.reads-reads, f.m.writes-writes, f.m.sets-sets)
			}
			t.Logf("v%d %s first_cause=%v bytes=%x writes=%d owned_before=%+v", tc.version, tc.name, err, wire, f.m.writes-writes, prior)
			p76NoOwnedProgress(t, owner, s, f)
			w, r, d := f.m.writes, f.m.reads, f.m.sets
			if err := owner.WritePongUntil(src, until); err != terminal ||
				w != f.m.writes || r != f.m.reads || d != f.m.sets {
				t.Fatalf("retry lost cause or attempted I/O: %v", err)
			}

			next := NileSyncSource{Peer: "B", Connection: 102}
			fresh := p76Start(t, owner, s, next, tc.version, until, "fetch", func(b3, b4 []byte) [][]byte {
				return [][]byte{b3, b4}
			})
			before := fresh.m.writes
			if err := alias.WritePongUntil(src, until); err != ErrNileStaticTransportWrongSource || fresh.m.writes != before {
				t.Fatalf("old delegate affected fresh generation: %v", err)
			}
			p76Read(t, owner, next, until, 1, false)
			p76Read(t, owner, next, until, 2, true)
			if _, err := s.TakeFetchedBlocks(next); err != nil {
				t.Fatalf("replacement lost batch: %v", err)
			}
		})
	}
}

func TestNileStaticTerminalCleanupDelegatedReadWrite(t *testing.T) {
	for _, tc := range []struct {
		name, stage string
		version     int32
		want        error
	}{
		{"raw_read_eof_partial", "fetch", 0, io.EOF},
		{"validated_read_bad_ping_partial", "fetch", 1, nilewire.ErrTransportKeepAliveTimestamp},
		{"upper_write_expired_peer_hello", "peer_hello", 0, os.ErrDeadlineExceeded},
		{"upper_write_expired_summary", "summary", 1, os.ErrDeadlineExceeded},
		{"upper_write_expired_inventory", "inventory", 1, os.ErrDeadlineExceeded},
		{"ping_expired_plan", "plan", 0, os.ErrDeadlineExceeded},
		{"raw_read_eof_ready", "fetch", 1, io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			s := NewNileInitialSync(func() time.Time { return base })
			owner := NewNileStaticTransport()
			src := NileSyncSource{Peer: "A", Connection: 101}
			f := p76Start(t, owner, s, src, tc.version, until, tc.stage, func(b3, b4 []byte) [][]byte {
				switch tc.name {
				case "validated_read_bad_ping_partial":
					return [][]byte{b3, {0xff, 0x08, 0}, b4}
				case "raw_read_eof_ready":
					return [][]byte{b3, b4}
				default:
					return [][]byte{b3}
				}
			})
			if tc.stage == "fetch" {
				p76Read(t, owner, src, until, 1, false)
				if tc.name == "raw_read_eof_ready" {
					p76Read(t, owner, src, until, 2, true)
				}
			}
			if p := p76Inspect(owner, s, src); !p.hasPending && !p.sameAttemptBatch {
				t.Fatalf("fixture did not open an owned stage: %+v", p)
			}
			offset, w, r, sets := f.m.out.Len(), f.m.writes, f.m.reads, f.m.sets
			var err error
			switch tc.name {
			case "raw_read_eof_partial", "raw_read_eof_ready":
				var m nilewire.ClassifiedMessage
				m, err = owner.ReadClassifiedUntil(src, until)
				if m.UpperPayload != nil || m.Control != nil {
					t.Fatalf("EOF published a frame: %+v", m)
				}
			case "validated_read_bad_ping_partial":
				var m nilewire.ValidatedClassifiedMessage
				m, err = owner.ReadValidatedClassifiedUntil(src, until)
				if m.UpperPayload != nil || m.KeepAlive != nil || m.UnverifiedControl != nil {
					t.Fatalf("invalid ping published a frame: %+v", m)
				}
			case "ping_expired_plan":
				err = owner.WritePingUntil(src, base.Add(-time.Second))
			default:
				err = owner.WriteUpperPayloadUntil(src, []byte{0x22, 0xc0}, base.Add(-time.Second))
			}
			if !errors.Is(err, tc.want) || f.m.writes != w || f.m.out.Len() != offset ||
				(tc.want == os.ErrDeadlineExceeded && (f.m.reads != r || f.m.sets != sets)) {
				t.Fatalf("delegate error or I/O: %v want=%v bytes=%x", err, tc.want, f.m.out.Bytes()[offset:])
			}
			t.Logf("delegate cause=%v reads=%d writes=%d sets=%d", err, f.m.reads-r, f.m.writes-w, f.m.sets-sets)
			p76NoOwnedProgress(t, owner, s, f)
			if b, err := s.TakeFetchedBlocks(src); b != nil || err == nil {
				t.Fatal("aborted or unhanded batch still claimable")
			}
		})
	}
}

func TestNileStaticTerminalCleanupPreservesLiveOrIndependentWork(t *testing.T) {
	for _, name := range []string{"nonterminal_rejections_then_pong", "independent_ready", "handed_receipt"} {
		t.Run(name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			s := NewNileInitialSync(func() time.Time { return base })
			owner := NewNileStaticTransport()
			src := NileSyncSource{Peer: "A", Connection: 101}
			f := p76Start(t, owner, s, src, 1, until, "fetch", func(b3, b4 []byte) [][]byte {
				return [][]byte{b3, b4}
			})
			p76Read(t, owner, src, until, 1, false)
			if name == "nonterminal_rejections_then_pong" {
				before := p76Inspect(owner, s, src)
				r, w, d := f.m.reads, f.m.writes, f.m.sets
				foreign := NileSyncSource{Peer: "B", Connection: 101}
				if err := owner.WritePongUntil(foreign, until); err != ErrNileStaticTransportWrongSource {
					t.Fatalf("wrong source: %v", err)
				}
				if err := owner.WritePongUntil(src, time.Time{}); err != nilewire.ErrOutboundWriteDeadlineRequired {
					t.Fatalf("missing write deadline: %v", err)
				}
				if _, err := owner.ReadValidatedClassifiedUntil(src, time.Time{}); err != nilewire.ErrOutboundReadDeadlineRequired {
					t.Fatalf("missing read deadline: %v", err)
				}
				if f.m.reads != r || f.m.writes != w || f.m.sets != d || p76Inspect(owner, s, src) != before {
					t.Fatal("nonterminal local error cleared progress or did I/O")
				}
				if err := owner.WritePongUntil(src, until); err != nil || f.m.writes != w+2 ||
					owner.Snapshot().Stage != nilewire.OutboundPayloads || p76Inspect(owner, s, src) != before {
					t.Fatalf("successful pong: %v", err)
				}
				p76Read(t, owner, src, until, 2, true)
				t.Log("missing deadlines and incorrect source did no I/O; successful Pong preserved the partial batch")
				return
			}

			var receipt NileFetchReceipt
			if name == "independent_ready" {
				// Deliberately advance via the independent API for the
				// negative ownership comparison, not the dedicated result.
				if err := s.ReceiveBlock(src, f.body[4]); err != nil {
					t.Fatal(err)
				}
			} else {
				p76Read(t, owner, src, until, 2, true)
				b, err := s.TakeFetchedBlocks(src)
				if err != nil || b == nil || b.Receipt == (NileFetchReceipt{}) {
					t.Fatalf("handed receipt: %+v %v", b, err)
				}
				receipt = b.Receipt
			}
			w, r, d := f.m.writes, f.m.reads, f.m.sets
			if err := owner.WritePingUntil(src, base.Add(-time.Second)); !errors.Is(err, os.ErrDeadlineExceeded) ||
				f.m.writes != w || f.m.reads != r || f.m.sets != d || owner.Snapshot().Stage != nilewire.OutboundStopped ||
				p76Inspect(owner, s, src) != (p76Ownership{}) {
				t.Fatalf("terminal cleanup: %v", err)
			}
			if name == "independent_ready" {
				b, err := s.TakeFetchedBlocks(src)
				if err != nil || b == nil || len(b.Blocks) != 2 || !bytes.Equal(b.Blocks[1].Payload, f.body[4][1:]) {
					t.Fatalf("independent progress was deleted: %+v %v", b, err)
				}
			} else {
				s.mu.Lock()
				same := s.active != nil && s.active.phase == nileSyncAwaitingConsumer && s.active.series.pending == receipt.ticket
				s.mu.Unlock()
				if !same {
					t.Fatal("terminal delegate deleted the already handed receipt")
				}
			}
			t.Logf("%s survived terminal delegate unchanged; owner association retired", name)
		})
	}
}
