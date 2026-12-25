package p2p

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type genesisOnlyNileView struct {
	genesis [block.HashLen]byte
}

func (v genesisOnlyNileView) Snapshot() (NileChainSnapshot, error) {
	pt := NileChainPoint{Number: 0, ID: v.genesis}
	return NileChainSnapshot{
		Revision:  1,
		GenesisID: v.genesis,
		Lowest:    0,
		Solid:     pt,
		Head:      pt,
	}, nil
}

func (v genesisOnlyNileView) CanonicalID(revision uint64, height int64) ([block.HashLen]byte, bool, error) {
	if revision != 1 {
		return [block.HashLen]byte{}, false, ErrNileViewStale
	}
	if height == 0 {
		return v.genesis, true, nil
	}
	return [block.HashLen]byte{}, false, nil
}

func (v genesisOnlyNileView) CheckRevision(revision uint64) error {
	if revision != 1 {
		return ErrNileViewStale
	}
	return nil
}

func (v genesisOnlyNileView) HasRetainedBlocks(revision uint64, lowest, head int64) (bool, error) {
	if revision != 1 {
		return false, ErrNileViewStale
	}
	return lowest == 0 && head == 0, nil
}

// TestNileLivePeerProbe exercises nilewire + NileInitialSync against a real
// Nile java-tron peer (opt-in via GOTRON_NILE_LIVE_PEER=host:port[,host2:port]).
func TestNileLivePeerProbe(t *testing.T) {
	rawPeers := strings.TrimSpace(os.Getenv("GOTRON_NILE_LIVE_PEER"))
	if rawPeers == "" {
		t.Skip("set GOTRON_NILE_LIVE_PEER=ip:port to probe a live Nile java-tron peer")
	}
	genesisRaw, err := hex.DecodeString(config.NileGenesisID)
	if err != nil {
		t.Fatal(err)
	}
	var genesisID [block.HashLen]byte
	copy(genesisID[:], genesisRaw)

	var lastErr error
	for _, addr := range strings.Split(rawPeers, ",") {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			continue
		}
		if err := probeOneLiveNilePeer(t, addr, genesisID); err == nil {
			return
		} else {
			t.Logf("peer %s failed: %v", addr, err)
			lastErr = err
		}
	}
	t.Fatalf("all Nile peers failed; last error: %v", lastErr)
}

func probeOneLiveNilePeer(t *testing.T, addr string, genesisID [block.HashLen]byte) error {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 8*time.Second)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()

	var nodeID [nilewire.HelloNodeIDSize]byte
	if _, err := rand.Read(nodeID[:]); err != nil {
		return err
	}
	nowMS := time.Now().UnixMilli()
	localHello := nilewire.TransportHello{
		From: nilewire.HelloEndpoint{
			IPv4:   "127.0.0.1",
			Port:   18888,
			NodeID: nodeID,
		},
		NetworkID: config.NileP2PVersion,
		Code:      nilewire.HelloNormal,
		Timestamp: nowMS,
		Version:   1,
	}

	admit := func(peer nilewire.TransportHello) (bool, error) {
		t.Logf("peer %s transport HELLO: ipv4=%q ipv6=%q port=%d network=%d code=%d version=%d ts=%d nodeID=%x",
			addr, peer.From.IPv4, peer.From.IPv6, peer.From.Port, peer.NetworkID, peer.Code, peer.Version, peer.Timestamp, peer.From.NodeID[:8])
		return true, nil
	}
	wire, err := nilewire.NewOutboundTransportWithDeadline(conn, localHello, admit, time.Now().Add(10*time.Second))
	if err != nil {
		return fmt.Errorf("new transport: %w", err)
	}
	peerTransport, err := wire.ExchangeHello()
	if err != nil {
		return fmt.Errorf("transport HELLO: %w", err)
	}
	t.Logf("peer %s transport handshake OK (negotiated peerVersion=%d)", addr, peerTransport.Version)

	view := genesisOnlyNileView{genesis: genesisID}
	source := NileSyncSource{Peer: addr, Connection: 1}
	policy := NileSyncPolicy{MaxHeight: 200_000_000, Timeout: 25 * time.Second}
	initial := NewNileInitialSync(nil)
	ep := NileHelloEndpoint{IPv4: "127.0.0.1", Port: 18888, NodeID: nodeID[:]}
	if err := initial.PrepareLocalHello(source, view, ep, nowMS, policy); err != nil {
		return fmt.Errorf("prepare local app HELLO: %w", err)
	}
	localAppHello, err := initial.TakeLocalHello(source)
	if err != nil {
		return fmt.Errorf("take local app HELLO: %w", err)
	}
	if err := wire.WriteUpperPayloadUntil(localAppHello.Message, time.Now().Add(8*time.Second)); err != nil {
		return fmt.Errorf("write app HELLO: %w", err)
	}
	t.Logf("peer %s sent local P2P_HELLO (%d bytes)", addr, len(localAppHello.Message))

	var appHelloBytes []byte
	for i := 0; i < 8; i++ {
		msg, err := wire.ReadValidatedClassifiedUntil(time.Now().Add(10 * time.Second))
		if err != nil {
			return fmt.Errorf("read post-hello frame #%d: %w", i, err)
		}
		if msg.KeepAlive != nil {
			t.Logf("peer %s transport keepalive %+v", addr, *msg.KeepAlive)
			if msg.KeepAlive.Kind == nilewire.TransportPing {
				_ = wire.WritePongUntil(time.Now().Add(5 * time.Second))
			}
			continue
		}
		if len(msg.UpperPayload) > 0 {
			t.Logf("peer %s upper frame #%d tag=0x%02x len=%d", addr, i, msg.UpperPayload[0], len(msg.UpperPayload))
			if msg.UpperPayload[0] == 0x20 {
				appHelloBytes = msg.UpperPayload
				break
			}
		}
	}
	if len(appHelloBytes) == 0 {
		return fmt.Errorf("did not receive P2P_HELLO (0x20)")
	}
	var decodedHello core.HelloMessage
	if err := proto.Unmarshal(appHelloBytes[1:], &decodedHello); err != nil {
		return fmt.Errorf("unmarshal P2P_HELLO: %w", err)
	}
	t.Logf("peer %s P2P_HELLO: ver=%d nodeType=%d lowest=%d solid=%d head=%d addrLen=%d sigLen=%d codeVer=%q unknownLen=%d fromNodeIDMatch=%t",
		addr, decodedHello.Version, decodedHello.NodeType, decodedHello.LowestBlockNum,
		decodedHello.GetSolidBlockId().GetNumber(), decodedHello.GetHeadBlockId().GetNumber(),
		len(decodedHello.Address), len(decodedHello.Signature), string(decodedHello.CodeVersion),
		len(decodedHello.ProtoReflect().GetUnknown()),
		string(decodedHello.GetFrom().GetNodeId()) == string(peerTransport.From.NodeID[:]))
	if err := checkStaticPeerHelloIdentity(appHelloBytes, peerTransport.From.NodeID); err != nil {
		t.Logf("peer %s checkStaticPeerHelloIdentity diagnostic: %v", addr, err)
	}

	summary, err := initial.ReceivePeerHello(source, appHelloBytes)
	if err != nil {
		return fmt.Errorf("ReceivePeerHello: %w", err)
	}
	if err := wire.WriteUpperPayloadUntil(summary.Message, time.Now().Add(8*time.Second)); err != nil {
		return fmt.Errorf("write SYNC_BLOCK_CHAIN: %w", err)
	}
	t.Logf("peer %s sent SYNC_BLOCK_CHAIN (%d bytes)", addr, len(summary.Message))

	var invBytes []byte
	for i := 0; i < 16; i++ {
		msg, err := wire.ReadValidatedClassifiedUntil(time.Now().Add(10 * time.Second))
		if err != nil {
			return fmt.Errorf("read inventory frame #%d: %w", i, err)
		}
		if msg.KeepAlive != nil {
			if msg.KeepAlive.Kind == nilewire.TransportPing {
				_ = wire.WritePongUntil(time.Now().Add(5 * time.Second))
			}
			continue
		}
		t.Logf("peer %s awaiting inventory got tag=0x%02x len=%d", addr, msg.UpperPayload[0], len(msg.UpperPayload))
		if msg.UpperPayload[0] == nileBlockChainInventory {
			invBytes = msg.UpperPayload
			break
		}
	}
	if len(invBytes) == 0 {
		return fmt.Errorf("did not receive BLOCK_CHAIN_INVENTORY (0x09)")
	}
	if err := initial.ReceiveInventory(source, invBytes); err != nil {
		return fmt.Errorf("ReceiveInventory: %w", err)
	}
	fetchReq, err := initial.BeginBatchedFetch(source, NileFetchLimits{MaxBlocks: 5})
	if err != nil {
		return fmt.Errorf("BeginBatchedFetch: %w", err)
	}
	if err := wire.WriteUpperPayloadUntil(fetchReq.Message, time.Now().Add(8*time.Second)); err != nil {
		return fmt.Errorf("write FETCH_INV_DATA: %w", err)
	}
	t.Logf("peer %s sent FETCH_INV_DATA requesting %d blocks (deferred=%d remaining=%d)",
		addr, fetchReq.Requested, fetchReq.DeferredIDs, fetchReq.InventoryRemaining)

	for received := 0; received < fetchReq.Requested; {
		msg, err := wire.ReadValidatedClassifiedUntil(time.Now().Add(12 * time.Second))
		if err != nil {
			return fmt.Errorf("read block frame (%d/%d): %w", received, fetchReq.Requested, err)
		}
		if msg.KeepAlive != nil {
			if msg.KeepAlive.Kind == nilewire.TransportPing {
				_ = wire.WritePongUntil(time.Now().Add(5 * time.Second))
			}
			continue
		}
		if msg.UpperPayload[0] != nileBlockMessage {
			t.Logf("peer %s skipping unrelated upper tag=0x%02x len=%d while fetching blocks", addr, msg.UpperPayload[0], len(msg.UpperPayload))
			continue
		}
		if err := initial.ReceiveBlock(source, msg.UpperPayload); err != nil {
			return fmt.Errorf("ReceiveBlock: %w", err)
		}
		received++
	}
	batch, err := initial.TakeFetchedBlocks(source)
	if err != nil {
		return fmt.Errorf("TakeFetchedBlocks: %w", err)
	}
	for _, blk := range batch.Blocks {
		t.Logf("LIVE DOWNLOADED NILE BLOCK #%d id=%x (%d bytes)", blk.Number, blk.ID, len(blk.Payload))
	}
	return nil
}
