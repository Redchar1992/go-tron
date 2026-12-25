package p2p

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type p75Memory struct {
	input         *bytes.Reader
	out           bytes.Buffer
	deadline      time.Time
	reads, writes int
	sets, shortAt int
}

func (m *p75Memory) Read(b []byte) (int, error) {
	m.reads++
	if m.deadline.IsZero() {
		return 0, errors.New("unbounded fixture read")
	}
	return m.input.Read(b)
}

func (m *p75Memory) Write(b []byte) (int, error) {
	m.writes++
	if m.deadline.IsZero() {
		return 0, errors.New("unbounded fixture write")
	}
	if m.writes == m.shortAt {
		return m.out.Write(b[:1])
	}
	return m.out.Write(b)
}

func (m *p75Memory) SetDeadline(at time.Time) error {
	m.sets++
	m.deadline = at
	return nil
}

type p75View struct {
	state NileChainSnapshot
	ids   [5][32]byte
}

func (v *p75View) Snapshot() (NileChainSnapshot, error) { return v.state, nil }

func (v *p75View) CheckRevision(rev uint64) error {
	if rev != v.state.Revision {
		return ErrNileViewStale
	}
	return nil
}

func (v *p75View) CanonicalID(rev uint64, height int64) ([32]byte, bool, error) {
	if err := v.CheckRevision(rev); err != nil {
		return [32]byte{}, false, err
	}
	if height < 0 || height > v.state.Head.Number {
		return [32]byte{}, false, nil
	}
	return v.ids[height], true, nil
}

func (v *p75View) HasRetainedBlocks(rev uint64, low, high int64) (bool, error) {
	return low >= 0 && high <= v.state.Head.Number, v.CheckRevision(rev)
}

func p75Encode(t *testing.T, tag byte, m proto.Message) []byte {
	t.Helper()
	p, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte{tag}, p...)
}

func p75Frame(out, payload []byte, envelope bool) []byte {
	if envelope {
		payload = protowire.AppendBytes([]byte{0x12}, payload) // v1 raw mode
	}
	return append(binary.AppendUvarint(out, uint64(len(payload))), payload...)
}

type p75Flow struct {
	m    *p75Memory
	src  NileSyncSource
	view *p75View
	body [5][]byte
}

func p75Start(t *testing.T, owner *NileStaticTransport, initial *NileInitialSync, source NileSyncSource, version int32, budget int, until time.Time) p75Flow {
	t.Helper()
	f := p75Flow{src: source, view: &p75View{}}
	v := f.view
	genesis, err := hex.DecodeString(config.NileGenesisID)
	if err != nil {
		t.Fatal(err)
	}
	v.ids[0] = [32]byte(genesis)
	for h := 1; h <= 4; h++ {
		// Unsigned, synthetic, contiguous chain; no block execution.
		b := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
			Number: int64(h), ParentHash: v.ids[h-1][:], TxTrieRoot: make([]byte, 32),
		}}}
		id, err := block.ID(b)
		if err != nil {
			t.Fatal(err)
		}
		v.ids[h] = [32]byte(id)
		f.body[h] = p75Encode(t, 0x02, b)
	}
	v.state = NileChainSnapshot{Revision: 41, GenesisID: v.ids[0],
		Solid: NileChainPoint{Number: 1, ID: v.ids[1]}, Head: NileChainPoint{Number: 2, ID: v.ids[2]}}
	local := nilewire.TransportHello{From: nilewire.HelloEndpoint{IPv4: "192.0.2.1", Port: 42, NodeID: [64]byte{1}},
		NetworkID: config.NileP2PVersion, Version: version, Timestamp: 13}
	peer := local
	peer.From.IPv4, peer.From.NodeID = "192.0.2.2", [64]byte{2}
	raw, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, peer)
	if err != nil {
		t.Fatal(err)
	}
	id := func(h int) *core.HelloMessage_BlockId {
		return &core.HelloMessage_BlockId{Hash: v.ids[h][:], Number: int64(h)}
	}
	app := p75Encode(t, 0x20, &core.HelloMessage{
		Version: config.NileP2PVersion, GenesisBlockId: id(0), SolidBlockId: id(2), HeadBlockId: id(4),
		From: &core.Endpoint{Address: []byte(peer.From.IPv4), Port: 42, NodeId: peer.From.NodeID[:]},
	})
	inventory := &core.ChainInventory{}
	for h := 2; h <= 4; h++ {
		inventory.Ids = append(inventory.Ids, &core.ChainInventory_BlockId{Hash: v.ids[h][:], Number: int64(h)})
	}
	input := p75Frame(nil, raw, false)
	for _, p := range [][]byte{app, p75Encode(t, 0x09, inventory), f.body[3], f.body[4]} {
		input = p75Frame(input, p, version == 1)
	}
	f.m = &p75Memory{input: bytes.NewReader(input)}
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Bind(source, f.m, cfg, local, peer.From.NodeID[:], func(h nilewire.TransportHello) (bool, error) {
		return h.From.NodeID == peer.From.NodeID, nil
	}, until); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ExchangeHello(source); err != nil {
		t.Fatal(err)
	}
	if err := owner.WriteApplicationHelloUntil(source, initial, v, NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}, until); err != nil {
		t.Fatal(err)
	}
	if r, err := owner.ReadPeerApplicationHelloUntil(source, until); err != nil || r.Summary == nil {
		t.Fatalf("app exchange: %+v %v", r, err)
	}
	if err := owner.WriteInitialSummaryUntil(source, until); err != nil {
		t.Fatal(err)
	}
	if r, err := owner.ReadInitialInventoryUntil(source, until); err != nil || !r.Ready {
		t.Fatalf("inventory: %+v %v", r, err)
	}
	if w, err := owner.WriteInitialFetchUntil(source, NileFetchLimits{MaxBlocks: budget}, until); err != nil || w.Requested != budget {
		t.Fatalf("fetch: %+v %v", w, err)
	}
	return f
}

func p75ReadTake(t *testing.T, owner *NileStaticTransport, initial *NileInitialSync, f p75Flow, until time.Time, first, count, ordinal int) (*NileFetchedBatch, int) {
	t.Helper()
	for i := 1; i <= count; i++ {
		r, err := owner.ReadInitialBlockUntil(f.src, until)
		if err != nil || r.Received != i || r.Ready != (i == count) || r.BatchNumber != ordinal {
			t.Fatalf("read %d: %+v %v", i, r, err)
		}
	}
	got, err := initial.TakeFetchedBlocks(f.src)
	if err != nil || got == nil || got.Receipt == (NileFetchReceipt{}) || got.BatchNumber != ordinal || len(got.Blocks) != count {
		t.Fatalf("handoff: %+v %v", got, err)
	}
	var size int
	for i, b := range got.Blocks {
		height := first + i
		if b.Number != int64(height) || b.ID != f.view.ids[height] || !bytes.Equal(b.Payload, f.body[height][1:]) {
			t.Fatalf("handoff block %d was reordered or altered", height)
		}
		size += len(b.Payload)
	}
	if b, err := initial.TakeFetchedBlocks(f.src); err == nil || b != nil {
		t.Fatal("second handoff unexpectedly succeeded")
	}
	return got, size
}

func p75ObservesRelease(t *testing.T, owner *NileStaticTransport, s *NileInitialSync, handedBytes int) {
	t.Helper()
	s.mu.Lock()
	p := owner.owner.sentFetch
	if p == nil || p.batch == nil || s.active != p.inventory.exchange.attempt || s.active.phase != nileSyncAwaitingConsumer || s.active.fetch != nil {
		s.mu.Unlock()
		t.Fatal("missing original receipt binding or core still owns the active batch")
	}
	slots := p.batch.slots
	retained := 0
	for _, slot := range slots {
		retained += len(slot.Payload)
	}
	nilSlots, capacity := slots == nil, cap(slots)
	s.mu.Unlock()
	t.Logf("handoff_bytes=%d holder_reachable_payload_bytes=%d slots_nil=%t slots_cap=%d path=owner.sentFetch.batch.slots", handedBytes, retained, nilSlots, capacity)
	if !nilSlots || capacity != 0 || retained != 0 {
		t.Fatalf("holder retains batch payload or backing storage after caller released handoff")
	}
}

func p75FetchOnWire(t *testing.T, version int32, bytesOnWire []byte, want [32]byte) {
	t.Helper()
	n, prefix := binary.Uvarint(bytesOnWire)
	if prefix <= 0 || n != uint64(len(bytesOnWire)-prefix) {
		t.Fatal("not exactly one fetch frame")
	}
	body, err := nilewire.DecodeTransportPayload(nilewire.AfterHandshake, version, version, bytesOnWire[prefix:])
	if err != nil || len(body) != 37 || body[0] != 0x07 || !bytes.Equal(body[1:5], []byte{0x08, 1, 0x12, 32}) ||
		!bytes.Equal(body[5:], want[:]) {
		t.Fatalf("not the expected Inventory.BLOCK full ID: %x %v", body, err)
	}
}

func TestNileStaticHandoffPayloadRelease(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int32
		count   int
	}{
		{"v0_one_then_suffix", 0, 1},
		{"v1_two_final", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Now()
			until := base.Add(time.Minute)
			initial := NewNileInitialSync(func() time.Time { return base })
			owner := NewNileStaticTransport()
			src := NileSyncSource{Peer: "A", Connection: 101}
			f := p75Start(t, owner, initial, src, tc.version, tc.count, until)
			s := f.m
			writes, before := s.writes, s.out.Len()
			handed, size := p75ReadTake(t, owner, initial, f, until, 3, tc.count, 1)
			receipt := handed.Receipt
			handed.Blocks[0].Number, handed.Blocks[0].ID = 999, [32]byte{}
			clear(handed.Blocks[0].Payload)
			handed = nil // the observation starts with no caller batch reference
			p75ObservesRelease(t, owner, initial, size)
			read, sets := s.reads, s.sets
			if r, err := owner.ReadInitialBlockUntil(src, until); r != (NileStaticBlockResult{}) || err != ErrNileStaticBlockNotPending {
				t.Fatalf("backpressure: %+v %v", r, err)
			}
			if r, err := owner.WriteNextFetchUntil(NileSyncSource{Peer: "A", Connection: 100}, receipt, until); r != (NileStaticFetchResult{}) || err != ErrNileStaticTransportWrongSource {
				t.Fatalf("wrong generation: %+v %v", r, err)
			}
			if _, err := owner.WriteNextFetchUntil(src, NileFetchReceipt{}, until); !p75SyncReason(err, NileFetchBadReceipt) {
				t.Fatalf("wrong ticket: %v", err)
			}
			if s.reads != read || s.writes != writes || s.out.Len() != before || s.sets != sets {
				t.Fatal("backpressure checks touched wire")
			}
			if tc.count == 2 {
				if _, err := owner.WriteNextFetchUntil(src, receipt, until); !p75SyncReason(err, NileFetchInventoryExhausted) || s.writes != writes {
					t.Fatalf("final batch invented another request: %v", err)
				}
				t.Logf("v%d final=%d idle_reads=0 idle_writes=0 continuation_bytes=0", tc.version, tc.count)
				return
			}
			if r, err := owner.WriteNextFetchUntil(src, receipt, until); err != nil || r.BatchNumber != 2 || r.Requested != 1 ||
				s.writes != writes+2 || s.reads != read {
				t.Fatalf("next fetch: %+v %v", r, err)
			}
			p75FetchOnWire(t, tc.version, s.out.Bytes()[before:], f.view.ids[4])
			if _, err := owner.WriteNextFetchUntil(src, receipt, until); err != ErrNileStaticContinuationNotPending || s.writes != writes+2 {
				t.Fatalf("repeat: %v", err)
			}
			last, size := p75ReadTake(t, owner, initial, f, until, 4, 1, 2)
			if last.Anchor.ID != f.view.ids[3] {
				t.Fatal("caller mutation changed next parent anchor")
			}
			last = nil
			p75ObservesRelease(t, owner, initial, size)
			t.Logf("v%d continuation_bytes=%d write_calls=2 idle_reads=0 idle_writes=0", tc.version, s.out.Len()-before)
		})
	}
}

func p75SyncReason(err error, reason NileSyncReason) bool {
	var syncErr *NileInitialSyncError
	return errors.As(err, &syncErr) && syncErr.Reason == reason
}

func TestNileStaticHandoffPayloadReleaseAcrossFailure(t *testing.T) {
	for _, action := range []string{"independent", "reject", "expired", "short_write"} {
		t.Run(action, func(t *testing.T) {
			now := time.Now()
			until := now.Add(time.Minute)
			initial := NewNileInitialSync(func() time.Time { return now })
			owner := NewNileStaticTransport()
			src := NileSyncSource{Peer: "A", Connection: 101}
			f := p75Start(t, owner, initial, src, 1, 1, until)
			handed, size := p75ReadTake(t, owner, initial, f, until, 3, 1, 1)
			receipt := handed.Receipt
			handed = nil
			p75ObservesRelease(t, owner, initial, size)
			before, reads := f.m.out.Len(), f.m.reads
			var want error
			switch action {
			case "independent":
				r, err := initial.ContinueFetch(src, receipt)
				if err != nil || r == nil || r.BatchNumber != 2 {
					t.Fatalf("standalone next: %+v %v", r, err)
				}
				want = ErrNileStaticContinuationNotPending
			case "reject":
				if err := initial.RejectFetchedBatch(src, receipt); err != nil {
					t.Fatal(err)
				}
				want = ErrNileStaticContinuationNotPending
			case "expired":
				now = now.Add(45 * time.Second)
				want = os.ErrDeadlineExceeded
			case "short_write":
				f.m.shortAt = f.m.writes + 2
				want = io.ErrShortWrite
			}
			if r, err := owner.WriteNextFetchUntil(src, receipt, until); r != (NileStaticFetchResult{}) || !errors.Is(err, want) {
				t.Fatalf("failed send: %+v %v, want %v", r, err, want)
			}
			delta := f.m.out.Len() - before
			wantDelta := 0
			if action == "short_write" {
				wantDelta = 2
			}
			if delta != wantDelta || f.m.reads != reads {
				t.Fatalf("failure I/O: bytes=%d reads=%d", delta, f.m.reads-reads)
			}
			if r, err := owner.WriteNextFetchUntil(src, receipt, until); r != (NileStaticFetchResult{}) || err == nil || f.m.out.Len()-before != delta {
				t.Fatalf("repeat unexpectedly opened a send: %+v %v", r, err)
			}
			if action == "independent" {
				if p, err := initial.FetchProgress(src); err != nil || p.Requested != 1 {
					t.Fatalf("standalone continuation was cancelled: %+v %v", p, err)
				}
			}
			if action == "short_write" {
				if _, err := owner.ReadInitialBlockUntil(src, until); err != io.ErrShortWrite {
					t.Fatalf("lost original wire cause: %v", err)
				}
			}
			owner.StopLocally(src)
			next := NileSyncSource{Peer: "B", Connection: 102}
			until = now.Add(time.Minute)
			fresh := p75Start(t, owner, initial, next, 0, 2, until)
			handoff, n := p75ReadTake(t, owner, initial, fresh, until, 3, 2, 1)
			if handoff == nil {
				t.Fatal("replacement lost handoff")
			}
			handoff = nil
			p75ObservesRelease(t, owner, initial, n)
			t.Logf("%s failed_write_bytes=%d replacement_generation=%d", action, delta, next.Connection)
		})
	}
}
