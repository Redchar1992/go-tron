package node

import (
	"encoding/hex"
	"errors"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	priceRow76 = "p/ENERGY_FEE"
	clockRow76 = "p/LATEST_BLOCK_HEADER_TIMESTAMP"
)

type priceKV76 struct {
	*db.MemKV
	m       *Manager
	t       *testing.T
	failRow string
	reads   []string
	writes  int
}

func (k *priceKV76) Get(key []byte) ([]byte, error) {
	k.reads = append(k.reads, string(key))
	if k.m.chainMu.TryLock() {
		k.m.chainMu.Unlock()
		k.t.Error("stored price or clock read outside chain read lock")
	}
	if string(key) == k.failRow {
		return nil, errors.New("private local storage error")
	}
	return k.MemKV.Get(key)
}

func (k *priceKV76) Put(key, value []byte) error {
	k.writes++
	return k.MemKV.Put(key, value)
}

func (k *priceKV76) Delete(key []byte) error {
	k.writes++
	return k.MemKV.Delete(key)
}

type priceOverlay76 struct{ *priceKV76 }

func (*priceOverlay76) CheckpointView() {}

func priceGenesis76(t *testing.T) *core.Block {
	t.Helper()
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	genesis, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	return genesis
}

func priceLocalHead76(t *testing.T, m *Manager) *core.BlockHeaderRaw {
	t.Helper()
	if err := m.Start(priceGenesis76(t)); err != nil {
		t.Fatal(err)
	}
	tip := mkBlock(t, 1, m.Head().ID, 1572510117000)
	if err := m.RestoreCanonical([]*core.Block{tip}); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(tip.BlockHeader.RawData.Timestamp); err != nil {
		t.Fatal(err)
	}
	return tip.BlockHeader.RawData
}

func TestManagerLocalEnergyPriceSnapshot76(t *testing.T) {
	for _, c := range []struct {
		name       string
		price      int64
		drop, bad  string
		fault      string
		wrongClock bool
		readError  bool
		wantReads  []string
	}{
		{name: "absent-price", drop: priceRow76, wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "zero", wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "positive", price: 420, wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "below-execution-floor", price: 7, wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "above-js-safe-integer", price: 9007199254740993, wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "negative", price: -1, readError: true, wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "short-price", bad: priceRow76, readError: true, wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "price-read-error", fault: priceRow76, readError: true, wantReads: []string{clockRow76, localTxIndexTip, priceRow76}},
		{name: "absent-clock", drop: clockRow76, wantReads: []string{clockRow76}},
		{name: "short-clock", bad: clockRow76, readError: true, wantReads: []string{clockRow76}},
		{name: "wrong-clock", wrongClock: true, readError: true, wantReads: []string{clockRow76}},
		{name: "clock-read-error", fault: clockRow76, readError: true, wantReads: []string{clockRow76}},
	} {
		t.Run(c.name, func(t *testing.T) {
			backing := &priceKV76{MemKV: db.NewMemKV(), t: t}
			m := NewManager(db.NewDatabase(backing), 8)
			backing.m = m
			source := priceLocalHead76(t, m)
			original := proto.CloneOf(source)
			m.historicalBlock = func([]byte) (*core.Block, error) {
				t.Error("price query tried to read historical state")
				return nil, errors.New("unexpected history read")
			}
			if err := m.state.Properties.PutInt64([]byte("ENERGY_FEE"), c.price); err != nil {
				t.Fatal(err)
			}
			if c.drop != "" {
				if err := backing.Delete([]byte(c.drop)); err != nil {
					t.Fatal(err)
				}
			}
			if c.bad != "" {
				if err := backing.Put([]byte(c.bad), []byte{0}); err != nil {
					t.Fatal(err)
				}
			}
			if c.wrongClock {
				if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(source.Timestamp + 1); err != nil {
					t.Fatal(err)
				}
			}
			// A query must not commit, revoke or add a revocable session.
			m.db.BuildSession()
			backing.failRow = c.fault
			var zeroID [block.HashLen]byte
			writes, depth := backing.writes, m.db.Depth()
			storedHead := m.Head()
			header, id, genesis, fee, err := m.LocalEnergyPriceAtHead()
			t.Logf("stored=%t snapshot=%t raw=%d id=%x reads=%v writes=%d depth=%d error=%v",
				c.drop != priceRow76, header != nil, fee, id, backing.reads, backing.writes-writes, m.db.Depth(), err)
			if !slices.Equal(backing.reads, c.wantReads) || (err != nil) != c.readError ||
				backing.writes != writes || m.db.Depth() != depth {
				t.Fatal("unexpected snapshot read, write, error or session side effect")
			}
			if c.readError || c.drop != "" {
				if header != nil || id != zeroID || genesis != zeroID || fee != 0 {
					t.Fatal("unavailable or corrupt property produced partial data")
				}
			} else {
				if !proto.Equal(header, source) || id != [block.HashLen]byte(storedHead.ID) ||
					hex.EncodeToString(genesis[:]) != config.NileGenesisID || fee != c.price {
					t.Fatal("unexpected retained evidence")
				}
				header.Timestamp++
				header.ParentHash[31] ^= 1
			}
			if !proto.Equal(m.HeadBlock().GetBlockHeader().GetRawData(), original) {
				t.Fatal("price read changed the retained head")
			}
			// Restore both stored rows and prove that a fresh read of the
			// same manager sees the repaired view, even after a refusal.
			backing.failRow, backing.reads = "", nil
			if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(source.Timestamp); err != nil {
				t.Fatal(err)
			}
			if err := m.state.Properties.PutInt64([]byte("ENERGY_FEE"), 17); err != nil {
				t.Fatal(err)
			}
			header, id, genesis, fee, err = m.LocalEnergyPriceAtHead()
			if err != nil || !proto.Equal(header, original) || fee != 17 || id != [block.HashLen]byte(storedHead.ID) ||
				hex.EncodeToString(genesis[:]) != config.NileGenesisID || m.db.Depth() != depth {
				t.Fatal("same manager did not see restored raw property")
			}
			t.Logf("restored fee=%d height=%d ms=%d depth=%d", fee, header.Number, header.Timestamp, m.db.Depth())
		})
	}
}

func TestManagerLocalEnergyPriceRequiresLedger76(t *testing.T) {
	for _, name := range []string{"unseeded", "synthetic-start-at", "native-view-marker", "diagnostic-provisioning", "height-conflict"} {
		t.Run(name, func(t *testing.T) {
			backing := &priceKV76{MemKV: db.NewMemKV(), t: t}
			var base db.KV = backing
			if name == "native-view-marker" {
				base = &priceOverlay76{backing}
			}
			m := NewManager(db.NewDatabase(base), 8)
			backing.m = m
			switch name {
			case "unseeded":
			case "synthetic-start-at":
				root := mkBlock(t, 9, make([]byte, block.HashLen), 23000)
				id, err := block.ID(root)
				if err != nil {
					t.Fatal(err)
				}
				if err := m.StartAt(root, id); err != nil {
					t.Fatal(err)
				}
			default:
				priceLocalHead76(t, m)
			}
			switch name {
			case "diagnostic-provisioning":
				m.EnableReplayProvisioning()
			case "height-conflict":
				m.headUnsafe().Num++
			}
			header, id, genesis, fee, err := m.LocalEnergyPriceAtHead()
			var zero [block.HashLen]byte
			t.Logf("%s snapshot=%t property-reads=%v error=%v", name, header != nil, backing.reads, err)
			if header != nil || id != zero || genesis != zero || fee != 0 || len(backing.reads) != 0 ||
				(err != nil) != (name == "height-conflict") {
				t.Fatal("query touched properties without a coherent local ledger")
			}
		})
	}
}
