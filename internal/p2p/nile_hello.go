package p2p

import (
	"encoding/hex"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// NileHelloLimit is a local bound on a single, already deframed message,
// including the type byte. It is not a negotiated transport limit.
const NileHelloLimit = 16 << 10

// PeerBlock and PeerChain describe untrusted advertisements. They are not
// suitable for advancing local head, solid, or a durable download cursor.
type PeerBlock struct {
	Number int64  `json:"number"`
	ID     string `json:"blockID"`
}

type PeerChain struct {
	Lowest int64     `json:"lowestBlockNum"`
	Solid  PeerBlock `json:"solid"`
	Head   PeerBlock `json:"head"`
}

// SyncNetwork identifies the TRON P2P network version and block-0 genesis ID
// expected during java-tron P2P handshake and initial sync.
type SyncNetwork struct {
	Name       string
	P2PVersion int32
	GenesisID  string
}

// NileSyncNetwork returns the pinned TRON Nile testnet P2P parameters.
func NileSyncNetwork() SyncNetwork {
	return SyncNetwork{
		Name:       "nile",
		P2PVersion: config.NileP2PVersion,
		GenesisID:  config.NileGenesisID,
	}
}

// MainnetSyncNetwork returns the pinned TRON Mainnet P2P parameters.
func MainnetSyncNetwork() SyncNetwork {
	return SyncNetwork{
		Name:       "mainnet",
		P2PVersion: config.MainnetP2PVersion,
		GenesisID:  config.MainnetGenesisID,
	}
}

// SyncNetworkForIdentity derives a SyncNetwork from a verified config.Identity.
func SyncNetworkForIdentity(id *config.Identity) (SyncNetwork, error) {
	if id == nil {
		return SyncNetwork{}, fmt.Errorf("p2p: explicit network identity required")
	}
	switch id.Network {
	case "mainnet":
		return MainnetSyncNetwork(), nil
	case "nile":
		return NileSyncNetwork(), nil
	default:
		return SyncNetwork{}, fmt.Errorf("p2p: unsupported sync network %q", id.Network)
	}
}

func (n SyncNetwork) withDefaults() SyncNetwork {
	if n.P2PVersion == 0 && n.GenesisID == "" {
		return NileSyncNetwork()
	}
	if n.Name == "" {
		n.Name = "tron"
	}
	return n
}

// InspectNileHello checks the chain claims in java-tron's P2P_HELLO (0x20
// followed by protocol.HelloMessage) against the Nile network parameters.
// This does not authenticate the peer, establish a session or check its solid
// ID against our canonical history.
func InspectNileHello(message []byte) (*PeerChain, error) {
	return InspectPeerHello(message, NileSyncNetwork())
}

// InspectPeerHello checks java-tron's P2P_HELLO (0x20 + HelloMessage) against
// the supplied TRON network parameters (Nile or Mainnet).
func InspectPeerHello(message []byte, net SyncNetwork) (*PeerChain, error) {
	net = net.withDefaults()
	if len(message) < 2 || len(message) > NileHelloLimit || message[0] != 0x20 {
		return nil, fmt.Errorf("%s: expected one P2P_HELLO message (2..%d bytes)", net.Name, NileHelloLimit)
	}
	var hello core.HelloMessage
	if err := proto.Unmarshal(message[1:], &hello); err != nil {
		return nil, fmt.Errorf("%s: decode P2P_HELLO: %w", net.Name, err)
	}
	if hello.Version != net.P2PVersion {
		return nil, fmt.Errorf("%s: incompatible peer version %d", net.Name, hello.Version)
	}
	if len(hello.Address) > 200 || len(hello.Signature) > 200 || len(hello.CodeVersion) > 200 {
		return nil, fmt.Errorf("%s: oversized hello address, signature or code version", net.Name)
	}
	genesis := hello.GenesisBlockId
	if genesis == nil || genesis.Number != 0 || hex.EncodeToString(genesis.Hash) != net.GenesisID {
		return nil, fmt.Errorf("%s: incompatible peer genesis", net.Name)
	}
	solid, err := advertisedBlockFor("solid", hello.SolidBlockId, net)
	if err != nil {
		return nil, err
	}
	head, err := advertisedBlockFor("head", hello.HeadBlockId, net)
	if err != nil {
		return nil, err
	}
	if solid.Number > head.Number || (solid.Number == head.Number && solid.ID != head.ID) {
		return nil, fmt.Errorf("%s: peer solid conflicts with head", net.Name)
	}
	if hello.LowestBlockNum < 0 || hello.LowestBlockNum > head.Number {
		return nil, fmt.Errorf("%s: invalid peer lowest block %d", net.Name, hello.LowestBlockNum)
	}
	return &PeerChain{Lowest: hello.LowestBlockNum, Solid: solid, Head: head}, nil
}

func advertisedBlockFor(name string, id *core.HelloMessage_BlockId, net SyncNetwork) (PeerBlock, error) {
	if id == nil || id.Number < 0 || len(id.Hash) != block.HashLen || block.NumberFromID(id.Hash) != id.Number {
		return PeerBlock{}, fmt.Errorf("%s: invalid peer %s block ID or height", net.Name, name)
	}
	b := PeerBlock{Number: id.Number, ID: hex.EncodeToString(id.Hash)}
	if b.Number == 0 && b.ID != net.GenesisID {
		return PeerBlock{}, fmt.Errorf("%s: peer %s at height zero is not genesis", net.Name, name)
	}
	return b, nil
}
