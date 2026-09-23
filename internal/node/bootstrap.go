package node

import (
	"bytes"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// chainRootKey stores the serialized block used to seed the in-memory fork tree.
// State itself lives in the normal state-store prefixes; keeping the root block here
// lets a process restart reconstruct Manager without trusting an external RPC.
var chainRootKey = []byte("meta/chain/root")

// chainHeadKey stores the latest cleanly persisted canonical head. The root marker remains
// the configured genesis identity; keeping both lets bootstrap validate genesis while restoring
// durable state at a later head.
var chainHeadKey = []byte("meta/chain/head")

var deterministicProto = proto.MarshalOptions{Deterministic: true}

func persistChainRoot(store db.KV, root *core.Block) error {
	encoded, err := deterministicProto.Marshal(root)
	if err != nil {
		return fmt.Errorf("node: marshal chain root: %w", err)
	}
	return store.Put(chainRootKey, encoded)
}

func loadChainRoot(store db.KV) (*core.Block, error) {
	return loadPersistedBlock(store, chainRootKey, "chain root")
}

func loadChainHead(store db.KV) (*core.Block, error) {
	return loadPersistedBlock(store, chainHeadKey, "chain head")
}

func loadPersistedBlock(store db.KV, key []byte, name string) (*core.Block, error) {
	encoded, err := store.Get(key)
	if err != nil {
		if err == db.ErrNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("node: read %s: %w", name, err)
	}
	stored := new(core.Block)
	if err := proto.Unmarshal(encoded, stored); err != nil {
		return nil, fmt.Errorf("node: decode %s: %w", name, err)
	}
	if stored.GetBlockHeader() == nil || stored.GetBlockHeader().GetRawData() == nil {
		return nil, fmt.Errorf("node: persisted %s has no header", name)
	}
	if err := validateBlock(stored); err != nil {
		return nil, fmt.Errorf("node: persisted %s: %w", name, err)
	}
	if _, err := block.ID(stored); err != nil {
		return nil, fmt.Errorf("node: persisted %s id: %w", name, err)
	}
	return stored, nil
}

func persistChainHead(store db.KV, head *core.Block) error {
	encoded, err := deterministicProto.Marshal(head)
	if err != nil {
		return fmt.Errorf("node: marshal chain head: %w", err)
	}
	return store.Put(chainHeadKey, encoded)
}

// bootstrapChain initializes a configured fresh chain or restores the persisted canonical head.
// It intentionally does not pretend to recover an uncommitted head: Manager's revoking
// sessions are still memory-only until clean shutdown commits them. The root marker remains
// the durable genesis identity, while the head marker points at the latest cleanly persisted tip.
func (n *Node) bootstrapChain() error {
	root, err := loadChainRoot(n.committed)
	if err != nil {
		return err
	}
	if root != nil {
		if n.cfg.Genesis != nil {
			expected, err := n.cfg.Genesis.Block()
			if err != nil {
				return fmt.Errorf("node: build configured genesis for verification: %w", err)
			}
			gotID, err := block.ID(root)
			if err != nil {
				return err
			}
			wantID, err := block.ID(expected)
			if err != nil {
				return err
			}
			if !bytes.Equal(gotID, wantID) {
				return fmt.Errorf("node: configured genesis does not match persisted chain root (got %x want %x)", gotID, wantID)
			}
		}
		head, err := loadChainHead(n.committed)
		if err != nil {
			return err
		}
		if head == nil {
			head = root // backward-compatible with databases created before head persistence
		}
		if err := n.manager.Start(head); err != nil {
			return fmt.Errorf("node: restore chain head: %w", err)
		}
		n.log.Info("node: restored durable head", "number", block.Number(head), "id", fmt.Sprintf("%x", mustBlockID(head)))
		return nil
	}

	if n.cfg.Genesis == nil {
		n.log.Warn("node: no genesis configured; chain manager awaits bootstrap")
		return nil
	}
	if err := n.manager.InitGenesis(n.cfg.Genesis); err != nil {
		return fmt.Errorf("node: initialize genesis: %w", err)
	}
	root = n.manager.Head().Block
	if err := persistChainRoot(n.committed, root); err != nil {
		return fmt.Errorf("node: persist chain root: %w", err)
	}
	if err := persistChainHead(n.committed, root); err != nil {
		return fmt.Errorf("node: persist chain head: %w", err)
	}
	n.log.Info("node: initialized genesis", "number", block.Number(root), "id", fmt.Sprintf("%x", mustBlockID(root)))
	return nil
}

func mustBlockID(b *core.Block) []byte {
	id, _ := block.ID(b)
	return id
}

// GenesisRootKey is exposed for tooling that needs to inspect the durable chain marker.
// Callers should treat the key as opaque and use loadChainRoot through Node startup.
func GenesisRootKey() []byte { return append([]byte(nil), chainRootKey...) }

// ChainHeadKey is exposed for tooling that inspects the durable canonical head marker.
func ChainHeadKey() []byte { return append([]byte(nil), chainHeadKey...) }
