package node

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// committedBoundary describes the ledger stored underneath any revocable
// sessions. A v2 journal target is not part of this boundary.
type committedBoundary struct {
	root, head     *core.Block
	rootID, headID []byte
	importBlock    *core.Block
	importID       []byte
	indexed        bool
}

var chainImportAnchorKey = []byte("meta/chain/import-anchor")

func loadCommittedBoundary(store db.KV) (*committedBoundary, error) {
	root, err := loadChainRoot(store)
	if err != nil {
		return nil, err
	}
	head, err := loadChainHead(store)
	if err != nil {
		return nil, err
	}
	if root == nil {
		if head != nil {
			return nil, errors.New("node: committed chain head exists without a chain root")
		}
		return nil, nil // not proof that the underlying store is empty
	}
	rootID := mustBlockID(root) // loadPersistedBlock already validated the ID
	if block.Number(root) != 0 {
		return nil, fmt.Errorf("node: committed chain root %x is not genesis", rootID)
	}
	if head == nil {
		return nil, fmt.Errorf("node: missing committed chain head for root %x; refusing genesis fallback", rootID)
	}
	headID := mustBlockID(head)
	if block.Number(head) <= 0 && !proto.Equal(root, head) {
		return nil, fmt.Errorf("node: committed chain head %x conflicts with genesis %x", headID, rootID)
	}
	b := &committedBoundary{root: root, head: head, rootID: rootID, headID: headID}
	if rawAnchor, err := store.Get(chainImportAnchorKey); err == nil {
		if len(rawAnchor) != block.HashLen || block.NumberFromID(rawAnchor) <= 0 || block.NumberFromID(rawAnchor) > block.Number(head) {
			return nil, fmt.Errorf("node: invalid imported snapshot anchor %x for head %d", rawAnchor, block.Number(head))
		}
		anchorBlk, err := loadStoredBlock(store, rawAnchor)
		if err != nil {
			return nil, fmt.Errorf("node: load imported snapshot anchor %x: %w", rawAnchor, err)
		}
		b.importID = bytes.Clone(rawAnchor)
		b.importBlock = anchorBlk
	} else if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("node: read imported snapshot anchor: %w", err)
	}
	if err := b.checkIndex(store); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *committedBoundary) checkIndex(store db.KV) error {
	tip, err := store.Get([]byte(localTxIndexTip))
	switch {
	case errors.Is(err, db.ErrNotFound):
		// Before G19 a clean, explicitly anchored checkpoint had no local
		// txi rows. Existing rows without a coverage marker are not legacy.
		rows, err := store.Scan([]byte("txi/")) // namespace of state.TransactionIndexKey
		if err != nil {
			return fmt.Errorf("node: check for uncovered committed transaction-index rows: %w", err)
		}
		if len(rows) != 0 {
			return fmt.Errorf("node: committed head %x has transaction-index rows but no coverage marker", b.headID)
		}
	case err != nil:
		return fmt.Errorf("node: read committed transaction index coverage: %w", err)
	default:
		if len(tip) != block.HashLen {
			return fmt.Errorf("node: invalid committed transaction index coverage for head %x: want %d-byte ID, got %d", b.headID, block.HashLen, len(tip))
		}
		if !bytes.Equal(tip, b.headID) {
			return fmt.Errorf("node: committed transaction index tip %x does not match committed head %x", tip, b.headID)
		}
		if block.Number(b.head) == 0 {
			return fmt.Errorf("node: unexpected local transaction index coverage at genesis %x", b.headID)
		}
		b.indexed = true
	}

	// G19 saves the execution clock and covered tip in the same session.
	// Use a raw committed property read, never a fallback to time zero or
	// the clock above a journal that has not been replayed yet.
	ts, present, err := state.New(db.NewDatabase(store)).Properties.GetInt64([]byte("LATEST_BLOCK_HEADER_TIMESTAMP"))
	if err != nil {
		return fmt.Errorf("node: read committed header timestamp: %w", err)
	}
	if !present && b.indexed {
		return fmt.Errorf("node: indexed committed head %x is missing its header timestamp", b.headID)
	}
	if present && ts != b.head.GetBlockHeader().GetRawData().GetTimestamp() {
		return fmt.Errorf("node: committed header timestamp %d conflicts with head %x timestamp %d",
			ts, b.headID, b.head.GetBlockHeader().GetRawData().GetTimestamp())
	}
	if !b.indexed {
		return nil
	}
	return checkCommittedBlockIndex(store, "head", b.headID, b.head)
}

// Check only transactions in a block known to belong to the committed
// canonical path. A matching index key is not enough: it must name this
// height. A local block could not have included the same raw ID twice.
func checkCommittedBlockIndex(store db.KV, role string, blockID []byte, b *core.Block) error {
	height := block.Number(b)
	txs := b.GetTransactions()
	var seen map[[block.HashLen]byte]int
	if len(txs) > 1 {
		seen = make(map[[block.HashLen]byte]int)
	}
	for i, tx := range txs {
		id, err := txidentity.RawID(tx.GetRawData())
		if err != nil {
			return fmt.Errorf("node: committed %s %x height %d tx %d: %w", role, blockID, height, i, err)
		}
		key, err := state.TransactionIndexKey(id[:])
		if err != nil {
			return fmt.Errorf("node: committed %s %x height %d tx %d: %w", role, blockID, height, i, err)
		}
		if seen != nil {
			token := [block.HashLen]byte(id)
			if previous, ok := seen[token]; ok {
				return fmt.Errorf("node: committed %s %x height %d tx %d duplicates index ID %x of tx %d",
					role, blockID, height, i, id, previous)
			}
			seen[token] = i
		}
		row, err := store.Get(key)
		if err != nil {
			return fmt.Errorf("node: committed %s %x height %d tx %d index row %x: %w", role, blockID, height, i, id, err)
		}
		if len(row) != 8 {
			return fmt.Errorf("node: committed %s %x height %d tx %d index row %x has invalid height encoding (want 8 bytes, got %d)",
				role, blockID, height, i, id, len(row))
		}
		if got := binary.BigEndian.Uint64(row); got != uint64(height) {
			return fmt.Errorf("node: committed %s %x height %d tx %d index row %x has invalid height encoding (got height %d, want %d)",
				role, blockID, height, i, id, got, height)
		}
	}
	return nil
}

// openCommittedLedger prepares a private Manager. Start does not hand it to
// callers, API or peer sync unless both the checkpoint and recovery pass.
func (n *Node) openCommittedLedger(store db.KV) error {
	database := db.NewDatabase(store)
	m := NewManager(database, 0)
	if n.cfg != nil {
		switch n.cfg.Network {
		case "nile":
			m.nileLedger = true
			m.expectedGenesisID = config.NileGenesisID
		case "mainnet":
			m.nileLedger = true
			m.expectedGenesisID = config.MainnetGenesisID
		}
	}
	if n.cfg != nil {
		if err := m.bindGenesisWitnesses(n.cfg.Genesis); err != nil {
			return err
		}
	}
	m.SetHistoricalBlockReader(func(id []byte) (*core.Block, error) {
		return loadStoredBlock(store, id)
	})
	m.SetBlockJournalSink(func(previousID []byte, accepted []*core.Block) error {
		return persistJournalSuffix(store, previousID, accepted)
	})
	staged := &Node{cfg: n.cfg, log: n.log, committed: store, database: database, manager: m}
	if err := staged.bootstrapChain(); err != nil {
		return err
	}
	if m.nileLedger {
		// A journal may advance a valid older proof. It must never hide
		// missing or impossible evidence in the committed parent state.
		solid, err := m.state.Properties.RequireInt64(nileSolidProperty)
		if err != nil {
			return fmt.Errorf("node: invalid committed Nile solid: %w", err)
		}
		head := m.headUnsafe()
		if head == nil || solid < 0 || solid > head.Num {
			return fmt.Errorf("node: Nile solid #%d outside committed history (lowest #%d)", solid, m.lowestRetained)
		}
		if m.lowestRetained > 0 {
			if err := m.validateNileParent(solid); err != nil {
				return fmt.Errorf("node: cannot verify Nile parent: %w", err)
			}
		}
	}
	if n.opts.NileWarnVMMismatch {
		m.SetNileWarnVMMismatch(true)
	}
	if pkv, ok := store.(*db.PebbleKV); ok {
		m.SetPrefetchKV(pkv)
	}
	if err := staged.recoverJournal(); err != nil {
		return err
	}
	if m.nileLedger {
		if _, err := m.NileSyncView().Snapshot(); err != nil {
			return fmt.Errorf("node: cannot resume Nile ledger: %w", err)
		}
	}
	n.committed, n.database, n.manager = store, database, m
	return nil
}
