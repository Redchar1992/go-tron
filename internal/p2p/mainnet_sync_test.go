package p2p_test

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type mainnetMemView struct {
	rev   uint64
	ids   map[int64][block.HashLen]byte
	solid int64
	head  int64
}

func (v *mainnetMemView) Snapshot() (p2p.NileChainSnapshot, error) {
	return p2p.NileChainSnapshot{
		Revision:  v.rev,
		GenesisID: v.ids[0],
		Lowest:    0,
		Solid:     p2p.NileChainPoint{Number: v.solid, ID: v.ids[v.solid]},
		Head:      p2p.NileChainPoint{Number: v.head, ID: v.ids[v.head]},
	}, nil
}

func (v *mainnetMemView) CanonicalID(rev uint64, height int64) ([block.HashLen]byte, bool, error) {
	if rev != v.rev {
		return [block.HashLen]byte{}, false, p2p.ErrNileViewStale
	}
	id, ok := v.ids[height]
	return id, ok, nil
}

func (v *mainnetMemView) CheckRevision(rev uint64) error {
	if rev != v.rev {
		return p2p.ErrNileViewStale
	}
	return nil
}

func (v *mainnetMemView) HasRetainedBlocks(rev uint64, lowest, head int64) (bool, error) {
	if rev != v.rev {
		return false, p2p.ErrNileViewStale
	}
	for h := lowest; h <= head; h++ {
		if _, ok := v.ids[h]; !ok {
			return false, nil
		}
	}
	return true, nil
}

func mainnetBlockID(h int64, fill byte) [block.HashLen]byte {
	var id [block.HashLen]byte
	if h == 0 {
		raw, _ := hex.DecodeString(config.MainnetGenesisID)
		copy(id[:], raw)
		return id
	}
	binary.BigEndian.PutUint64(id[:8], uint64(h))
	for i := 8; i < block.HashLen; i++ {
		id[i] = fill
	}
	return id
}

func TestMainnetHelloAndInitialSync(t *testing.T) {
	net := p2p.MainnetSyncNetwork()
	ids := map[int64][block.HashLen]byte{
		0: mainnetBlockID(0, 0),
		1: mainnetBlockID(1, 0xaa),
		2: mainnetBlockID(2, 0xbb),
		3: mainnetBlockID(3, 0xcc),
		4: mainnetBlockID(4, 0xdd),
	}
	view := &mainnetMemView{rev: 1, ids: ids, solid: 1, head: 2}

	now := time.Unix(1_700_000_000, 0)
	syncer := p2p.NewInitialSyncForNetwork(func() time.Time { return now }, net)
	src := p2p.NileSyncSource{Peer: "3.225.171.164:18888", Connection: 1}
	policy := p2p.NileSyncPolicy{MaxHeight: 100, Timeout: 10 * time.Second}
	ep := p2p.NileHelloEndpoint{IPv4: "127.0.0.1", Port: 18888, NodeID: make([]byte, 64)}

	if err := syncer.PrepareLocalHello(src, view, ep, now.UnixMilli(), policy); err != nil {
		t.Fatalf("PrepareLocalHello(mainnet): %v", err)
	}
	localHello, err := syncer.TakeLocalHello(src)
	if err != nil {
		t.Fatalf("TakeLocalHello(mainnet): %v", err)
	}

	// Local HELLO must pass Mainnet inspection and be rejected by Nile inspection.
	claims, err := p2p.InspectPeerHello(localHello.Message, net)
	if err != nil {
		t.Fatalf("InspectPeerHello(mainnet): %v", err)
	}
	if claims.Head.Number != 2 || claims.Solid.Number != 1 {
		t.Fatalf("unexpected local mainnet claims: %+v", claims)
	}
	if _, err := p2p.InspectNileHello(localHello.Message); err == nil {
		t.Fatal("Nile inspector unexpectedly accepted a Mainnet P2P_HELLO")
	}

	// Peer advertises Mainnet head #4, solid #2.
	id0, id2, id4 := ids[0], ids[2], ids[4]
	peerHelloMsg, err := proto.Marshal(&core.HelloMessage{
		Version:        config.MainnetP2PVersion,
		Timestamp:      now.UnixMilli(),
		GenesisBlockId: &core.HelloMessage_BlockId{Hash: id0[:]},
		SolidBlockId:   &core.HelloMessage_BlockId{Hash: id2[:], Number: 2},
		HeadBlockId:    &core.HelloMessage_BlockId{Hash: id4[:], Number: 4},
		LowestBlockNum: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	peerFrame := append([]byte{0x20}, peerHelloMsg...)
	summary, err := syncer.ReceivePeerHello(src, peerFrame)
	if err != nil {
		t.Fatalf("ReceivePeerHello(mainnet): %v", err)
	}
	if len(summary.Message) < 2 || summary.Message[0] != 0x08 {
		t.Fatalf("unexpected summary frame tag: %x (want 0x08 SYNC_BLOCK_CHAIN)", summary.Message[0])
	}
}

// TestMainnetLivePeerHandshakeProbe performs a read-only transport + application
// P2P_HELLO handshake against live TRON Mainnet seed peers when GOTRON_MAINNET_PROBE=1.
func TestMainnetLivePeerHandshakeProbe(t *testing.T) {
	if os.Getenv("GOTRON_MAINNET_PROBE") != "1" {
		t.Skip("set GOTRON_MAINNET_PROBE=1 to probe live TRON Mainnet seed peers")
	}
	cfg, err := config.Load("../../configs/mainnet-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	netSpec := p2p.MainnetSyncNetwork()
	ids := map[int64][block.HashLen]byte{0: mainnetBlockID(0, 0)}
	view := &mainnetMemView{rev: 1, ids: ids, solid: 0, head: 0}
	var nodeID [nilewire.HelloNodeIDSize]byte
	for i := range nodeID {
		nodeID[i] = byte(i + 1)
	}

	var peers []string
	if raw := os.Getenv("GOTRON_MAINNET_PEERS"); raw != "" {
		peers = strings.Split(raw, ",")
	} else {
		// Automatically walk configured official TRON DNS discovery trees first,
		// mirroring NileSyncClient.run(), then fall back to static seed peers.
		for _, treeURL := range cfg.Net.DNSTrees {
			dctx, dcancel := context.WithTimeout(context.Background(), 12*time.Second)
			res, derr := p2p.DiscoverDNSTreePeers(dctx, treeURL, p2p.DNSDiscoveryOptions{
				MaxNodes:   16,
				MaxQueries: 48,
				MaxPerIP:   2,
			})
			dcancel()
			if derr != nil {
				t.Logf("DNS tree %s failed: %v", treeURL, derr)
				continue
			}
			t.Logf("DNS tree %s (seq=%d, queries=%d) discovered %d diverse Mainnet peers",
				res.Domain, res.Seq, res.Queries, len(res.Peers))
			peers = append(peers, res.Peers...)
		}
		peers = append(peers, cfg.Net.Peers...)
	}
	var lastErr error
	for _, peerAddr := range peers {
		peerAddr = strings.TrimSpace(peerAddr)
		if peerAddr == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		conn, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", peerAddr)
		cancel()
		if err != nil {
			lastErr = err
			t.Logf("peer %s dial failed: %v", peerAddr, err)
			continue
		}
		func() {
			defer conn.Close()
			nowMS := time.Now().UnixMilli()
			localTransport := nilewire.TransportHello{
				From:      nilewire.HelloEndpoint{IPv4: "127.0.0.1", Port: 18888, NodeID: nodeID},
				NetworkID: netSpec.P2PVersion,
				Code:      nilewire.HelloNormal,
				Timestamp: nowMS,
				Version:   1,
			}
			wire, err := nilewire.NewOutboundTransportWithDeadline(conn, localTransport, func(h nilewire.TransportHello) (bool, error) {
				return h.From.NodeID != nodeID, nil
			}, time.Now().Add(6*time.Second))
			if err != nil {
				lastErr = err
				t.Logf("peer %s init transport: %v", peerAddr, err)
				return
			}
			peerTransport, err := wire.ExchangeHello()
			if err != nil {
				lastErr = err
				t.Logf("peer %s transport HELLO: %v", peerAddr, err)
				return
			}
			syncer := p2p.NewInitialSyncForNetwork(nil, netSpec)
			src := p2p.NileSyncSource{Peer: peerAddr, Connection: 1}
			ep := p2p.NileHelloEndpoint{IPv4: "127.0.0.1", Port: 18888, NodeID: nodeID[:]}
			if err := syncer.PrepareLocalHello(src, view, ep, nowMS, p2p.NileSyncPolicy{MaxHeight: 200_000_000, Timeout: 10 * time.Second}); err != nil {
				lastErr = err
				return
			}
			lh, err := syncer.TakeLocalHello(src)
			if err != nil {
				lastErr = err
				return
			}
			if err := wire.WriteUpperPayloadUntil(lh.Message, time.Now().Add(5*time.Second)); err != nil {
				lastErr = err
				t.Logf("peer %s write P2P_HELLO: %v", peerAddr, err)
				return
			}
			deadline := time.Now().Add(6 * time.Second)
			for i := 0; i < 64; i++ {
				frame, err := wire.ReadValidatedClassifiedUntil(deadline)
				if err != nil {
					lastErr = err
					t.Logf("peer %s read P2P_HELLO: %v", peerAddr, err)
					return
				}
				if frame.KeepAlive != nil && frame.KeepAlive.Kind == nilewire.TransportPing {
					_ = wire.WritePongUntil(time.Now().Add(2 * time.Second))
					continue
				}
				if len(frame.UpperPayload) > 0 && frame.UpperPayload[0] == 0x20 {
					claims, err := p2p.InspectPeerHello(frame.UpperPayload, netSpec)
					if err != nil {
						t.Fatalf("peer %s InspectPeerHello(mainnet) failed: %v", peerAddr, err)
					}
					t.Logf("LIVE MAINNET P2P HANDSHAKE OK! peer=%s wireVer=%d head=#%d solid=#%d lowest=#%d headID=%s",
						peerAddr, peerTransport.Version, claims.Head.Number, claims.Solid.Number, claims.Lowest, claims.Head.ID)
					lastErr = nil
					return
				}
			}
		}()
		if lastErr == nil {
			return
		}
	}
	t.Fatalf("no Mainnet seed peer completed P2P_HELLO handshake; last error: %v", lastErr)
}
