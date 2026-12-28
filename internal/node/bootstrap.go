package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/consensus"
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

// chainBlockPrefix retains accepted block bodies by ID, including those once
// canonical but later replaced. Retention by itself is not a recovery decision.
var chainBlockPrefix = []byte("meta/chain/blocks/")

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
		if errors.Is(err, db.ErrNotFound) {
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
	if b.GetBlockHeader().GetRawData() == nil {
		return nil, fmt.Errorf("node: stored block %x has no header", id)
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

// loadCanonicalBlocks follows the committed head's links back to genesis.
// An explicitly anchored pre-retention checkpoint may lack bodies; that
// fallback is not available to a checkpoint claiming local coverage.
func loadCanonicalBlocks(store db.KV, base *committedBoundary) ([]*core.Block, bool, error) {
	chain, ok, _, err := readCanonicalBlocks(store, base, true)
	return chain, ok, err
}

// A Nile import can reopen at the checked committed tip. Verify all links,
// clocks, bodies and index rows but avoid holding the entire suffix in RAM.
func readCanonicalBlocks(store db.KV, base *committedBoundary, keep bool) ([]*core.Block, bool, map[int64][block.HashLen]byte, error) {
	root, err := loadStoredBlock(store, base.rootID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, false, nil, fmt.Errorf("node: load retained chain root %x: %w", base.rootID, err)
	}
	if root != nil && !proto.Equal(root, base.root) {
		return nil, false, nil, fmt.Errorf("node: retained chain root %x differs from committed genesis", base.rootID)
	}
	if bytes.Equal(base.rootID, base.headID) {
		return nil, true, nil, nil
	}
	suffixBaseID := base.rootID
	suffixBaseBlock := base.root
	if len(base.importID) == block.HashLen && base.importBlock != nil {
		if bytes.Equal(base.importID, base.headID) {
			if !proto.Equal(base.importBlock, base.head) {
				return nil, false, nil, fmt.Errorf("node: imported snapshot anchor %x differs from persisted head", base.importID)
			}
			var ids map[int64][block.HashLen]byte
			if !keep {
				ids = map[int64][block.HashLen]byte{block.Number(base.importBlock): [block.HashLen]byte(base.importID)}
			}
			return nil, true, ids, nil
		}
		suffixBaseID = base.importID
		suffixBaseBlock = base.importBlock
	}
	have, err := store.Has(storedBlockKey(base.headID))
	if err != nil {
		return nil, false, nil, fmt.Errorf("node: inspect persisted head block: %w", err)
	}
	if !have {
		if base.indexed {
			return nil, false, nil, fmt.Errorf("node: indexed checkpoint is missing retained head %x", base.headID)
		}
		return nil, false, nil, nil
	}
	var verifiedIDs map[int64][block.HashLen]byte
	if !keep {
		verifiedIDs = make(map[int64][block.HashLen]byte)
		verifiedIDs[block.Number(suffixBaseBlock)] = [block.HashLen]byte(suffixBaseID)
	}
	var newer *core.Block
	checkClock := func(parent *core.Block) error {
		parentTS := parent.GetBlockHeader().GetRawData().GetTimestamp()
		childTS := newer.GetBlockHeader().GetRawData().GetTimestamp()
		if childTS <= parentTS {
			return fmt.Errorf("node: canonical block %d timestamp %d <= parent %d timestamp %d: %w",
				block.Number(newer), childTS, block.Number(parent), parentTS, consensus.ErrTimestampInvalid)
		}
		return nil
	}
	chain, err := loadStoredSuffix(store, suffixBaseID, base.headID, keep, func(id []byte, current *core.Block) error {
		if newer != nil {
			if err := checkClock(current); err != nil {
				return err
			}
		}
		newer = current
		if verifiedIDs != nil {
			verifiedIDs[block.Number(current)] = [block.HashLen]byte(id)
		}
		if bytes.Equal(id, base.headID) {
			if !proto.Equal(current, base.head) {
				return fmt.Errorf("node: persisted head %x differs from retained body", base.headID)
			}
			return nil // its index was checked on the committed head record
		}
		if base.indexed {
			return checkCommittedBlockIndex(store, "ancestor", id, current)
		}
		return nil // an explicitly unindexed legacy checkpoint remains read-only
	})
	if err != nil {
		return nil, true, nil, err
	}
	if err := checkClock(suffixBaseBlock); err != nil {
		return nil, true, nil, err
	}
	return chain, true, verifiedIDs, nil
}

// Follow full IDs, validating retained bodies and decreasing height at
// every step. Never sort candidate rows or accept an equal-height substitute.
// If supplied, visit sees each validated body once, from tip towards (but
// excluding) base, before that body can be handed to the Manager.
func loadStoredSuffix(store db.KV, base, tip []byte, keep bool, visit func([]byte, *core.Block) error) ([]*core.Block, error) {
	baseNum := block.NumberFromID(base)
	if len(base) != block.HashLen || len(tip) != block.HashLen || baseNum < 0 || block.NumberFromID(tip) <= baseNum {
		return nil, fmt.Errorf("node: invalid canonical suffix %x -> %x", base, tip)
	}
	var reverse []*core.Block
	for id := tip; !bytes.Equal(id, base); {
		n := block.NumberFromID(id)
		if n <= baseNum {
			return nil, fmt.Errorf("node: canonical suffix reaches %x instead of base %x", id, base)
		}
		current, err := loadStoredBlock(store, id)
		if err != nil {
			return nil, fmt.Errorf("node: load canonical ancestor %x: %w", id, err)
		}
		parent := block.ParentHash(current)
		if len(parent) != block.HashLen || block.NumberFromID(parent) != n-1 {
			return nil, fmt.Errorf("node: canonical block %x has invalid parent %x", id, parent)
		}
		if visit != nil {
			if err := visit(id, current); err != nil {
				return nil, err
			}
		}
		if keep {
			reverse = append(reverse, current)
		}
		id = parent
	}
	slices.Reverse(reverse)
	return reverse, nil
}

// bootstrapChain initializes a configured fresh chain or restores the persisted canonical head.
// Journal recovery, if needed, subsequently executes the accepted suffix above this checkpoint.
func (n *Node) bootstrapChain() error {
	base, err := loadCommittedBoundary(n.committed)
	if err != nil {
		return err
	}
	if base != nil {
		if n.cfg.Genesis != nil {
			expected, err := n.cfg.Genesis.Block()
			if err != nil {
				return fmt.Errorf("node: build configured genesis for verification: %w", err)
			}
			wantID, err := block.ID(expected)
			if err != nil {
				return err
			}
			if !bytes.Equal(base.rootID, wantID) {
				return fmt.Errorf("node: configured genesis does not match persisted chain root (got %x want %x)", base.rootID, wantID)
			}
		}
		// Recovery tools may reopen a persisted ledger with no network
		// label. The checked genesis still determines its checkpoint rules.
		switch hex.EncodeToString(base.rootID) {
		case config.NileGenesisID:
			n.manager.nileLedger = true
			n.manager.expectedGenesisID = config.NileGenesisID
		case config.MainnetGenesisID:
			n.manager.nileLedger = true
			n.manager.expectedGenesisID = config.MainnetGenesisID
		}
		diskHistory := n.manager.nileLedger && base.importBlock != nil && base.indexed && n.manager.historicalBlock != nil
		canonical, available, verifiedIDs, err := readCanonicalBlocks(n.committed, base, !diskHistory)
		if err != nil {
			return err
		}
		if diskHistory && verifiedIDs != nil {
			n.manager.verifiedCanonicalIDs = verifiedIDs
		}
		if base.importBlock != nil && len(base.importID) == block.HashLen {
			start := base.importBlock
			if diskHistory {
				start = base.head
			}
			if err := n.manager.restoreImported([block.HashLen]byte(base.rootID), block.Number(base.importBlock), start, canonical); err != nil {
				return fmt.Errorf("node: restore imported chain: %w", err)
			}
		} else {
			start := base.root
			if !available {
				// Legacy head-only restore does not grant transaction-index coverage.
				start = base.head
			}
			if err := n.manager.restoreCommitted(start, canonical); err != nil {
				return fmt.Errorf("node: restore committed chain: %w", err)
			}
		}
		if block.Number(base.head) != 0 && !base.indexed {
			n.log.Warn("node: legacy committed head has no local transaction-index coverage; ordinary execution is unavailable")
		}
		n.log.Info("node: restored durable head", "number", block.Number(base.head), "id", fmt.Sprintf("%x", base.headID))
		return nil
	}

	// No root is different from an empty store. Check the known small
	// keys before enumerating the exceptional rootless store.
	for _, key := range [][]byte{canonicalJournalKey, []byte(localTxIndexTip)} {
		has, err := n.committed.Has(key)
		if err != nil {
			return fmt.Errorf("node: inspect recovery key %q: %w", key, err)
		}
		if has {
			return fmt.Errorf("node: recovery key %q exists without a chain root", key)
		}
	}
	rows, err := n.committed.Scan(nil)
	if err != nil {
		return fmt.Errorf("node: verify rootless store is empty: %w", err)
	}
	if len(rows) != 0 {
		return errors.New("node: persisted data exists without a chain root; refusing genesis initialization")
	}

	if n.cfg.Genesis == nil {
		n.log.Warn("node: no genesis configured; chain manager awaits bootstrap")
		return nil
	}
	if n.cfg.Genesis.Number != 0 {
		return fmt.Errorf("node: genesis must have height 0, got %d", n.cfg.Genesis.Number)
	}
	if err := n.manager.InitGenesis(n.cfg.Genesis); err != nil {
		return fmt.Errorf("node: initialize genesis: %w", err)
	}
	// Only a newly created, identity-checked genesis can start at zero.
	// Never synthesize a missing solid property on a restored database.
	if n.manager.nileLedger {
		if err := n.manager.state.Properties.PutInt64([]byte(nileSolidProperty), 0); err != nil {
			return fmt.Errorf("node: initialize Nile solid height: %w", err)
		}
	}
	root := n.manager.Head().Block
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
