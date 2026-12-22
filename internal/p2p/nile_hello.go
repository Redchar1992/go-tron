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

// InspectNileHello checks the chain claims in java-tron's P2P_HELLO (0x20
// followed by protocol.HelloMessage). This does not authenticate the peer,
// establish a session or check its solid ID against our canonical history.
func InspectNileHello(message []byte) (*PeerChain, error) {
	if len(message) < 2 || len(message) > NileHelloLimit || message[0] != 0x20 {
		return nil, fmt.Errorf("nile: expected one P2P_HELLO message (2..%d bytes)", NileHelloLimit)
	}
	var hello core.HelloMessage
	if err := proto.Unmarshal(message[1:], &hello); err != nil {
		return nil, fmt.Errorf("nile: decode P2P_HELLO: %w", err)
	}
	if hello.Version != config.NileP2PVersion {
		return nil, fmt.Errorf("nile: incompatible peer version %d", hello.Version)
	}
	if len(hello.Address) > 200 || len(hello.Signature) > 200 || len(hello.CodeVersion) > 200 {
		return nil, fmt.Errorf("nile: oversized hello address, signature or code version")
	}
	genesis := hello.GenesisBlockId
	if genesis == nil || genesis.Number != 0 || hex.EncodeToString(genesis.Hash) != config.NileGenesisID {
		return nil, fmt.Errorf("nile: incompatible peer genesis")
	}
	solid, err := advertisedBlock("solid", hello.SolidBlockId)
	if err != nil {
		return nil, err
	}
	head, err := advertisedBlock("head", hello.HeadBlockId)
	if err != nil {
		return nil, err
	}
	if solid.Number > head.Number || (solid.Number == head.Number && solid.ID != head.ID) {
		return nil, fmt.Errorf("nile: peer solid conflicts with head")
	}
	if hello.LowestBlockNum < 0 || hello.LowestBlockNum > head.Number {
		return nil, fmt.Errorf("nile: invalid peer lowest block %d", hello.LowestBlockNum)
	}
	return &PeerChain{Lowest: hello.LowestBlockNum, Solid: solid, Head: head}, nil
}

func advertisedBlock(name string, id *core.HelloMessage_BlockId) (PeerBlock, error) {
	if id == nil || id.Number < 0 || len(id.Hash) != block.HashLen || block.NumberFromID(id.Hash) != id.Number {
		return PeerBlock{}, fmt.Errorf("nile: invalid peer %s block ID or height", name)
	}
	b := PeerBlock{Number: id.Number, ID: hex.EncodeToString(id.Hash)}
	if b.Number == 0 && b.ID != config.NileGenesisID {
		return PeerBlock{}, fmt.Errorf("nile: peer %s at height zero is not genesis", name)
	}
	return b, nil
}
