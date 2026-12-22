package p2p_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Redchar1992/go-tron/internal/p2p"
)

const localHelloStartMillis int64 = 1700000000123

// This view has separate body availability from the canonical ID index.
// Dropping a body leaves the index intact, as can happen with a partial store.
type localHelloViewFixture struct {
	*nileAdmissionView
	bodies      map[int64]bool
	rangeErr    error
	afterRange  func()
	beforeCheck func()
}

func newLocalHelloView(ids [4][32]byte, lowest, solid, head int64) *localHelloViewFixture {
	v := &localHelloViewFixture{nileAdmissionView: nileFixtureView(ids, lowest, solid, head), bodies: make(map[int64]bool)}
	for n := lowest; n <= head; n++ {
		v.bodies[n] = true
	}
	return v
}

func (v *localHelloViewFixture) HasRetainedBlocks(revision uint64, low, high int64) (bool, error) {
	v.reads = append(v.reads, fmt.Sprintf("bodies:%d-%d@%d", low, high, revision))
	if revision != v.current {
		return false, p2p.ErrNileViewStale
	}
	if v.rangeErr != nil {
		return false, v.rangeErr
	}
	present := true
	for n := low; n <= high; n++ {
		present = present && v.bodies[n]
	}
	if v.afterRange != nil {
		v.afterRange()
	}
	return present, nil
}

func (v *localHelloViewFixture) CheckRevision(revision uint64) error {
	if v.beforeCheck != nil {
		v.beforeCheck()
	}
	return v.nileAdmissionView.CheckRevision(revision)
}

func localHelloFixtureEndpoint() p2p.NileHelloEndpoint {
	return p2p.NileHelloEndpoint{IPv4: "192.0.2.15", IPv6: "2001:db8::15", Port: 18888, NodeID: []byte("fixture-node")}
}

func takeFixtureLocalHello(t *testing.T, f *nileInitialFixture, v *localHelloViewFixture, endpoint p2p.NileHelloEndpoint) *p2p.NileLocalHello {
	t.Helper()
	if err := f.sync.PrepareLocalHello(f.source, v, endpoint, localHelloStartMillis, f.policy); err != nil {
		t.Fatal(err)
	}
	out, err := f.sync.TakeLocalHello(f.source)
	if err != nil || out == nil || out.Source != f.source || out.ViewRevision != v.local.Revision ||
		!out.Deadline.Equal(f.now.Add(f.policy.Timeout)) {
		t.Fatalf("local HELLO handoff=%+v, err=%v", out, err)
	}
	return out
}

// Read the individual fields without using core.HelloMessage, InspectNileHello
// or the encoder. Pinned Java's Discover.proto and Tron.proto give the field
// numbers and wire types. Unexpected fields or duplicates fail this check.
type helloWireFields struct {
	num map[protowire.Number]uint64
	raw map[protowire.Number][]byte
}

func readHelloWire(t *testing.T, b []byte) helloWireFields {
	t.Helper()
	fields := helloWireFields{num: make(map[protowire.Number]uint64), raw: make(map[protowire.Number][]byte)}
	seen := make(map[protowire.Number]bool)
	for len(b) > 0 {
		tag, kind, n := protowire.ConsumeTag(b)
		if n < 0 || seen[tag] {
			t.Fatalf("bad or repeated tag %d", tag)
		}
		seen[tag] = true
		b = b[n:]
		switch kind {
		case protowire.VarintType:
			value, used := protowire.ConsumeVarint(b)
			if used < 0 {
				t.Fatalf("bad varint at %d", tag)
			}
			fields.num[tag], b = value, b[used:]
		case protowire.BytesType:
			value, used := protowire.ConsumeBytes(b)
			if used < 0 {
				t.Fatalf("bad bytes at %d", tag)
			}
			fields.raw[tag], b = value, b[used:]
		default:
			t.Fatalf("unexpected kind %d at field %d", kind, tag)
		}
	}
	return fields
}

func requireLocalHelloWire(t *testing.T, message []byte, endpoint p2p.NileHelloEndpoint, ids [4][32]byte, lowest, solid, head int64) {
	t.Helper()
	if len(message) < 2 || message[0] != 0x20 {
		t.Fatalf("not a deframed P2P_HELLO: %x", message)
	}
	hello := readHelloWire(t, message[1:])
	wantNums := map[protowire.Number]uint64{2: 201910292, 3: uint64(localHelloStartMillis)}
	if lowest > 0 {
		wantNums[9], wantNums[10] = 1, uint64(lowest)
	}
	if !maps.Equal(hello.num, wantNums) || len(hello.raw) != 4 {
		t.Fatalf("unexpected local HELLO numbers or bytes: %+v", hello)
	}
	from := readHelloWire(t, hello.raw[1])
	wantFrom := make(map[protowire.Number][]byte)
	if endpoint.IPv4 != "" {
		wantFrom[1] = []byte(endpoint.IPv4)
	}
	if len(endpoint.NodeID) != 0 {
		wantFrom[3] = endpoint.NodeID
	}
	if endpoint.IPv6 != "" {
		wantFrom[4] = []byte(endpoint.IPv6)
	}
	if !maps.Equal(from.num, map[protowire.Number]uint64{2: uint64(endpoint.Port)}) ||
		!maps.EqualFunc(from.raw, wantFrom, bytes.Equal) {
		t.Fatalf("wrong Endpoint (IP is text bytes): %+v want %+v", from, wantFrom)
	}
	for tag, height := range map[protowire.Number]int64{4: 0, 5: solid, 6: head} {
		block := readHelloWire(t, hello.raw[tag])
		wantHeight := make(map[protowire.Number]uint64)
		if height != 0 {
			wantHeight[2] = uint64(height)
		}
		if len(block.raw) != 1 || !bytes.Equal(block.raw[1], ids[height][:]) || !maps.Equal(block.num, wantHeight) {
			t.Fatalf("field %d different from fixture block %d/%x: %+v", tag, height, ids[height], block)
		}
	}
	t.Logf("wire=%x endpoint=%+v genesis=%x solid=%d/%x head=%d/%x lowest=%d ordinary-unsigned", message,
		endpoint, ids[0], solid, ids[solid], head, ids[head], lowest)
}

func TestNileLocalHelloWireUsesRetainedCanonicalView(t *testing.T) {
	for _, tc := range []struct {
		name                string
		lowest, solid, head int64
		boundaries          []string
		adjust              func(*p2p.NileHelloEndpoint)
	}{
		{"genesis_only", 0, 0, 0, []string{"canonical:0@41"}, func(e *p2p.NileHelloEndpoint) {
			e.IPv6, e.NodeID = "", nil
		}},
		{"canonical_tail_not_solid", 0, 1, 2, []string{"canonical:0@41", "canonical:1@41", "canonical:2@41"}, nil},
		{"pruned", 2, 2, 3, []string{"canonical:2@41", "canonical:3@41"}, nil},
		{"pruned_from_one", 1, 1, 2, []string{"canonical:1@41", "canonical:2@41"}, func(e *p2p.NileHelloEndpoint) {
			e.IPv4 = ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			view := newLocalHelloView(f.ids, tc.lowest, tc.solid, tc.head)
			before, index, bodies := view.local, maps.Clone(view.history), maps.Clone(view.bodies)
			endpoint := localHelloFixtureEndpoint()
			if tc.adjust != nil {
				tc.adjust(&endpoint)
			}
			out := takeFixtureLocalHello(t, f, view, endpoint)
			requireLocalHelloWire(t, out.Message, endpoint, f.ids, tc.lowest, tc.solid, tc.head)
			wantReads := append([]string{"snapshot"}, tc.boundaries...)
			wantReads = append(wantReads, fmt.Sprintf("bodies:%d-%d@41", tc.lowest, tc.head), "revision:41", "revision:41")
			if !slices.Equal(view.reads, wantReads) || before != view.local ||
				!maps.Equal(index, view.history) || !maps.Equal(bodies, view.bodies) {
				t.Fatalf("incorrect reads or chain write: reads=%v want=%v", view.reads, wantReads)
			}
			t.Logf("source=%+v same-revision reads=%v before=%s after=%s body/index-unchanged",
				out.Source, view.reads, nileViewSummary(before), nileViewSummary(view.local))
		})
	}
}

func requireNoLocalHelloOrSummary(t *testing.T, f *nileInitialFixture) {
	t.Helper()
	if out, err := f.sync.TakeLocalHello(f.source); out != nil || err == nil {
		t.Fatalf("unavailable HELLO escaped: %+v, %v", out, err)
	}
	if out, err := f.sync.ReceivePeerHello(f.source, f.hello); out != nil || err == nil {
		t.Fatalf("paired summary escaped on invalid exchange: %+v, %v", out, err)
	}
}

func TestNileLocalHelloRejectsUntrustedHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*localHelloViewFixture)
		want p2p.NileAdmissionReason
		next p2p.NileAdmissionAction
	}{
		{"no_trusted_head", func(v *localHelloViewFixture) { v.local.Head.ID = [32]byte{} },
			p2p.NileInvalidLocalView, p2p.NileInspectLocalView},
		{"wrong_genesis", func(v *localHelloViewFixture) { v.local.GenesisID[31] ^= 1 },
			p2p.NileInvalidLocalView, p2p.NileInspectLocalView},
		{"same_height_conflicting_IDs", func(v *localHelloViewFixture) {
			v.local.Head = v.local.Solid
			v.local.Head.ID[31] ^= 1
		}, p2p.NileInvalidLocalView, p2p.NileInspectLocalView},
		{"missing_index_boundary", func(v *localHelloViewFixture) { delete(v.history, 0) },
			p2p.NileMissingHistory, p2p.NileInspectLocalView},
		{"index_head_disagrees", func(v *localHelloViewFixture) {
			id := v.local.Head.ID
			id[31] ^= 1
			v.history[3] = id
		}, p2p.NileInvalidLocalView, p2p.NileInspectLocalView},
		{"interior_body_missing_with_complete_index", func(v *localHelloViewFixture) { delete(v.bodies, 2) },
			p2p.NileMissingHistory, p2p.NileInspectLocalView},
		{"retained_range_read_error", func(v *localHelloViewFixture) { v.rangeErr = errors.New("fixture range unavailable") },
			p2p.NileLocalReadFailed, p2p.NileInspectLocalView},
		{"view_changes_during_range_check", func(v *localHelloViewFixture) {
			v.afterRange = func() { v.current++ }
		}, p2p.NileStaleLocalView, p2p.NileRefreshLocalView},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			view := newLocalHelloView(f.ids, 0, 1, 3)
			tc.edit(view)
			before, bodies := view.local, maps.Clone(view.bodies)
			err := f.sync.PrepareLocalHello(f.source, view, localHelloFixtureEndpoint(), localHelloStartMillis, f.policy)
			wantNileViewError(t, err, tc.want, tc.next)
			requireNoLocalHelloOrSummary(t, f)
			if before != view.local || !maps.Equal(bodies, view.bodies) {
				t.Fatal("rejection changed local data")
			}
			t.Logf("reads=%v snapshot=%s current=%d", view.reads, nileViewSummary(view.local), view.current)
		})
	}
}

func TestNileLocalHelloRequiresLocalEndpointAndTime(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*p2p.NileHelloEndpoint, *int64)
		want p2p.NileSyncReason
	}{
		{"missing_ip", func(e *p2p.NileHelloEndpoint, _ *int64) { e.IPv4, e.IPv6 = "", "" }, p2p.NileSyncInvalidEndpoint},
		{"DNS_name", func(e *p2p.NileHelloEndpoint, _ *int64) { e.IPv4 = "fixture.invalid" }, p2p.NileSyncInvalidEndpoint},
		{"wrong_family", func(e *p2p.NileHelloEndpoint, _ *int64) { e.IPv6 = e.IPv4 }, p2p.NileSyncInvalidEndpoint},
		{"mapped_IPv4", func(e *p2p.NileHelloEndpoint, _ *int64) { e.IPv6 = "::ffff:192.0.2.15" }, p2p.NileSyncInvalidEndpoint},
		{"zoned_IPv6", func(e *p2p.NileHelloEndpoint, _ *int64) { e.IPv6 = "2001:db8::15%fixture" }, p2p.NileSyncInvalidEndpoint},
		{"unspecified_IPv4", func(e *p2p.NileHelloEndpoint, _ *int64) { e.IPv4 = "0.0.0.0" }, p2p.NileSyncInvalidEndpoint},
		{"zero_port", func(e *p2p.NileHelloEndpoint, _ *int64) { e.Port = 0 }, p2p.NileSyncInvalidEndpoint},
		{"large_port", func(e *p2p.NileHelloEndpoint, _ *int64) { e.Port = 65536 }, p2p.NileSyncInvalidEndpoint},
		{"large_fixture_node_ID", func(e *p2p.NileHelloEndpoint, _ *int64) { e.NodeID = make([]byte, 65) }, p2p.NileSyncInvalidEndpoint},
		{"invalid_local_timestamp", func(_ *p2p.NileHelloEndpoint, ms *int64) { *ms = 0 }, p2p.NileSyncInvalidPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			view := newLocalHelloView(f.ids, 0, 1, 2)
			endpoint, ms := localHelloFixtureEndpoint(), localHelloStartMillis
			tc.edit(&endpoint, &ms)
			err := f.sync.PrepareLocalHello(f.source, view, endpoint, ms, f.policy)
			wantNileSyncError(t, err, tc.want, p2p.NileInspectLocalView)
			requireNoLocalHelloOrSummary(t, f)
			if len(view.reads) != 0 {
				t.Fatalf("invalid inputs prompted chain reads: %v", view.reads)
			}
		})
	}
}
