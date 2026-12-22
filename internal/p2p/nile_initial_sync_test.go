package p2p_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Redchar1992/go-tron/internal/p2p"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// A read-only test view with hooks for changes originating outside the exchange.
// Its embedded fixture records every snapshot, height/revision and revision check.
type nileInitialTestView struct {
	*nileAdmissionView
	makeID      func(int64) [32]byte
	afterRead   func(int64)
	beforeCheck func()
}

func (v *nileInitialTestView) CanonicalID(rev uint64, n int64) ([32]byte, bool, error) {
	id, found, err := v.nileAdmissionView.CanonicalID(rev, n)
	if err == nil && !found && v.makeID != nil {
		id, found = v.makeID(n), true
	}
	if v.afterRead != nil {
		v.afterRead(n)
	}
	return id, found, err
}

func (v *nileInitialTestView) CheckRevision(rev uint64) error {
	if v.beforeCheck != nil {
		v.beforeCheck()
	}
	return v.nileAdmissionView.CheckRevision(rev)
}

type nileInitialFixture struct {
	ids    [4][32]byte
	sync   *p2p.NileInitialSync
	view   *nileInitialTestView
	now    time.Time
	hello  []byte
	source p2p.NileSyncSource
	policy p2p.NileSyncPolicy
}

func newNileInitialFixture(t *testing.T) *nileInitialFixture {
	t.Helper()
	f := &nileInitialFixture{ids: nileFixtureIDs(t), now: time.Unix(1700000000, 0),
		hello: helloBytes(t, firstNileHello(t)), source: p2p.NileSyncSource{Peer: "fixture-A", Connection: 7},
		policy: p2p.NileSyncPolicy{MaxHeight: 3, Timeout: time.Second}}
	f.view = &nileInitialTestView{nileAdmissionView: nileFixtureView(f.ids, 0, 1, 2)}
	f.sync = p2p.NewNileInitialSync(func() time.Time { return f.now })
	return f
}

func (f *nileInitialFixture) begin(t *testing.T) *p2p.NileSummaryRequest {
	t.Helper()
	r, err := f.sync.Begin(f.source, f.hello, f.view, f.policy)
	if err != nil || r == nil || r.Source != f.source || r.ViewRevision != f.view.local.Revision {
		t.Fatalf("begin: %+v, %v", r, err)
	}
	return r
}

func (f *nileInitialFixture) reply(anchor, last int64) []byte {
	ids := make([]nileWirePoint, 0, last-anchor+1)
	for n := anchor; n <= last; n++ {
		ids = append(ids, nileWirePoint{number: n, hash: f.ids[n][:]})
	}
	return nileInventoryBytes(ids, 0)
}

type nileWirePoint struct {
	number int64
	hash   []byte
}

// Encode fixture replies independently of ChainInventory and the Go parser.
func nileInventoryBytes(ids []nileWirePoint, remain int64) []byte {
	msg := []byte{0x09}
	for _, id := range ids {
		value := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), id.hash)
		if id.number != 0 {
			value = protowire.AppendVarint(protowire.AppendTag(value, 2, protowire.VarintType), uint64(id.number))
		}
		msg = protowire.AppendBytes(protowire.AppendTag(msg, 1, protowire.BytesType), value)
	}
	if remain != 0 {
		msg = protowire.AppendVarint(protowire.AppendTag(msg, 2, protowire.VarintType), uint64(remain))
	}
	return msg
}

// Decode the known wire fields, not the implementation's generated Go struct.
// No peer/connection/revision metadata may appear in the outgoing payload.
func decodeNileSummary(t *testing.T, msg []byte) []p2p.NileChainPoint {
	t.Helper()
	if len(msg) < 2 || msg[0] != 0x08 {
		t.Fatalf("wrong summary message: %x", msg)
	}
	var ids []p2p.NileChainPoint
	for data := msg[1:]; len(data) > 0; {
		field, typ, size := protowire.ConsumeTag(data)
		if size < 0 {
			t.Fatal("invalid summary tag")
		}
		data = data[size:]
		if field == 2 && typ == protowire.VarintType {
			enum, n := protowire.ConsumeVarint(data)
			if n < 0 || enum != 0 {
				t.Fatal("summary type is not SYNC")
			}
			data = data[n:]
			continue
		}
		if field != 1 || typ != protowire.BytesType {
			t.Fatalf("unknown summary field %d/%d", field, typ)
		}
		entry, n := protowire.ConsumeBytes(data)
		if n < 0 || len(entry) < 34 || entry[0] != 0x0a || entry[1] != 32 {
			t.Fatalf("invalid summary ID: %x", entry)
		}
		data = data[n:]
		p := p2p.NileChainPoint{ID: [32]byte(entry[2:34])}
		if len(entry) > 34 {
			if entry[34] != 0x10 {
				t.Fatalf("unknown nested summary field: %x", entry[34:])
			}
			num, used := protowire.ConsumeVarint(entry[35:])
			if used < 0 || used != len(entry[35:]) {
				t.Fatal("invalid summary height field")
			}
			p.Number = int64(num)
		}
		ids = append(ids, p)
	}
	return ids
}

func wantNileSyncError(t *testing.T, err error, reason p2p.NileSyncReason, next p2p.NileAdmissionAction) {
	t.Helper()
	var e *p2p.NileInitialSyncError
	if !errors.As(err, &e) || e.Reason != reason || e.Next != next {
		t.Fatalf("wanted %s/%s, got %v", reason, next, err)
	}
	t.Logf("decision=%s next=%s detail=%v", e.Reason, e.Next, e)
}

func wantNileViewError(t *testing.T, err error, reason p2p.NileAdmissionReason, next p2p.NileAdmissionAction) {
	t.Helper()
	var e *p2p.NileAdmissionError
	if !errors.As(err, &e) || e.Reason != reason || e.Next != next {
		t.Fatalf("wanted %s/%s, got %v", reason, next, err)
	}
	t.Logf("decision=%s next=%s detail=%v", e.Reason, e.Next, e)
}

func TestNileInitialSyncMatchesAnchorAndBindsPlan(t *testing.T) {
	for _, anchor := range []int64{2, 1} {
		t.Run(map[int64]string{1: "solid", 2: "head"}[anchor], func(t *testing.T) {
			f := newNileInitialFixture(t)
			before, history := f.view.local, maps.Clone(f.view.history)
			req := f.begin(t)
			wantSummary := []p2p.NileChainPoint{{Number: 1, ID: f.ids[1]}, {Number: 2, ID: f.ids[2]}}
			summary := decodeNileSummary(t, req.Message)
			if !slices.Equal(summary, wantSummary) {
				t.Fatalf("summary = %+v, want %+v", summary, wantSummary)
			}
			if early, err := f.sync.TakePlan(f.source); early != nil || err == nil {
				t.Fatal("released a plan before a reply")
			}
			message := f.reply(anchor, 3)
			if err := f.sync.ReceiveInventory(f.source, message); err != nil {
				t.Fatal(err)
			}
			// A duplicate cannot replace/advance the validated list.
			wantNileSyncError(t, f.sync.ReceiveInventory(f.source, message), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			got, err := f.sync.TakePlan(f.source)
			var want []p2p.PeerBlock
			for n := anchor + 1; n <= 3; n++ {
				want = append(want, p2p.PeerBlock{Number: n, ID: hex.EncodeToString(f.ids[n][:])})
			}
			if err != nil || got == nil || got.Source != f.source || got.ViewRevision != before.Revision ||
				got.Anchor != (p2p.NileChainPoint{Number: anchor, ID: f.ids[anchor]}) ||
				!slices.Equal(got.IDs, want) || got.Remaining != 0 {
				t.Fatalf("plan = %+v, want IDs %+v, err %v", got, want, err)
			}
			if again, err := f.sync.TakePlan(f.source); again != nil || err == nil {
				t.Fatal("released the same list twice")
			}
			wantReads := []string{"snapshot", "revision:41", "canonical:1@41", "canonical:2@41",
				"revision:41", "revision:41", "revision:41"}
			if !slices.Equal(f.view.reads, wantReads) || before != f.view.local || !maps.Equal(history, f.view.history) {
				t.Fatalf("unexpected reads/state: got %v want %v, state unchanged=%v",
					f.view.reads, wantReads, before == f.view.local && maps.Equal(history, f.view.history))
			}
			t.Logf("request=%x source=%+v anchor=%d/%x fetch=%+v reads=%v before=%s after=%s index_unchanged=true",
				req.Message, got.Source, got.Anchor.Number, got.Anchor.ID, got.IDs, f.view.reads,
				nileViewSummary(before), nileViewSummary(f.view.local))
		})
	}
}

func TestNileInitialSyncRejectsBadInventory(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire func(f *nileInitialFixture) []byte
		want p2p.NileSyncReason
	}{
		{"wrong_type", func(f *nileInitialFixture) []byte { b := f.reply(2, 3); b[0] = 0x08; return b }, p2p.NileSyncBadInventory},
		{"truncated", func(f *nileInitialFixture) []byte { b := f.reply(2, 3); return b[:len(b)-1] }, p2p.NileSyncBadInventory},
		{"oversized", func(f *nileInitialFixture) []byte { return append(f.reply(2, 3), make([]byte, 96<<10)...) }, p2p.NileSyncBadInventory},
		{"empty_ids", func(f *nileInitialFixture) []byte { return nileInventoryBytes(nil, 1) }, p2p.NileSyncBadInventory},
		{"nearby_anchor", func(f *nileInitialFixture) []byte {
			id := f.ids[2]
			id[31] ^= 1
			return nileInventoryBytes([]nileWirePoint{{2, id[:]}, {3, f.ids[3][:]}}, 0)
		}, p2p.NileSyncBadAnchor},
		{"below_solid", func(f *nileInitialFixture) []byte { return f.reply(0, 3) }, p2p.NileSyncBadAnchor},
		{"above_local_head", func(f *nileInitialFixture) []byte { return f.reply(3, 3) }, p2p.NileSyncBadAnchor},
		{"height_skip", func(f *nileInitialFixture) []byte {
			return nileInventoryBytes([]nileWirePoint{{1, f.ids[1][:]}, {3, f.ids[3][:]}}, 0)
		}, p2p.NileSyncBadInventory},
		{"duplicate_height", func(f *nileInitialFixture) []byte {
			return nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {2, f.ids[2][:]}}, 0)
		}, p2p.NileSyncBadInventory},
		{"id_height_mismatch", func(f *nileInitialFixture) []byte {
			return nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {3, f.ids[2][:]}}, 0)
		}, p2p.NileSyncBadInventory},
		{"negative_height", func(f *nileInitialFixture) []byte {
			return nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {-1, f.ids[3][:]}}, 0)
		}, p2p.NileSyncBadInventory},
		{"short_id", func(f *nileInitialFixture) []byte {
			return nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {3, f.ids[3][:31]}}, 0)
		}, p2p.NileSyncBadInventory},
		{"negative_remaining", func(f *nileInitialFixture) []byte {
			return nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {3, f.ids[3][:]}}, -1)
		}, p2p.NileSyncBadInventory},
		{"short_batch_with_remaining", func(f *nileInitialFixture) []byte {
			return nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {3, f.ids[3][:]}}, 1)
		}, p2p.NileSyncBadInventory},
		{"height_over_local_ceiling", func(f *nileInitialFixture) []byte {
			id := syntheticNileID(4)
			return nileInventoryBytes([]nileWirePoint{{2, f.ids[2][:]}, {3, f.ids[3][:]}, {4, id[:]}}, 0)
		}, p2p.NileSyncHeightLimit},
		{"only_anchor", func(f *nileInitialFixture) []byte { return f.reply(2, 2) }, p2p.NileSyncNoProgress},
		{"not_ahead", func(f *nileInitialFixture) []byte { return f.reply(1, 2) }, p2p.NileSyncNoProgress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			before, history := f.view.local, maps.Clone(f.view.history)
			f.begin(t)
			wantNileSyncError(t, f.sync.ReceiveInventory(f.source, tc.wire(f)), tc.want, p2p.NileSelectAnotherPeer)
			if plan, err := f.sync.TakePlan(f.source); plan != nil || err == nil {
				t.Fatalf("rejection released a plan: %+v, %v", plan, err)
			}
			wantReads := []string{"snapshot", "revision:41", "canonical:1@41", "canonical:2@41", "revision:41", "revision:41"}
			if !slices.Equal(wantReads, f.view.reads) || before != f.view.local || !maps.Equal(history, f.view.history) {
				t.Fatalf("unexpected reads/state: %v", f.view.reads)
			}
			t.Logf("source=%+v reads=%v before=%s after=%s index_unchanged=true plan=nil",
				f.source, f.view.reads, nileViewSummary(before), nileViewSummary(f.view.local))
		})
	}
}

func syntheticNileID(n int64) [32]byte {
	id := [32]byte{8: 0x3a, 31: 1}
	binary.BigEndian.PutUint64(id[:8], uint64(n))
	return id
}

func syntheticNileHelloID(n int64) *core.HelloMessage_BlockId {
	id := syntheticNileID(n)
	return &core.HelloMessage_BlockId{Number: n, Hash: id[:]}
}

func TestNileInitialSyncUsesActualAdmissionAndView(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(f *nileInitialFixture, h *core.HelloMessage)
		want   p2p.NileAdmissionReason
		action p2p.NileAdmissionAction
		reads  []string
	}{
		{"wrong_genesis", func(f *nileInitialFixture, h *core.HelloMessage) { h.GenesisBlockId.Hash[31] ^= 1 },
			p2p.NileInvalidHello, p2p.NileSelectAnotherPeer, nil},
		{"conflicting_comparable_solid", func(f *nileInitialFixture, h *core.HelloMessage) {
			id := f.ids[1]
			id[31] ^= 1
			h.SolidBlockId = &core.HelloMessage_BlockId{Number: 1, Hash: id[:]}
		}, p2p.NileSolidConflict, p2p.NileSelectAnotherPeer, []string{"snapshot", "canonical:1@41", "revision:41"}},
		{"missing_unfinalized_head", func(f *nileInitialFixture, h *core.HelloMessage) { delete(f.view.history, 2) },
			p2p.NileMissingHistory, p2p.NileInspectLocalView, []string{"snapshot", "revision:41", "canonical:1@41", "canonical:2@41"}},
		{"bad_local_head_index", func(f *nileInitialFixture, h *core.HelloMessage) { f.view.history[2] = syntheticNileID(2) },
			p2p.NileInvalidLocalView, p2p.NileInspectLocalView, []string{"snapshot", "revision:41", "canonical:1@41", "canonical:2@41"}},
		{"changed_revision_during_summary", func(f *nileInitialFixture, h *core.HelloMessage) {
			f.view.afterRead = func(n int64) {
				if n == 2 {
					f.view.current++
				}
			}
		}, p2p.NileStaleLocalView, p2p.NileRefreshLocalView,
			[]string{"snapshot", "revision:41", "canonical:1@41", "canonical:2@41", "revision:41"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNileInitialFixture(t)
			h := firstNileHello(t)
			tc.edit(f, h)
			r, err := f.sync.Begin(f.source, helloBytes(t, h), f.view, f.policy)
			wantNileViewError(t, err, tc.want, tc.action)
			if r != nil || !slices.Equal(f.view.reads, tc.reads) {
				t.Fatalf("rejection request=%+v reads=%v want %v", r, f.view.reads, tc.reads)
			}
			wantNileSyncError(t, f.sync.ReceiveInventory(f.source, f.reply(2, 3)), p2p.NileSyncNoRequest, p2p.NileIgnoreSyncMessage)
			t.Logf("current=%d snapshot=%s reads=%v", f.view.current, nileViewSummary(f.view.local), f.view.reads)
		})
	}

	t.Run("peer_floor_equals_local_head", func(t *testing.T) {
		f := newNileInitialFixture(t)
		h := firstNileHello(t)
		h.LowestBlockNum = 2
		f.hello = helloBytes(t, h)
		req := f.begin(t)
		want := []p2p.NileChainPoint{{Number: 2, ID: f.ids[2]}}
		if got := decodeNileSummary(t, req.Message); !slices.Equal(got, want) {
			t.Fatalf("summary below peer's floor: %+v", got)
		}
		// Changing the caller-owned message after Begin cannot change the
		// request's private summary or make an older anchor eligible.
		copy(req.Message, bytes.Repeat([]byte{0xff}, len(req.Message)))
		wantNileSyncError(t, f.sync.ReceiveInventory(f.source, f.reply(1, 3)), p2p.NileSyncBadAnchor, p2p.NileSelectAnotherPeer)
		t.Logf("only eligible anchor was retained #2=%x reads=%v", f.ids[2], f.view.reads)
	})
}
