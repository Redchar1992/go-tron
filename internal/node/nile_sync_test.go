package node

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestNodeNileSyncRejectsWitnessMode(t *testing.T) {
	cfg, err := config.Load("../../configs/nile-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Storage.Dir = filepath.Join(t.TempDir(), "must-not-exist")
	n := New(cfg, Options{Mode: ModeWitness, AllowNileSync: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	err = n.Start(context.Background())
	if err == nil {
		_ = n.Stop()
		t.Fatal("expected Nile witness mode to be rejected")
	}
	if !strings.Contains(err.Error(), "witness production is disabled") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, statErr := os.Stat(cfg.Storage.Dir); !os.IsNotExist(statErr) {
		t.Fatalf("storage should not be created on rejected start: %v", statErr)
	}
}

func loadNileSyncFixture(t *testing.T) ([]*core.Block, [][block.HashLen]byte) {
	t.Helper()
	raw, err := os.ReadFile("../p2p/testdata/nile-first-three.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Blocks []struct {
			Timestamp      int64  `json:"timestamp"`
			TxTrieRoot     string `json:"txTrieRoot"`
			ParentHash     string `json:"parentHash"`
			Number         int64  `json:"number"`
			Version        int32  `json:"version"`
			WitnessAddress string `json:"witnessAddress"`
			BlockID        string `json:"blockID"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var blocks []*core.Block
	var ids [][block.HashLen]byte
	for _, item := range doc.Blocks {
		root, _ := hex.DecodeString(item.TxTrieRoot)
		parent, _ := hex.DecodeString(item.ParentHash)
		wit, _ := hex.DecodeString(item.WitnessAddress)
		wantID, _ := hex.DecodeString(item.BlockID)
		blk := &core.Block{
			BlockHeader: &core.BlockHeader{
				RawData: &core.BlockHeaderRaw{
					Timestamp:      item.Timestamp,
					TxTrieRoot:     root,
					ParentHash:     parent,
					Number:         item.Number,
					Version:        item.Version,
					WitnessAddress: wit,
				},
			},
		}
		gotID, err := block.ID(blk)
		if err != nil || !bytes.Equal(gotID, wantID) {
			t.Fatalf("fixture block %d mismatch", item.Number)
		}
		blocks = append(blocks, blk)
		ids = append(ids, [block.HashLen]byte(gotID))
	}
	return blocks, ids
}

func serveInMemoryNilePeer(conn net.Conn, chain []*core.Block, ids [][block.HashLen]byte) {
	defer conn.Close()
	dec := nilewire.NewDecoder(conn)
	rawHello, err := dec.ReadFrame(nilewire.BeforeHandshake)
	if err != nil {
		return
	}
	if _, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, rawHello); err != nil {
		return
	}
	var peerNodeID [nilewire.HelloNodeIDSize]byte
	for i := range peerNodeID {
		peerNodeID[i] = byte(0x50 + i)
	}
	encoded, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, nilewire.TransportHello{
		From:      nilewire.HelloEndpoint{IPv4: "52.39.105.180", Port: 18888, NodeID: peerNodeID},
		NetworkID: config.NileP2PVersion,
		Code:      nilewire.HelloNormal,
		Timestamp: time.Now().UnixMilli(),
		Version:   1,
	})
	if err != nil || nilewire.WriteFrame(conn, nilewire.BeforeHandshake, encoded) != nil {
		return
	}
	writeV1 := func(msg []byte) error {
		env, err := nilewire.EncodeTransportPayload(nilewire.AfterHandshake, 1, 1, msg)
		if err != nil {
			return err
		}
		return nilewire.WriteFrame(conn, nilewire.AfterHandshake, env)
	}
	readV1 := func() ([]byte, error) {
		frame, err := dec.ReadFrame(nilewire.AfterHandshake)
		if err != nil {
			return nil, err
		}
		return nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, frame)
	}
	if msg, err := readV1(); err != nil || len(msg) == 0 || msg[0] != 0x20 {
		return
	}
	genesisRaw, _ := hex.DecodeString(config.NileGenesisID)
	topNum := int64(len(chain))
	topID := ids[len(ids)-1][:]
	appHello, _ := proto.Marshal(&core.HelloMessage{
		From:           &core.Endpoint{Address: []byte("52.39.105.180"), Port: 18888, NodeId: peerNodeID[:]},
		Version:        config.NileP2PVersion,
		Timestamp:      time.Now().UnixMilli(),
		GenesisBlockId: &core.HelloMessage_BlockId{Hash: genesisRaw, Number: 0},
		SolidBlockId:   &core.HelloMessage_BlockId{Hash: topID, Number: topNum},
		HeadBlockId:    &core.HelloMessage_BlockId{Hash: topID, Number: topNum},
		CodeVersion:    []byte("4.8.3.PQ1_build2"),
	})
	if err := writeV1(append([]byte{0x20}, appHello...)); err != nil {
		return
	}
	byID := make(map[[block.HashLen]byte]*core.Block, len(chain))
	for i, blk := range chain {
		byID[ids[i]] = blk
	}
	for {
		msg, err := readV1()
		if err != nil {
			return
		}
		switch msg[0] {
		case 0x08: // SYNC_BLOCK_CHAIN
			var req core.BlockInventory
			if proto.Unmarshal(msg[1:], &req) != nil {
				return
			}
			anchorNum, anchorHash := int64(0), genesisRaw
			for _, id := range req.Ids {
				if id.Number >= anchorNum && id.Number <= topNum {
					anchorNum, anchorHash = id.Number, id.Hash
				}
			}
			inv := &core.ChainInventory{Ids: []*core.ChainInventory_BlockId{{Hash: anchorHash, Number: anchorNum}}}
			for h := anchorNum + 1; h <= topNum; h++ {
				inv.Ids = append(inv.Ids, &core.ChainInventory_BlockId{Hash: ids[h-1][:], Number: h})
			}
			body, _ := proto.Marshal(inv)
			if writeV1(append([]byte{0x09}, body...)) != nil {
				return
			}
		case 0x07: // FETCH_INV_DATA
			var req core.Inventory
			if proto.Unmarshal(msg[1:], &req) != nil {
				return
			}
			// Interleave realistic 0x34 PBFT_COMMIT_MSG before blocks.
			_ = writeV1(append([]byte{0x34}, bytes.Repeat([]byte{0xcd}, 80)...))
			for _, rawID := range req.Ids {
				blk := byID[[block.HashLen]byte(rawID)]
				if blk == nil {
					return
				}
				body, _ := proto.Marshal(blk)
				if writeV1(append([]byte{0x02}, body...)) != nil {
					return
				}
			}
		}
	}
}

func TestNodeNileSyncEndToEndPersistenceAndRestart(t *testing.T) {
	chain, ids := loadNileSyncFixture(t)
	cfg, err := config.Load("../../configs/nile-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "nile-pebble")
	cfg.Storage.Dir = dataDir
	cfg.Net.Peers = []string{"mock-nile-peer:18888"}
	cfg.HTTP.Enable, cfg.GRPC.Enable, cfg.JSONRPC.Enable = false, false, false

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		c, s := net.Pipe()
		go serveInMemoryNilePeer(s, chain, ids)
		return c, nil
	}

	// Run 1: start from Nile genesis, sync blocks #1..#3 across 2 rounds on one
	// TCP connection, persist cleanly to Pebble on Stop.
	n1 := New(cfg, Options{
		Mode:          ModeFullNode,
		AllowNileSync: true,
		NileDial:      dial,
		NileBatchSize: 2,
		NileMaxRounds: 2,
	}, log)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := n1.Start(ctx); err != nil {
		t.Fatalf("n1.Start: %v", err)
	}
	n1.NileSync().Wait()
	if head := n1.Manager().Head(); head == nil || head.Num != 3 || !bytes.Equal(head.ID, ids[2][:]) {
		t.Fatalf("n1 synced head mismatch: %+v", head)
	}
	if err := n1.Stop(); err != nil {
		t.Fatalf("n1.Stop: %v", err)
	}

	// Run 2: restart from Pebble with P2P disabled and confirm durable head #3
	// and canonical ancestry #0..#3 survived restart.
	n2 := New(cfg, Options{Mode: ModeFullNode, AllowNileSync: true, P2PDisabled: true}, log)
	if err := n2.Start(ctx); err != nil {
		t.Fatalf("n2.Start: %v", err)
	}
	defer n2.Stop()
	head := n2.Manager().Head()
	if head == nil || head.Num != 3 || !bytes.Equal(head.ID, ids[2][:]) {
		t.Fatalf("restarted Nile head mismatch: %+v", head)
	}
	for h := int64(1); h <= 3; h++ {
		got, err := n2.Manager().BlockByNumber(h)
		if err != nil {
			t.Fatalf("restarted BlockByNumber(%d): %v", h, err)
		}
		gotID, err := block.ID(got)
		if err != nil || !bytes.Equal(gotID, ids[h-1][:]) {
			t.Fatalf("restarted block #%d ID=%x want=%x", h, gotID, ids[h-1])
		}
	}
}

// TestNodeNileLiveSyncSmoke exercises a real Node syncing live blocks directly
// from public Nile java-tron seed peers into Pebble and restarting cleanly.
// Opt-in via GOTRON_NILE_LIVE_NODE=1 (skipped in offline CI).
func TestNodeNileLiveSyncSmoke(t *testing.T) {
	if os.Getenv("GOTRON_NILE_LIVE_NODE") != "1" {
		t.Skip("set GOTRON_NILE_LIVE_NODE=1 to run live Nile java-tron node sync smoke test")
	}
	cfg, err := config.Load("../../configs/nile-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Storage.Dir = filepath.Join(t.TempDir(), "nile-live-pebble")
	cfg.HTTP.Enable, cfg.GRPC.Enable, cfg.JSONRPC.Enable = false, false, false

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Sync 2 consecutive batches of 5 blocks (#1..#10) from live Nile java-tron!
	n1 := New(cfg, Options{
		Mode:          ModeFullNode,
		AllowNileSync: true,
		NileBatchSize: 5,
		NileMaxRounds: 2,
	}, log)
	if err := n1.Start(ctx); err != nil {
		t.Fatalf("live n1.Start: %v", err)
	}
	n1.NileSync().Wait()
	st := n1.NileSync().Status()
	head := n1.Manager().Head()
	if head == nil || head.Num < 10 {
		t.Fatalf("expected live Nile node to reach at least block #10; head=%+v status=%+v", head, st)
	}
	t.Logf("LIVE NILE SYNC REACHED #%d id=%x from peer=%s (%s) in %d rounds",
		head.Num, head.ID, st.CurrentPeer, st.PeerCodeVersion, st.CompletedRounds)
	wantID := bytes.Clone(head.ID)
	wantNum := head.Num
	if err := n1.Stop(); err != nil {
		t.Fatalf("live n1.Stop: %v", err)
	}

	// Restart from Pebble and confirm persisted live-synced Nile head restores!
	n2 := New(cfg, Options{Mode: ModeFullNode, AllowNileSync: true, P2PDisabled: true}, log)
	if err := n2.Start(ctx); err != nil {
		t.Fatalf("live n2.Start: %v", err)
	}
	defer n2.Stop()
	restored := n2.Manager().Head()
	if restored == nil || restored.Num != wantNum || !bytes.Equal(restored.ID, wantID) {
		t.Fatalf("restarted live head mismatch: got=%+v want=#%d %x", restored, wantNum, wantID)
	}
	t.Logf("LIVE NILE RESTART VERIFIED: restored #%d id=%x from Pebble", restored.Num, restored.ID)
}
