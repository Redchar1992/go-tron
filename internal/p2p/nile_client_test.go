package p2p

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type memNileSyncBackend struct {
	mu       sync.Mutex
	revision uint64
	genesis  [block.HashLen]byte
	blocks   []*core.Block
	ids      [][block.HashLen]byte
}

func newMemNileSyncBackend(t *testing.T) *memNileSyncBackend {
	t.Helper()
	raw, err := hex.DecodeString(config.NileGenesisID)
	if err != nil {
		t.Fatal(err)
	}
	var gid [block.HashLen]byte
	copy(gid[:], raw)
	cfg, err := config.Load("../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	gb, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	return &memNileSyncBackend{
		revision: 1,
		genesis:  gid,
		blocks:   []*core.Block{gb},
		ids:      [][block.HashLen]byte{gid},
	}
}

func (b *memNileSyncBackend) Snapshot() (NileChainSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	top := int64(len(b.ids) - 1)
	return NileChainSnapshot{
		Revision:  b.revision,
		GenesisID: b.genesis,
		Lowest:    0,
		Solid:     NileChainPoint{Number: 0, ID: b.genesis},
		Head:      NileChainPoint{Number: top, ID: b.ids[top]},
	}, nil
}

func (b *memNileSyncBackend) CanonicalID(revision uint64, height int64) ([block.HashLen]byte, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revision != revision {
		return [block.HashLen]byte{}, false, ErrNileViewStale
	}
	if height < 0 || int(height) >= len(b.ids) {
		return [block.HashLen]byte{}, false, nil
	}
	return b.ids[height], true, nil
}

func (b *memNileSyncBackend) CheckRevision(revision uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revision != revision {
		return ErrNileViewStale
	}
	return nil
}

func (b *memNileSyncBackend) HasRetainedBlocks(revision uint64, lowest, head int64) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revision != revision {
		return false, ErrNileViewStale
	}
	return lowest == 0 && head >= 0 && int(head) < len(b.blocks), nil
}

func (b *memNileSyncBackend) PushBlock(blk *core.Block) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	wantNum := int64(len(b.blocks))
	if block.Number(blk) != wantNum {
		return errors.New("unexpected block number")
	}
	if !bytes.Equal(block.ParentHash(blk), b.ids[wantNum-1][:]) {
		return errors.New("parent mismatch")
	}
	id, err := block.ID(blk)
	if err != nil {
		return err
	}
	b.blocks = append(b.blocks, proto.CloneOf(blk))
	b.ids = append(b.ids, [block.HashLen]byte(id))
	b.revision++
	return nil
}

func loadNileFirstThreeBlocks(t *testing.T) ([]*core.Block, [][block.HashLen]byte) {
	t.Helper()
	raw, err := os.ReadFile("testdata/nile-first-three.json")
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
			t.Fatalf("fixture block %d ID mismatch: got %x want %x err=%v", item.Number, gotID, wantID, err)
		}
		blocks = append(blocks, blk)
		ids = append(ids, [block.HashLen]byte(gotID))
	}
	return blocks, ids
}

// serveMockNileJavaTronPeer simulates a real Nile java-tron v4.8+ peer over conn,
// including Snappy v1 envelope, interleaved 0x34 PBFT broadcasts, and Ping/Pong.
func serveMockNileJavaTronPeer(t *testing.T, conn net.Conn, refuseCode nilewire.HelloCode, chain []*core.Block, ids [][block.HashLen]byte, pongSeen *atomic.Bool) {
	t.Helper()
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
		peerNodeID[i] = byte(0xa0 + i)
	}
	respHello := nilewire.TransportHello{
		From:      nilewire.HelloEndpoint{IPv4: "52.39.105.180", Port: 18888, NodeID: peerNodeID},
		NetworkID: config.NileP2PVersion,
		Code:      refuseCode,
		Timestamp: time.Now().UnixMilli(),
		Version:   1,
	}
	encoded, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, respHello)
	if err != nil {
		return
	}
	if err := nilewire.WriteFrame(conn, nilewire.BeforeHandshake, encoded); err != nil {
		return
	}
	if refuseCode != nilewire.HelloNormal {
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

	// Read client's 0x20 P2P_HELLO.
	clientAppHello, err := readV1()
	if err != nil || len(clientAppHello) == 0 || clientAppHello[0] != 0x20 {
		return
	}

	// Inject an unsolicited 0x34 PBFT_COMMIT_MSG before sending peer 0x20 P2P_HELLO.
	if err := writeV1(append([]byte{0x34}, bytes.Repeat([]byte{0xee}, 117)...)); err != nil {
		return
	}

	// Send peer 0x20 P2P_HELLO advertising genesis..chain[last].
	genesisRaw, _ := hex.DecodeString(config.NileGenesisID)
	topNum := int64(len(chain))
	topID := ids[len(ids)-1][:]
	peerAppHello, err := proto.Marshal(&core.HelloMessage{
		From: &core.Endpoint{
			Address: []byte("52.39.105.180"),
			Port:    18888,
			NodeId:  peerNodeID[:],
		},
		Version:        config.NileP2PVersion,
		Timestamp:      time.Now().UnixMilli(),
		GenesisBlockId: &core.HelloMessage_BlockId{Hash: genesisRaw, Number: 0},
		SolidBlockId:   &core.HelloMessage_BlockId{Hash: topID, Number: topNum},
		HeadBlockId:    &core.HelloMessage_BlockId{Hash: topID, Number: topNum},
		LowestBlockNum: 0,
		CodeVersion:    []byte("4.8.3.PQ1_build2"),
	})
	if err != nil {
		return
	}
	if err := writeV1(append([]byte{0x20}, peerAppHello...)); err != nil {
		return
	}

	byID := make(map[[block.HashLen]byte]*core.Block, len(chain))
	for i, blk := range chain {
		byID[ids[i]] = blk
	}

	// Handle multiple sequential SYNC_BLOCK_CHAIN + FETCH_INV_DATA rounds on the
	// same TCP connection, injecting realistic Ping and 0x34 PBFT frames.
	pingSent := false
	for {
		msg, err := readV1()
		if err != nil {
			return
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case byte(nilewire.TransportPong):
			if pongSeen != nil {
				pongSeen.Store(true)
			}
		case nileSyncBlockChain:
			var req core.BlockInventory
			if err := proto.Unmarshal(msg[1:], &req); err != nil {
				return
			}
			// Find highest advertised summary height present on our chain.
			anchorNum := int64(0)
			anchorHash := genesisRaw
			for _, id := range req.Ids {
				if id.Number >= anchorNum && id.Number <= topNum {
					anchorNum = id.Number
					anchorHash = id.Hash
				}
			}
			inv := &core.ChainInventory{
				Ids: []*core.ChainInventory_BlockId{{Hash: anchorHash, Number: anchorNum}},
			}
			for h := anchorNum + 1; h <= topNum; h++ {
				inv.Ids = append(inv.Ids, &core.ChainInventory_BlockId{Hash: ids[h-1][:], Number: h})
			}
			payload, err := proto.Marshal(inv)
			if err != nil {
				return
			}
			// Send a transport Ping before inventory once to verify Pong handling.
			// On an unbuffered net.Pipe(), read the client's Pong before writing
			// the next frame so neither side blocks on a simultaneous write.
			if !pingSent {
				pingSent = true
				pingBody := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(time.Now().UnixMilli()))
				if err := writeV1(append([]byte{byte(nilewire.TransportPing)}, pingBody...)); err != nil {
					return
				}
				pong, err := readV1()
				if err != nil || len(pong) == 0 || pong[0] != byte(nilewire.TransportPong) {
					return
				}
				if pongSeen != nil {
					pongSeen.Store(true)
				}
			}
			if err := writeV1(append([]byte{nileBlockChainInventory}, payload...)); err != nil {
				return
			}
		case nileFetchInvData:
			var req core.Inventory
			if err := proto.Unmarshal(msg[1:], &req); err != nil {
				return
			}
			// Interleave unsolicited 0x34 PBFT frames just like live Nile java-tron.
			for range 3 {
				if err := writeV1(append([]byte{0x34}, bytes.Repeat([]byte{0xab}, 64)...)); err != nil {
					return
				}
			}
			for _, rawID := range req.Ids {
				if len(rawID) != block.HashLen {
					return
				}
				blk := byID[[block.HashLen]byte(rawID)]
				if blk == nil {
					return
				}
				wireBlk, err := proto.Marshal(blk)
				if err != nil {
					return
				}
				if err := writeV1(append([]byte{nileBlockMessage}, wireBlk...)); err != nil {
					return
				}
			}
		}
	}
}

func TestNileSyncClientRotatesPeersHandlesPBFTAndSyncsMultipleRounds(t *testing.T) {
	chain, ids := loadNileFirstThreeBlocks(t)
	backend := newMemNileSyncBackend(t)

	var pongSeen atomic.Bool
	var dials []string
	var dialMu sync.Mutex

	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		dialMu.Lock()
		dials = append(dials, addr)
		dialMu.Unlock()

		clientConn, serverConn := net.Pipe()
		switch addr {
		case "busy-seed:18888":
			go serveMockNileJavaTronPeer(t, serverConn, nilewire.HelloTooManyPeers, chain, ids, nil)
		case "good-seed:18888":
			go serveMockNileJavaTronPeer(t, serverConn, nilewire.HelloNormal, chain, ids, &pongSeen)
		default:
			clientConn.Close()
			serverConn.Close()
			return nil, errors.New("unknown test peer")
		}
		return clientConn, nil
	}

	client := NewNileSyncClient(backend, NileClientConfig{
		Peers:            []string{"busy-seed:18888", "good-seed:18888"},
		BatchSize:        2, // Round 1 fetches #1..#2; Round 2 fetches #3 on the SAME TCP connection.
		MaxSyncRounds:    2,
		Dial:             dial,
		DialTimeout:      3 * time.Second,
		HandshakeTimeout: 3 * time.Second,
		IOTimeout:        3 * time.Second,
		RetryDelay:       50 * time.Millisecond,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	client.Wait()
	if err := client.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	snap, err := backend.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Head.Number != 3 || snap.Head.ID != ids[2] {
		t.Fatalf("synced head mismatch: got #%d %x, want #3 %x", snap.Head.Number, snap.Head.ID, ids[2])
	}
	st := client.Status()
	if st.SyncedBlocks != 3 || st.CompletedRounds != 2 || st.PeerCodeVersion != "4.8.3.PQ1_build2" {
		t.Fatalf("unexpected sync status: %+v", st)
	}
	if !pongSeen.Load() {
		t.Fatal("expected NileSyncClient to answer peer TransportPing with TransportPong")
	}
	dialMu.Lock()
	defer dialMu.Unlock()
	if len(dials) != 2 || dials[0] != "busy-seed:18888" || dials[1] != "good-seed:18888" {
		t.Fatalf("expected peer rotation from busy-seed to good-seed without reconnecting for round 2; dials=%v", dials)
	}
}

func TestNileSyncClientCatchesUpAndFollowsLiveAnnouncements(t *testing.T) {
	chain, ids := loadNileFirstThreeBlocks(t)
	backend := newMemNileSyncBackend(t)

	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			dec := nilewire.NewDecoder(serverConn)
			rawHello, err := dec.ReadFrame(nilewire.BeforeHandshake)
			if err != nil {
				return
			}
			if _, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, rawHello); err != nil {
				return
			}
			var peerNodeID [nilewire.HelloNodeIDSize]byte
			for i := range peerNodeID {
				peerNodeID[i] = byte(0xc0 + i)
			}
			encoded, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, nilewire.TransportHello{
				From:      nilewire.HelloEndpoint{IPv4: "52.39.105.180", Port: 18888, NodeID: peerNodeID},
				NetworkID: config.NileP2PVersion,
				Code:      nilewire.HelloNormal,
				Timestamp: time.Now().UnixMilli(),
				Version:   1,
			})
			if err != nil || nilewire.WriteFrame(serverConn, nilewire.BeforeHandshake, encoded) != nil {
				return
			}
			writeV1 := func(msg []byte) error {
				env, err := nilewire.EncodeTransportPayload(nilewire.AfterHandshake, 1, 1, msg)
				if err != nil {
					return err
				}
				return nilewire.WriteFrame(serverConn, nilewire.AfterHandshake, env)
			}
			readV1 := func() ([]byte, error) {
				frame, err := dec.ReadFrame(nilewire.AfterHandshake)
				if err != nil {
					return nil, err
				}
				return nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, frame)
			}
			// Consume client's P2P_HELLO.
			if msg, err := readV1(); err != nil || len(msg) == 0 || msg[0] != 0x20 {
				return
			}
			// Advertise initial peer head at #2 so after fetching #1..#2 the client
			// transitions into live head-following mode.
			genesisRaw, _ := hex.DecodeString(config.NileGenesisID)
			appHello, _ := proto.Marshal(&core.HelloMessage{
				From:           &core.Endpoint{Address: []byte("52.39.105.180"), Port: 18888, NodeId: peerNodeID[:]},
				Version:        config.NileP2PVersion,
				Timestamp:      time.Now().UnixMilli(),
				GenesisBlockId: &core.HelloMessage_BlockId{Hash: genesisRaw, Number: 0},
				SolidBlockId:   &core.HelloMessage_BlockId{Hash: ids[1][:], Number: 2},
				HeadBlockId:    &core.HelloMessage_BlockId{Hash: ids[1][:], Number: 2},
				CodeVersion:    []byte("4.8.3.PQ1_build2"),
			})
			if writeV1(append([]byte{0x20}, appHello...)) != nil {
				return
			}
			// Serve initial SYNC_BLOCK_CHAIN (#0 -> #1, #2).
			if msg, err := readV1(); err != nil || len(msg) == 0 || msg[0] != nileSyncBlockChain {
				return
			}
			invBody, _ := proto.Marshal(&core.ChainInventory{
				Ids: []*core.ChainInventory_BlockId{
					{Hash: genesisRaw, Number: 0},
					{Hash: ids[0][:], Number: 1},
					{Hash: ids[1][:], Number: 2},
				},
			})
			if writeV1(append([]byte{nileBlockChainInventory}, invBody...)) != nil {
				return
			}
			// Serve FETCH_INV_DATA for #1, #2.
			if msg, err := readV1(); err != nil || len(msg) == 0 || msg[0] != nileFetchInvData {
				return
			}
			for _, blk := range chain[:2] {
				b, _ := proto.Marshal(blk)
				if writeV1(append([]byte{nileBlockMessage}, b...)) != nil {
					return
				}
			}
			// Now client is caught up at #2 and enters followLiveHead!
			// Matching java-tron SyncBlockChainMsgHandler, the client sends one
			// final SYNC_BLOCK_CHAIN confirmation so the peer replies with a
			// 1-ID BLOCK_CHAIN_INVENTORY and flips needSyncFromUs=false.
			if msg, err := readV1(); err != nil || len(msg) == 0 || msg[0] != nileSyncBlockChain {
				return
			}
			confirmInv, _ := proto.Marshal(&core.ChainInventory{
				Ids: []*core.ChainInventory_BlockId{{Hash: ids[1][:], Number: 2}},
			})
			if writeV1(append([]byte{nileBlockChainInventory}, confirmInv...)) != nil {
				return
			}
			// Send a noisy TRX inventory (ignored) + 0x34 PBFT (ignored) + live 0x06 BLOCK announcement for #3.
			trxInv, _ := proto.Marshal(&core.Inventory{Type: core.Inventory_TRX, Ids: [][]byte{bytes.Repeat([]byte{0x11}, 32)}})
			_ = writeV1(append([]byte{nileBlockAnnouncement}, trxInv...))
			_ = writeV1(append([]byte{0x34}, bytes.Repeat([]byte{0x22}, 64)...))
			blkAnn, _ := proto.Marshal(&core.Inventory{Type: core.Inventory_BLOCK, Ids: [][]byte{ids[2][:]}})
			if writeV1(append([]byte{nileBlockAnnouncement}, blkAnn...)) != nil {
				return
			}
			// Client should immediately request #3 via FETCH_INV_DATA.
			req, err := readV1()
			if err != nil || len(req) == 0 || req[0] != nileFetchInvData {
				return
			}
			b3, _ := proto.Marshal(chain[2])
			_ = writeV1(append([]byte{nileBlockMessage}, b3...))
			// Keep net.Pipe open until the client closes so SetDeadline(zero)
			// on the client side does not observe ErrClosedPipe after reading b3.
			_, _ = readV1()
		}()
		return clientConn, nil
	}

	client := NewNileSyncClient(backend, NileClientConfig{
		Peers:            []string{"live-follow-peer:18888"},
		BatchSize:        10,
		MaxLiveBlocks:    1,
		Dial:             dial,
		DialTimeout:      3 * time.Second,
		HandshakeTimeout: 3 * time.Second,
		IOTimeout:        3 * time.Second,
		RetryDelay:       50 * time.Millisecond,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	client.Wait()
	if err := client.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	snap, err := backend.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	st := client.Status()
	if snap.Head.Number != 3 || snap.Head.ID != ids[2] {
		t.Fatalf("live-followed head mismatch: got #%d %x, want #3 %x (status=%+v)", snap.Head.Number, snap.Head.ID, ids[2], st)
	}
	if st.LiveBlocksApplied != 1 || st.SyncedBlocks != 3 {
		t.Fatalf("unexpected live follow status: %+v", st)
	}
}
