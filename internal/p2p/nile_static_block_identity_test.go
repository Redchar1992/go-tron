package p2p_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// p82Candidate builds synthetic protobuf transaction fields independently of
// the receiver: raw_data(1) contains timestamp(14), ret(5) contains fee(1).
// The fixture commits the full messages, not just their raw identities.
func p82Candidate(t *testing.T, header *core.BlockHeader, txs [][2]byte, wrongRoot bool) (wire []byte, id, root [32]byte, rawIDs []string) {
	t.Helper()
	var leaves [][32]byte
	wire = []byte{0x02}
	for _, tx := range txs {
		var msg []byte
		if tx[0] != 0 {
			raw := []byte{0x70, tx[0]}
			rawIDs = append(rawIDs, fmt.Sprintf("%x", sha256.Sum256(raw)))
			msg = p68Bytes(msg, 1, raw)
		} else {
			rawIDs = append(rawIDs, "missing")
		}
		msg = p68Bytes(msg, 5, []byte{0x08, tx[1]})
		leaves = append(leaves, sha256.Sum256(msg))
		wire = p68Bytes(wire, 1, msg)
	}
	for len(leaves) > 1 {
		var level [][32]byte
		for i := 0; i < len(leaves); i += 2 {
			if i+1 == len(leaves) {
				level = append(level, leaves[i])
				continue
			}
			var pair [64]byte
			copy(pair[:32], leaves[i][:])
			copy(pair[32:], leaves[i+1][:])
			level = append(level, sha256.Sum256(pair[:]))
		}
		leaves = level
	}
	root = leaves[0]
	h := proto.Clone(header).(*core.BlockHeader)
	committed := root
	if wrongRoot {
		committed[31] ^= 1
	}
	h.RawData.TxTrieRoot = committed[:]
	raw, err := proto.Marshal(h.RawData)
	if err != nil {
		t.Fatal(err)
	}
	id = sha256.Sum256(raw)
	binary.BigEndian.PutUint64(id[:8], uint64(h.RawData.Number))
	encoded, err := proto.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	wire = p68Bytes(wire, 2, encoded)
	return
}

func TestNileStaticBlockRawIdentity(t *testing.T) {
	for _, version := range []byte{0, 1} {
		for _, tc := range []struct {
			name      string
			txs       [][2]byte // timestamp (zero means absent raw_data), result fee
			wrongRoot bool
			detail    string
		}{
			{"missing_raw", [][2]byte{{1, 1}, {0, 2}}, false, "transaction 2: transaction raw_data is missing"},
			{"same_raw_different_ret", [][2]byte{{1, 1}, {1, 2}}, false, "duplicate transaction IDs at positions 1 and 2"},
			{"nonadjacent", [][2]byte{{1, 1}, {2, 1}, {1, 3}}, false, "duplicate transaction IDs at positions 1 and 3"},
			{"same_ret_different_raw", [][2]byte{{1, 1}, {2, 1}}, false, ""},
			{"wrong_root_precedes_duplicate", [][2]byte{{1, 1}, {1, 2}}, true, ""},
		} {
			t.Run(fmt.Sprintf("v%d/%s", version, tc.name), func(t *testing.T) {
				base := time.Now()
				until := base.Add(time.Minute)
				initial := p2p.NewNileInitialSync(func() time.Time { return base })
				policy := p2p.NileSyncPolicy{MaxHeight: 4, Timeout: 45 * time.Second}
				h, blocks := newNileInitialFixture(t), nileFetchFixtureBlocks(t)
				b2 := nileFetchWireBlock(t, blocks[2])
				b3, id, root, rawIDs := p82Candidate(t, blocks[3].BlockHeader, tc.txs, tc.wrongRoot)
				owner := p2p.NewNileStaticTransport()
				src := p2p.NileSyncSource{Peer: "A", Connection: 101}
				limits := p2p.NileFetchLimits{MaxBlocks: 2}
				points := []nileWirePoint{{number: 1, hash: h.ids[1][:]}, {number: 2, hash: h.ids[2][:]}, {number: 3, hash: id[:]}}
				inventory := nileInventoryBytes(points, 0)
				messages := [][]byte{inventory, b2, b3, {0x22, 0xc0}}
				valid := tc.detail == "" && !tc.wrongRoot
				if valid {
					messages = [][]byte{inventory, b3, b3, b2, {0x22, 0xc0}}
				}
				f := p70Fixture(t, src, h, version, p68Wrap(version, messages...))
				if ticket := p72Send(t, owner, f, initial, policy, limits, until, int(version)); ticket.Requested != 2 {
					t.Fatalf("wrong request: %+v", ticket)
				}
				trace, sent := slices.Clone(f.stream.events), bytes.Clone(f.stream.out.Bytes())
				local, history := f.view.local, maps.Clone(f.view.history)
				r, err := owner.ReadInitialBlockUntil(src, until)
				prefixBytes := len(b2)
				if valid {
					prefixBytes = len(b3)
				}
				if err != nil || r.Received != 1 || r.Requested != 2 || r.BufferedBytes != prefixBytes || r.Ready || r.Duplicate {
					t.Fatalf("first block buffer: %+v %v", r, err)
				}
				if batch, err := initial.TakeFetchedBlocks(src); batch != nil || err == nil {
					t.Fatal("partial prefix escaped")
				}
				r, err = owner.ReadInitialBlockUntil(src, until)
				t.Logf("root=%x block=%x rawIDs=%v wire_frame_bytes=%d prefix_bytes=%d read=%+v err=%v",
					root, id, rawIDs, len(p68Wrap(version, b3)), prefixBytes, r, err)
				if valid {
					if err != nil || !r.Duplicate || r.Received != 1 || r.BufferedBytes != len(b3) || r.Ready {
						t.Fatalf("same frame must be nonfatal and counted once: %+v %v", r, err)
					}
					if r, err = owner.ReadInitialBlockUntil(src, until); err != nil || r.Duplicate || !r.Ready || r.Received != 2 {
						t.Fatalf("out-of-order batch: %+v %v", r, err)
					}
					p82Take(t, initial, src, [2][32]byte{h.ids[2], id}, b2, b3)
					if m, err := owner.ReadClassifiedUntil(src, until); err != nil || !bytes.Equal(m.UpperPayload, []byte{0x22, 0xc0}) {
						t.Fatalf("prefetched successor: %+v %v", m, err)
					}
					t.Logf("ordered handoff=2,3 count=1 duplicate_frame_counted=0")
				} else {
					if err == nil && r.Ready {
						// The frozen baseline is only a reproduction if the
						// invalid block actually crosses the handoff boundary.
						p82Take(t, initial, src, [2][32]byte{h.ids[2], id}, b2, b3)
						t.Fatal("BASELINE_INVALID_HANDOFF: complete invalid candidate and receipt escaped")
					}
					reason := p2p.NileFetchInvalidBlock
					if tc.wrongRoot {
						reason = p2p.NileFetchWrongRoot
					}
					wantNileSyncError(t, err, reason, p2p.NileSelectAnotherPeer)
					if tc.detail != "" && (!strings.Contains(err.Error(), "height 3") || !strings.Contains(err.Error(), tc.detail)) {
						t.Fatalf("missing height or first identity error: %v", err)
					}
					if r != (p2p.NileStaticBlockResult{}) || owner.Snapshot().Stage != nilewire.OutboundStopped {
						t.Fatalf("fatal result escaped or stream not stopped: %+v", r)
					}
					if p, err := initial.FetchProgress(src); p != (p2p.NileFetchProgress{}) || err == nil {
						t.Fatalf("buffers not released: %+v %v", p, err)
					}
					if batch, err := initial.TakeFetchedBlocks(src); batch != nil || err == nil {
						t.Fatal("failed attempt retained a candidate/receipt")
					}
					stopped := slices.Clone(f.stream.events)
					if resumed, err := owner.WriteNextFetchUntil(src, p2p.NileFetchReceipt{}, until); resumed != (p2p.NileStaticFetchResult{}) || err != nilewire.ErrOutboundStoppedLocally {
						t.Fatalf("continued after failed identity: %+v %v", resumed, err)
					}
					r, err = owner.ReadInitialBlockUntil(src, until)
					p72Zero(t, r, err, nilewire.ErrOutboundStoppedLocally)
					if !slices.Equal(stopped, f.stream.events) {
						t.Fatal("old attempt performed more I/O")
					}
					// Retry on a different connection; the rejected attempt
					// must not advance the local view or retain its prefix.
					good, goodID, _, _ := p82Candidate(t, blocks[3].BlockHeader, [][2]byte{{1, 1}, {2, 1}}, false)
					points[2].hash = goodID[:]
					freshSrc := p2p.NileSyncSource{Peer: "A", Connection: 102}
					fresh := p70Fixture(t, freshSrc, h, version, p68Wrap(version, nileInventoryBytes(points, 0), b2, good))
					p72Send(t, owner, fresh, initial, policy, limits, until, int(version))
					for i := 1; i <= 2; i++ {
						if r, err := owner.ReadInitialBlockUntil(freshSrc, until); err != nil || r.Received != i || r.Ready != (i == 2) {
							t.Fatalf("replacement receive: %+v %v", r, err)
						}
					}
					p82Take(t, initial, freshSrc, [2][32]byte{h.ids[2], goodID}, b2, good)
					t.Logf("old_handoffs=0 retained_bytes=0 replacement_generation=%d replacement_handoffs=1", freshSrc.Connection)
				}
				if !bytes.Equal(sent, f.stream.out.Bytes()) || local != f.view.local || !maps.Equal(history, f.view.history) {
					t.Fatal("receiving advanced the chain view or sent data")
				}
				delta := f.stream.events[len(trace):]
				t.Logf("old_generation_reads=%d old_generation_writes=%d", len(slices.DeleteFunc(slices.Clone(delta), func(s string) bool { return s != "read" })),
					len(slices.DeleteFunc(slices.Clone(delta), func(s string) bool { return s != "write" })))
			})
		}
	}
}

func p82Take(t *testing.T, initial *p2p.NileInitialSync, src p2p.NileSyncSource, ids [2][32]byte, b2, b3 []byte) {
	t.Helper()
	b, err := initial.TakeFetchedBlocks(src)
	if err != nil || b == nil || b.Receipt == (p2p.NileFetchReceipt{}) || b.Source != src ||
		len(b.Blocks) != 2 || b.Blocks[0].Number != 2 || b.Blocks[1].Number != 3 ||
		b.Blocks[0].ID != ids[0] || b.Blocks[1].ID != ids[1] ||
		!bytes.Equal(b.Blocks[0].Payload, b2[1:]) || !bytes.Equal(b.Blocks[1].Payload, b3[1:]) {
		t.Fatalf("expected exact ordered candidate batch with receipt: %+v %v", b, err)
	}
	if b, err := initial.TakeFetchedBlocks(src); b != nil || err == nil {
		t.Fatal("second candidate handoff succeeded")
	}
}
