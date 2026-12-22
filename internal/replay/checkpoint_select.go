package replay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// CheckpointScanPlan is pinned before acquiring the interval. No result,
// threshold override or preferred target belongs in this document.
type CheckpointScanPlan struct {
	Version       int               `json:"schemaVersion"`
	Network       string            `json:"network"`
	GenesisID     string            `json:"genesisID"`
	Source        checkpoint.Anchor `json:"source"`
	FromHeight    int64             `json:"fromHeight"`
	ThroughHeight int64             `json:"throughHeight"`
	RuleSHA256    string            `json:"ruleSHA256"`
}

// CheckpointCandidate identifies a block for subsequent independent Java
// capture, not a runnable fixture or an assertion about the producer key.
type CheckpointCandidate struct {
	Parent         checkpoint.Anchor   `json:"parent"`
	Child          checkpoint.Anchor   `json:"child"`
	TxTrieRoot     string              `json:"txTrieRoot"`
	TxIDs          []string            `json:"txIDs"`
	BlockSHA256    string              `json:"blockSHA256"`
	ReceiptsSHA256 string              `json:"receiptArchiveSHA256"`
	Selection      CheckpointSelection `json:"selection"`

	// Derived only from the selected signed capsule, already bound by
	// BlockSHA256. Keep existing report pins stable; nil is not version 0.
	BlockVersion *int32 `json:"-"`
}

type CheckpointScanResult struct {
	Status        string               `json:"status"`
	Reason        string               `json:"reason,omitempty"`
	Scanned       int                  `json:"scanned"`
	Eligible      int                  `json:"eligible"`
	ArchiveSHA256 string               `json:"archiveSHA256"`
	ScanSHA256    string               `json:"scanSHA256"`
	Candidate     *CheckpointCandidate `json:"candidate,omitempty"`
	Scan          []byte               `json:"-"`
}

// ScanCheckpoint consumes signed protocol.Block capsules and, only inside
// the registered interval, original HTTP TransactionInfo arrays. Bridge
// blocks connect both ends to independent anchors. A damaged or missing
// block is never an ineligible row. Do not stop at the first match.
func ScanCheckpoint(ctx context.Context, p CheckpointScanPlan, solid checkpoint.Anchor,
	load func(height int64, needReceipts bool) (capsule, receipts []byte, err error)) (*CheckpointScanResult, error) {
	rule := mainnetRule()
	pin, err := rule.digest()
	if err != nil {
		return nil, err
	}
	if p.Version != 1 || p.Network != "mainnet" || p.GenesisID != checkpoint.MainnetGenesis || p.RuleSHA256 != pin {
		return nil, errors.New("expected registered mainnet genesis and fixed selection rule")
	}
	if p.Source.Validate() != nil || p.Source.Number < 1 || p.Source.Timestamp == 0 ||
		p.FromHeight <= p.Source.Number || p.ThroughHeight < p.FromHeight || p.ThroughHeight-p.FromHeight >= 65536 {
		return nil, errors.New("invalid source or registered interval (1..65536 heights above source)")
	}
	if solid.Validate() != nil || solid.Number < p.ThroughHeight || solid.Timestamp <= p.Source.Timestamp {
		return nil, errors.New("solid anchor does not cover registered interval")
	}
	record := checkpointScan{Version: 1, Network: p.Network, SourceID: p.Source.ID, RuleSHA256: pin}
	result := &CheckpointScanResult{Status: "NO_CANDIDATE"}
	archive := sha256.New()
	prev := p.Source
	for prev.Number < solid.Number {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n := prev.Number + 1
		inRange := n >= p.FromHeight && n <= p.ThroughHeight
		raw, http, err := load(n, inRange)
		if err != nil {
			return nil, fmt.Errorf("height %d: %w", n, err)
		}
		b, h, err := scanCapsule(raw, prev)
		if err != nil {
			return nil, fmt.Errorf("height %d: %w", n, err)
		}
		current := checkpoint.Anchor{Number: n, ID: h.BlockID, Timestamp: h.Timestamp}
		blockSHA, receiptSHA := targetDigest(raw), "-"
		if inRange {
			receiptSHA = targetDigest(http)
			row, err := scanReceipts(b, h, http, receiptSHA)
			if err != nil {
				return nil, fmt.Errorf("height %d: %w", n, err)
			}
			counts, err := row.counts()
			if err != nil {
				return nil, fmt.Errorf("height %d: %w", n, err)
			}
			record.Rows = append(record.Rows, row)
			if rule.check(counts) == nil {
				result.Eligible++
				if result.Eligible == 1 {
					version := h.Version
					result.Candidate = &CheckpointCandidate{Parent: prev, Child: current, BlockVersion: &version, TxTrieRoot: h.TxTrieRoot,
						BlockSHA256: blockSHA, ReceiptsSHA256: receiptSHA}
					for _, tx := range h.Transactions {
						result.Candidate.TxIDs = append(result.Candidate.TxIDs, tx.TxID)
					}
				}
			}
		}
		// Bind every exact input (including whitespace and bridge blocks)
		// without keeping the interval's raw payloads in memory.
		fmt.Fprintf(archive, "%d\t%s\t%s\n", n, blockSHA, receiptSHA)
		prev = current
	}
	if prev != solid {
		return nil, errors.New("archive does not end at independently pinned solid anchor")
	}
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, err
	}
	result.Scan = append(raw, '\n')
	if len(result.Scan) > 32<<20 {
		return nil, errors.New("scan.json exceeds the 32 MiB bundle limit")
	}
	result.Scanned = len(record.Rows)
	result.ScanSHA256 = targetDigest(result.Scan)
	result.ArchiveSHA256 = HexBytes(archive.Sum(nil))
	if c := result.Candidate; c != nil {
		if c.Child.Number == archivedHeight {
			// Never skip the reserved historical target in favour of a later one.
			result.Status, result.Reason = "BLOCKED", "first eligible block is immutable archive #86495208"
			result.Candidate = nil
		} else {
			result.Status = "CANDIDATE"
			c.Selection = CheckpointSelection{SourceHeight: p.Source.Number, FromHeight: p.FromHeight, ThroughHeight: p.ThroughHeight,
				SolidThrough: solid.Number, FirstEligibleID: c.Child.ID, ScanSHA256: result.ScanSHA256}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func scanCapsule(raw []byte, prev checkpoint.Anchor) (*core.Block, *BlockFixture, error) {
	var b core.Block
	if err := proto.Unmarshal(raw, &b); err != nil {
		return nil, nil, fmt.Errorf("decode signed block: %w", err)
	}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(&b)
	if err != nil || !bytes.Equal(raw, encoded) {
		return nil, nil, errors.New("noncanonical signed block")
	}
	h, err := captureHeader(&b)
	if err != nil {
		return nil, nil, err
	}
	if h.Number != prev.Number+1 || h.ParentHash != prev.ID || h.Timestamp <= prev.Timestamp {
		return nil, nil, errors.New("discontinuous height, parent ID or timestamp")
	}
	header := b.BlockHeader.RawData
	if len(header.WitnessAddress) != 21 || header.WitnessAddress[0] != 0x41 {
		return nil, nil, errors.New("invalid witness address")
	}
	root, err := block.CalcTxTrieRoot(b.Transactions)
	if err != nil || !bytes.Equal(root, header.TxTrieRoot) {
		return nil, nil, errors.New("transaction Merkle root mismatch")
	}
	// A witness may use a delegated key. Recoverability is necessary but
	// authority is only checked against the native state during handoff.
	hash, err := block.HeaderRawHash(header)
	if err != nil {
		return nil, nil, err
	}
	if _, err = crypto.RecoverAddress(hash, b.BlockHeader.WitnessSignature); err != nil {
		return nil, nil, fmt.Errorf("invalid witness signature: %w", err)
	}
	return &b, h, nil
}

func scanReceipts(b *core.Block, h *BlockFixture, http []byte, receiptSHA string) (scanRow, error) {
	row := scanRow{Number: h.Number, ID: h.BlockID, Parent: h.ParentHash, Types: map[string]int{}, Outcomes: map[string]int{}}
	var infos []blockInfo
	if err := decodeCheckpointReceipts(http, &infos); err != nil {
		return row, fmt.Errorf("decode receipts: %w", err)
	}
	if len(infos) != len(b.Transactions) {
		return row, fmt.Errorf("got %d receipts for %d transactions", len(infos), len(b.Transactions))
	}
	if len(infos) == 0 {
		return row, nil // an actual empty block with an explicit [] archive
	}
	for i, tx := range b.Transactions {
		if err := checkTargetTransaction(tx, i); err != nil {
			return row, err
		}
		tf, err := captureTransaction(tx)
		if err != nil {
			return row, err
		}
		h.Transactions = append(h.Transactions, tf)
		row.Types[tx.RawData.Contract[0].Type.String()]++
		if len(tx.Signature) > 1 {
			row.Multisigned++
		}
	}
	// Reuse the full signed-position, txID, VM/overall outcome and duplicate
	// checks. CheckpointOracles is intentionally not used: valid early rows
	// may contain no VM transactions at all.
	f := ContractBlockFixture{Block: *h, ReceiptArchiveSHA256: receiptSHA, blockInfos: infos}
	_, cov, err := f.ResolvedReceipts()
	if err != nil {
		return row, err
	}
	for i, r := range infos {
		if r.Resource.Result != "" && len(r.ContractResult) != 1 {
			return row, fmt.Errorf("missing or ambiguous VM return at index %d", i)
		}
		if r.Resource.Result == "" && r.Overall != "" && r.Overall != "SUCESS" {
			return row, fmt.Errorf("unexpected native failure at index %d", i)
		}
	}
	row.Outcomes = cov.Outcomes
	return row, nil
}
