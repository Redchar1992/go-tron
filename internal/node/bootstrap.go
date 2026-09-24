package node

import (
	"bytes"
	"fmt"
	"sort"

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

// chainBlockPrefix stores every accepted block body by its content id.  Unlike the
// pre-apply journal below, these entries survive a clean checkpoint so a restart can
// rebuild the retained canonical ancestry instead of reducing KhaosDB to a single head.
// Keeping the block bytes separate from state/head lets an unclean restart replay only
// journal entries above the last durable head.
var chainBlockPrefix = []byte("meta/chain/blocks/")

// chainJournalPrefix stores accepted block bytes until their state/head pair reaches a
// clean durable checkpoint. A crash leaves these entries for startup replay; stale entries
// at or below the durable head are harmless and are compacted on the next clean stop.
var chainJournalPrefix = []byte("meta/chain/journal/")

var deterministicProto = proto.MarshalOptions{Deterministic: true}

func persistChainRoot(store db.KV, root *core.Block) error {
	encoded, err := deterministicProto.Marshal(root)
	if err != nil {
		return fmt.Errorf("node: marshal chain root: %w", err)
	}
	id, err := block.ID(root)
	if err != nil {
		return fmt.Errorf("node: chain root id: %w", err)
	}
	mutations := []db.Mutation{
		{Key: chainRootKey, Value: encoded},
		{Key: storedBlockKey(id), Value: encoded},
	}
	if atomic, ok := store.(db.AtomicKV); ok {
		return atomic.Apply(mutations)
	}
	if err := store.Put(mutations[0].Key, mutations[0].Value); err != nil {
		return err
	}
	return store.Put(mutations[1].Key, mutations[1].Value)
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

func storedBlockKey(id []byte) []byte {
	key := append([]byte(nil), chainBlockPrefix...)
	return append(key, id...)
}

func loadStoredBlock(store db.KV, id []byte) (*core.Block, error) {
	encoded, err := store.Get(storedBlockKey(id))
	if err != nil {
		return nil, err
	}
	b := new(core.Block)
	if err := proto.Unmarshal(encoded, b); err != nil {
		return nil, fmt.Errorf("node: decode stored block %x: %w", id, err)
	}
	if err := validateBlock(b); err != nil {
		return nil, fmt.Errorf("node: stored block %x: %w", id, err)
	}
	got, err := block.ID(b)
	if err != nil {
		return nil, fmt.Errorf("node: stored block %x id: %w", id, err)
	}
	if !bytes.Equal(got, id) {
		return nil, fmt.Errorf("node: stored block key %x does not match encoded id %x", id, got)
	}
	return b, nil
}

// loadCanonicalBlocks follows the persisted head's parent links back to the persisted
// root.  The boolean reports whether a block-store ancestry was available; old databases
// created before block retention return false and keep their previous head-only behavior.
func loadCanonicalBlocks(store db.KV, root, head *core.Block) ([]*core.Block, bool, error) {
	rootID, err := block.ID(root)
	if err != nil {
		return nil, false, err
	}
	headID, err := block.ID(head)
	if err != nil {
		return nil, false, err
	}
	if bytes.Equal(rootID, headID) {
		return nil, true, nil
	}
	if _, err := store.Get(storedBlockKey(headID)); err != nil {
		if err == db.ErrNotFound {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("node: inspect persisted head block: %w", err)
	}

	var reverse []*core.Block
	current := head
	currentID := headID
	for {
		if bytes.Equal(currentID, rootID) {
			break
		}
		reverse = append(reverse, current)
		parentID := block.ParentHash(current)
		if len(parentID) != block.HashLen {
			return nil, true, fmt.Errorf("node: persisted canonical block %x has invalid parent id", currentID)
		}
		parent, err := loadStoredBlock(store, parentID)
		if err != nil {
			return nil, true, fmt.Errorf("node: load persisted parent %x of %x: %w", parentID, currentID, err)
		}
		parentNum := block.Number(parent)
		currentNum := block.Number(current)
		if currentNum != parentNum+1 {
			return nil, true, fmt.Errorf("node: persisted canonical height gap %d -> %d", parentNum, currentNum)
		}
		current, currentID = parent, parentID
	}

	chain := make([]*core.Block, len(reverse))
	for i := range reverse {
		chain[len(reverse)-1-i] = reverse[i]
	}
	return chain, true, nil
}

func journalKey(id []byte) []byte {
	key := append([]byte(nil), chainJournalPrefix...)
	return append(key, id...)
}

func persistJournalBlock(store db.KV, b *core.Block) error {
	id, err := block.ID(b)
	if err != nil {
		return fmt.Errorf("node: journal block id: %w", err)
	}
	encoded, err := deterministicProto.Marshal(b)
	if err != nil {
		return fmt.Errorf("node: marshal journal block: %w", err)
	}
	// Journal and retained block storage intentionally share one durable batch when the
	// backend supports it. A crash therefore leaves both the replay source and the historical
	// lookup body visible together, rather than exposing a half-written ancestry entry.
	mutations := []db.Mutation{
		{Key: journalKey(id), Value: encoded},
		{Key: storedBlockKey(id), Value: encoded},
	}
	if atomic, ok := store.(db.AtomicKV); ok {
		return atomic.Apply(mutations)
	}
	if err := store.Put(mutations[0].Key, mutations[0].Value); err != nil {
		return err
	}
	return store.Put(mutations[1].Key, mutations[1].Value)
}

func loadJournalBlocks(store db.KV) ([]*core.Block, error) {
	pairs, err := store.Scan(chainJournalPrefix)
	if err != nil {
		return nil, fmt.Errorf("node: scan block journal: %w", err)
	}
	blocks := make([]*core.Block, 0, len(pairs))
	for _, pair := range pairs {
		b := new(core.Block)
		if err := proto.Unmarshal(pair.Value, b); err != nil {
			return nil, fmt.Errorf("node: decode journal block %x: %w", pair.Key, err)
		}
		if err := validateBlock(b); err != nil {
			return nil, fmt.Errorf("node: journal block %x: %w", pair.Key, err)
		}
		blocks = append(blocks, b)
	}
	sort.SliceStable(blocks, func(i, j int) bool {
		ni, nj := block.Number(blocks[i]), block.Number(blocks[j])
		if ni != nj {
			return ni < nj
		}
		idi, _ := block.ID(blocks[i])
		idj, _ := block.ID(blocks[j])
		return bytes.Compare(idi, idj) < 0
	})
	return blocks, nil
}

func journalDeleteMutations(store db.KV) ([]db.Mutation, error) {
	pairs, err := store.Scan(chainJournalPrefix)
	if err != nil {
		return nil, err
	}
	deletes := make([]db.Mutation, len(pairs))
	for i, pair := range pairs {
		deletes[i] = db.Mutation{Key: append([]byte(nil), pair.Key...), Delete: true}
	}
	return deletes, nil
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
		canonical, available, err := loadCanonicalBlocks(n.committed, root, head)
		if err != nil {
			return err
		}
		if available {
			if err := n.manager.Start(root); err != nil {
				return fmt.Errorf("node: restore chain root: %w", err)
			}
			if err := n.manager.RestoreCanonical(canonical); err != nil {
				return fmt.Errorf("node: restore canonical ancestry: %w", err)
			}
		} else if err := n.manager.Start(head); err != nil {
			// Databases written before retained block storage only have a durable head. Keep
			// that compatibility path so the next accepted block still links correctly.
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
