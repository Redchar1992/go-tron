package node

import (
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestNileVerifiedCanonicalHistory(t *testing.T) {
	blocks := signedNileBlocks(t)
	store := db.NewMemKV()
	cfg := nileLedgerFixture(t, store, blocks)
	n := openNileLedger(t, cfg, store)
	for _, b := range blocks[3:] {
		journalPush(t, n, b)
	}
	if err := n.checkpointJournal(); err != nil {
		t.Fatal(err)
	}

	// #114 is the durable tip, with 18 more blocks in the revocable suffix.
	// The lookup threshold is measured from the last in-memory ancestor.
	const base int64 = 114
	for _, phase := range []string{"flushed", "reopened"} {
		t.Run(phase, func(t *testing.T) {
			m := n.manager
			if phase == "reopened" {
				m = openNileLedger(t, cfg, store).manager
			}
			reader := newHistoryReader84(t, blocks[2:base+1]...)
			m.SetHistoricalBlockReader(reader.read)
			view := m.NileSyncView()
			for _, height := range []int64{base - 64, base - 65, 2} {
				id := historicalID84(t, blocks[height])
				want := [][block.HashLen]byte{id}
				if height == base-64 {
					want = nil
					for i := base - 1; i >= height; i-- {
						want = append(want, historicalID84(t, blocks[i]))
					}
				}
				got, err := m.BlockByNumber(height)
				if err != nil || !proto.Equal(got, blocks[height]) {
					t.Fatalf("BlockByNumber(%d): %v", height, err)
				}
				reader.take(want...)
				gotID, ok, err := view.CanonicalID(m.chainRevision, height)
				if err != nil || !ok || gotID != id {
					t.Fatalf("CanonicalID(%d) = %x, %v, %v", height, gotID, ok, err)
				}
				reader.take(want...)
			}
		})
	}

	m := n.manager
	const target = base - 65
	expected := historicalID84(t, blocks[target])
	wrongID := proto.CloneOf(blocks[target])
	wrongID.BlockHeader.RawData.Timestamp++
	readErr := errors.New("test history unavailable")
	for _, tc := range []struct {
		name      string
		body      *core.Block
		err, want error
	}{
		{"read error with body", blocks[target], readErr, readErr},
		{"missing body", nil, nil, errInvalidHistoricalQueryParent},
		{"wrong height", blocks[target+1], nil, errInvalidHistoricalQueryParent},
		{"wrong ID", wrongID, nil, errInvalidHistoricalQueryParent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Leave a valid parent chain available. A bad index hit must
			// stop both queries, even if a second read would succeed.
			reader := newHistoryReader84(t, blocks[2:base+1]...)
			reader.replace = func(id [block.HashLen]byte, selector []byte) (*core.Block, error) {
				if len(reader.trace) == 1 && id == expected {
					if tc.body == wrongID {
						// The callback cannot change the expected ID by reusing its input.
						copy(selector, localBlockID(t, wrongID))
					}
					return tc.body, tc.err
				}
				return reader.lookup(id)
			}
			m.SetHistoricalBlockReader(reader.read)
			got, err := m.BlockByNumber(target)
			if got != nil || !errors.Is(err, tc.want) {
				t.Errorf("BlockByNumber returned block=%v, err=%v; want nil, %v", got != nil, err, tc.want)
			}
			reader.take(expected)
			id, ok, err := m.NileSyncView().CanonicalID(m.chainRevision, target)
			if ok || id != [block.HashLen]byte{} || !errors.Is(err, tc.want) {
				t.Errorf("CanonicalID = %x, %v, %v; want no ID, %v", id, ok, err, tc.want)
			}
			reader.take(expected)
		})
	}
}
