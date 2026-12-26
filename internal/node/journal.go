package node

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/khaos"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// v1 wrote candidates before execution. Neither those rows nor retained block
// bodies are evidence of which branch was accepted.
var legacyJournalPrefix = []byte("meta/chain/journal/")

// v2 is a single decision: version || committed base ID || accepted tip ID.
// The tip and all newly accepted bodies are written in one atomic batch.
// The marker is removed only with the state and clean-head checkpoint.
var canonicalJournalKey = []byte("meta/chain/journal-head")

const canonicalJournalVersion = 2

type journalDecision struct{ base, tip []byte }

func (j journalDecision) encode() []byte {
	data := make([]byte, 1, 1+2*block.HashLen)
	data[0] = canonicalJournalVersion
	data = append(data, j.base...)
	return append(data, j.tip...)
}

func loadJournalDecision(store db.KV) (*journalDecision, error) {
	data, err := store.Get(canonicalJournalKey)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("node: read canonical journal decision: %w", err)
	}
	if len(data) != 1+2*block.HashLen || data[0] != canonicalJournalVersion {
		return nil, errors.New("node: invalid canonical journal decision version or size")
	}
	j := &journalDecision{base: data[1 : 1+block.HashLen], tip: data[1+block.HashLen:]}
	if block.NumberFromID(j.base) < 0 || block.NumberFromID(j.tip) <= block.NumberFromID(j.base) {
		return nil, fmt.Errorf("node: invalid canonical journal range %x -> %x", j.base, j.tip)
	}
	return j, nil
}

func rejectLegacyJournal(store db.KV) error {
	rows, err := store.Scan(legacyJournalPrefix)
	if err != nil {
		return fmt.Errorf("node: inspect legacy block journal: %w", err)
	}
	if len(rows) != 0 {
		return fmt.Errorf("node: legacy pre-apply journal lacks acceptance evidence (%d rows); preserve the store and restore a verified checkpoint", len(rows))
	}
	return nil
}

func journalBaseID(store db.KV) ([]byte, error) {
	b, err := loadCommittedBoundary(store)
	if err != nil || b == nil {
		return nil, err
	}
	return b.headID, nil
}

// persistJournalSuffix is called only by the chain writer, after execution
// and while the new suffix is still revocable. It never writes just a candidate.
func persistJournalSuffix(store db.KV, previousID []byte, accepted []*core.Block) error {
	atomic, ok := store.(db.AtomicKV)
	if !ok {
		return errors.New("node: canonical journal requires atomic batch storage")
	}
	record, err := loadJournalDecision(store)
	if err != nil {
		return err
	}
	var base, tip []byte
	if record != nil {
		base, tip = record.base, record.tip
	} else {
		base, err = journalBaseID(store)
		if err != nil {
			return err
		}
		tip = base
	}
	// Do not advance or overwrite an unexpected durable decision, including
	// after an I/O failure whose acknowledgement may have been lost.
	if len(base) != block.HashLen || block.NumberFromID(base) < 0 || !bytes.Equal(tip, previousID) {
		return fmt.Errorf("node: canonical journal tip %x does not match previous head %x; reopen from a verified boundary", tip, previousID)
	}
	if len(accepted) == 0 {
		return errors.New("node: empty journal suffix")
	}
	parent := block.ParentHash(accepted[0])
	parentNum, baseNum := block.NumberFromID(parent), block.NumberFromID(base)
	if len(parent) != block.HashLen || parentNum < baseNum || parentNum > block.NumberFromID(tip) {
		return fmt.Errorf("node: journal suffix parent %x outside the accepted boundary", parent)
	}
	if parentNum == baseNum {
		if !bytes.Equal(parent, base) {
			return fmt.Errorf("node: journal suffix starts from %x instead of committed base %x", parent, base)
		}
	} else {
		has, err := store.Has(storedBlockKey(parent))
		if err != nil {
			return fmt.Errorf("node: inspect retained journal parent %x: %w", parent, err)
		}
		if !has {
			return fmt.Errorf("node: missing retained journal parent %x", parent)
		}
	}

	mutations := make([]db.Mutation, 0, len(accepted)+1)
	for _, b := range accepted {
		num := block.Number(b)
		if b.GetBlockHeader().GetRawData() == nil || num <= 0 || num-1 != block.NumberFromID(parent) ||
			!bytes.Equal(block.ParentHash(b), parent) {
			return fmt.Errorf("node: journal suffix is not contiguous after %x", parent)
		}
		id, err := block.ID(b)
		if err != nil {
			return fmt.Errorf("node: journal block id: %w", err)
		}
		encoded, err := deterministicProto.Marshal(b)
		if err != nil {
			return fmt.Errorf("node: marshal journal block %x: %w", id, err)
		}
		mutations = append(mutations, db.Mutation{Key: storedBlockKey(id), Value: encoded})
		parent = id
	}
	if block.NumberFromID(parent) <= block.NumberFromID(tip) {
		return fmt.Errorf("node: journal tip %x does not advance %x", parent, tip)
	}
	mutations = append(mutations, db.Mutation{Key: canonicalJournalKey, Value: (journalDecision{base: base, tip: parent}).encode()})
	if err := atomic.Apply(mutations); err != nil {
		return fmt.Errorf("node: write canonical journal batch: %w", err)
	}
	return nil
}

// Recovery does not write metadata or replay candidates. Validate the exact
// stored ancestry before opening sessions. Any execution error then discards
// the whole attempted suffix, including its in-memory events.
func (n *Node) recoverJournal() error {
	if err := rejectLegacyJournal(n.committed); err != nil {
		return err
	}
	j, err := loadJournalDecision(n.committed)
	if err != nil || j == nil {
		return err
	}
	base, err := loadCommittedBoundary(n.committed)
	if err != nil {
		return err
	}
	if base == nil {
		return errors.New("node: canonical journal has no committed base")
	}
	if !bytes.Equal(base.headID, j.base) {
		return fmt.Errorf("node: journal base %x does not match committed head %x", j.base, base.headID)
	}
	if block.Number(base.head) > 0 && !base.indexed {
		return fmt.Errorf("node: journal base %x lacks committed transaction index coverage", j.base)
	}
	// The committed prefix was audited by bootstrap. This suffix has not
	// produced durable txi rows; replay checks and creates its own overlays.
	chain, err := loadStoredSuffix(n.committed, j.base, j.tip, true, nil)
	if err != nil {
		return fmt.Errorf("node: recover canonical journal: %w", err)
	}
	recovered, err := n.manager.recoverCanonicalSuffix(j, chain)
	if recovered {
		n.log.Warn("node: recovered accepted journal suffix", "base", fmt.Sprintf("%x", j.base), "tip", fmt.Sprintf("%x", j.tip))
	}
	return err
}

func (m *Manager) recoverCanonicalSuffix(j *journalDecision, blocks []*core.Block) (bool, error) {
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	head := m.headUnsafe()
	if head == nil || !m.usesLocalTxIndex() {
		return false, errors.New("node: canonical journal requires a bootstrapped local ledger")
	}
	if bytes.Equal(head.ID, j.tip) {
		return false, m.requireLocalTxIndex(head) // already recovered in this Manager
	}
	if !bytes.Equal(head.ID, j.base) || len(m.applied) != 0 || m.db.Depth() != 0 {
		return false, fmt.Errorf("node: journal replay requires the clean base %x, not in-memory head %x", j.base, head.ID)
	}
	err := m.khaos.ReplaySuffix(blocks, func(nodes []*khaos.KBlock) error {
		if !bytes.Equal(nodes[len(nodes)-1].ID, j.tip) {
			return errors.New("node: replay suffix does not end at the accepted tip")
		}
		return m.applyCanonicalSuffix(head.ID, nodes, 0, true)
	})
	return err == nil, err
}

// checkpointJournal advances the durable state/head and removes the replay
// decision together. On uncertainty leave the recovery evidence in place.
func (n *Node) checkpointJournal() error {
	m := n.manager
	m.chainMu.Lock()
	defer m.chainMu.Unlock()
	if err := rejectLegacyJournal(n.committed); err != nil {
		return err
	}
	j, err := loadJournalDecision(n.committed)
	if err != nil {
		return err
	}
	base, err := journalBaseID(n.committed)
	if err != nil {
		return err
	}
	tip := base
	if j != nil {
		if !bytes.Equal(j.base, base) {
			return fmt.Errorf("node: checkpoint journal base %x does not match committed head %x", j.base, base)
		}
		tip = j.tip
	}
	head := m.headUnsafe()
	if head == nil && tip == nil {
		return nil
	}
	if head == nil || !bytes.Equal(head.ID, tip) {
		return fmt.Errorf("node: cannot checkpoint an in-memory head inconsistent with the durable decision %x", tip)
	}
	if j != nil {
		if err := m.requireLocalTxIndex(head); err != nil {
			return fmt.Errorf("node: checkpoint journal: %w", err)
		}
	}
	if _, ok := n.committed.(db.AtomicKV); !ok {
		return errors.New("node: canonical checkpoint requires atomic batch storage")
	}
	if m.nileLedger {
		snap, err := (&managerNileView{m: m}).snapshotLocked()
		if err != nil {
			return err
		}
		if snap.Solid.Number < snap.Head.Number {
			if j == nil && head.Num == m.importHeight && len(m.applied) == 0 {
				// Unchanged cold import. There are no applied sessions to flush.
				return nil
			}
			if j == nil || int64(len(m.applied)) != head.Num-block.NumberFromID(base) || len(m.applied) != m.db.Depth() {
				return errors.New("node: no recoverable Nile journal for revocable suffix")
			}
			return m.flushAppliedPrefixUnsafe(len(m.applied))
		}
	}
	err = m.commitAppliedWithHeadUnsafe(head.Block, []db.Mutation{{Key: canonicalJournalKey, Delete: true}})
	m.stopNileOnWriteError(err)
	return err
}
