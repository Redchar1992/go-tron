package consensus

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var (
	ErrParentMismatch           = errors.New("consensus: parent mismatch")
	ErrNumberMismatch           = errors.New("consensus: block number mismatch")
	ErrTimestampInvalid         = errors.New("consensus: timestamp invalid")
	ErrWitnessInvalid           = errors.New("consensus: witness invalid")
	ErrSignatureMissing         = errors.New("consensus: witness signature missing")
	ErrSignatureInvalid         = errors.New("consensus: witness signature invalid")
	ErrSignatureVerifierMissing = errors.New("consensus: witness signature verifier missing")
)

// Rules are the deterministic checks shared by shadow validation and the witness producer.
// Witnesses is an ordered active set for private-network schedule checks; an empty set leaves
// witness selection to the caller while still requiring a non-empty address when requested.
type Rules struct {
	Witnesses        [][]byte
	BlockInterval    time.Duration
	MaxFutureDrift   time.Duration
	RequireWitness   bool
	RequireSignature bool
	// VerifySignature is supplied by the key-management boundary. It receives the
	// canonical block id, raw witness signature, and witness address; a public node must
	// not treat a non-empty byte slice as proof of authorship.
	VerifySignature func(blockID, signature, witness []byte) bool
}

// ExpectedWitness returns the deterministic slot assignment used by the bring-up scheduler.
// Mainnet's maintenance/election schedule will replace this with the full DPoS active-set
// calculation once proposals and witness snapshots are wired through state.
func (r Rules) ExpectedWitness(number int64) []byte {
	if len(r.Witnesses) == 0 || number < 0 {
		return nil
	}
	idx := int(number % int64(len(r.Witnesses)))
	return append([]byte(nil), r.Witnesses[idx]...)
}

// ValidateChild checks a candidate block against its canonical parent and the configured
// schedule. It recomputes the transaction root and block id before returning success.
func (r Rules) ValidateChild(parent, candidate *core.Block, now time.Time) error {
	if parent == nil || candidate == nil || parent.GetBlockHeader().GetRawData() == nil ||
		candidate.GetBlockHeader().GetRawData() == nil {
		return errors.New("consensus: block/header is nil")
	}
	parentID, err := block.ID(parent)
	if err != nil {
		return fmt.Errorf("consensus: parent id: %w", err)
	}
	h := candidate.GetBlockHeader().GetRawData()
	if !bytes.Equal(h.GetParentHash(), parentID) {
		return fmt.Errorf("%w: got %x want %x", ErrParentMismatch, h.GetParentHash(), parentID)
	}
	if h.GetNumber() != parent.GetBlockHeader().GetRawData().GetNumber()+1 {
		return fmt.Errorf("%w: got %d want %d", ErrNumberMismatch, h.GetNumber(), parent.GetBlockHeader().GetRawData().GetNumber()+1)
	}
	if h.GetTimestamp() <= parent.GetBlockHeader().GetRawData().GetTimestamp() {
		return fmt.Errorf("%w: child %d <= parent %d", ErrTimestampInvalid, h.GetTimestamp(), parent.GetBlockHeader().GetRawData().GetTimestamp())
	}
	if r.BlockInterval > 0 && h.GetTimestamp()-parent.GetBlockHeader().GetRawData().GetTimestamp() < r.BlockInterval.Milliseconds() {
		return fmt.Errorf("%w: interval %dms < %dms", ErrTimestampInvalid,
			h.GetTimestamp()-parent.GetBlockHeader().GetRawData().GetTimestamp(), r.BlockInterval.Milliseconds())
	}
	if r.MaxFutureDrift > 0 && !now.IsZero() && h.GetTimestamp() > now.Add(r.MaxFutureDrift).UnixMilli() {
		return fmt.Errorf("%w: block time %d is beyond now+drift", ErrTimestampInvalid, h.GetTimestamp())
	}
	if r.RequireWitness && len(h.GetWitnessAddress()) == 0 {
		return ErrWitnessInvalid
	}
	if expected := r.ExpectedWitness(h.GetNumber()); len(expected) > 0 && !bytes.Equal(h.GetWitnessAddress(), expected) {
		return fmt.Errorf("%w: got %x want %x", ErrWitnessInvalid, h.GetWitnessAddress(), expected)
	}
	if r.RequireSignature && len(candidate.GetBlockHeader().GetWitnessSignature()) == 0 {
		return ErrSignatureMissing
	}
	root, err := block.CalcTxTrieRoot(candidate.GetTransactions())
	if err != nil {
		return fmt.Errorf("consensus: transaction root: %w", err)
	}
	if !bytes.Equal(root, h.GetTxTrieRoot()) {
		return fmt.Errorf("consensus: transaction root mismatch: got %x want %x", root, h.GetTxTrieRoot())
	}
	candidateID, err := block.ID(candidate)
	if err != nil {
		return fmt.Errorf("consensus: candidate id: %w", err)
	}
	if r.RequireSignature {
		if r.VerifySignature == nil {
			return ErrSignatureVerifierMissing
		}
		if !r.VerifySignature(candidateID, candidate.GetBlockHeader().GetWitnessSignature(), h.GetWitnessAddress()) {
			return ErrSignatureInvalid
		}
	}
	return nil
}

// Difference is the comparable part of a shadow report. Expected and Actual are detached
// block ids; callers can persist the report without retaining mutable protobufs.
type Difference struct {
	BlockNumber  int64
	NumberMatch  bool
	Expected     []byte
	Actual       []byte
	BlockIDMatch bool
	ParentMatch  bool
	TxRootMatch  bool
	Error        string
}

// Compare compares an oracle block with the local block at the same height.
func Compare(expected, actual *core.Block) Difference {
	d := Difference{}
	if expected != nil && expected.GetBlockHeader().GetRawData() != nil {
		d.BlockNumber = expected.GetBlockHeader().GetRawData().GetNumber()
	}
	if expected == nil || actual == nil || expected.GetBlockHeader().GetRawData() == nil || actual.GetBlockHeader().GetRawData() == nil {
		d.Error = "expected or actual block is nil"
		return d
	}
	d.NumberMatch = expected.GetBlockHeader().GetRawData().GetNumber() == actual.GetBlockHeader().GetRawData().GetNumber()
	expectedID, expectedErr := block.ID(expected)
	actualID, actualErr := block.ID(actual)
	d.Expected = append([]byte(nil), expectedID...)
	d.Actual = append([]byte(nil), actualID...)
	d.BlockIDMatch = expectedErr == nil && actualErr == nil && bytes.Equal(expectedID, actualID)
	expectedRoot, expectedRootErr := block.CalcTxTrieRoot(expected.GetTransactions())
	actualRoot, actualRootErr := block.CalcTxTrieRoot(actual.GetTransactions())
	d.TxRootMatch = expectedRootErr == nil && actualRootErr == nil && bytes.Equal(expectedRoot, actualRoot)
	d.ParentMatch = bytes.Equal(expected.GetBlockHeader().GetRawData().GetParentHash(), actual.GetBlockHeader().GetRawData().GetParentHash())
	if !d.BlockIDMatch || !d.NumberMatch || !d.ParentMatch || !d.TxRootMatch {
		d.Error = fmt.Sprintf("block comparison mismatch: id=%v number=%v parent=%v txRoot=%v", d.BlockIDMatch, d.NumberMatch, d.ParentMatch, d.TxRootMatch)
	}
	return d
}

// Shadow records a bounded sequence of oracle/local comparisons for production diagnostics.
type Shadow struct {
	mu         sync.Mutex
	reports    []Difference
	mismatches uint64
	limit      int
}

// NewShadow creates a monitor retaining the most recent limit reports. A non-positive limit
// uses a conservative 1024-entry ring-like window.
func NewShadow(limit int) *Shadow {
	if limit <= 0 {
		limit = 1024
	}
	return &Shadow{limit: limit}
}

// Observe compares and records one oracle/local pair.
func (s *Shadow) Observe(expected, actual *core.Block) Difference {
	d := Compare(expected, actual)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !d.BlockIDMatch || !d.NumberMatch || !d.ParentMatch || !d.TxRootMatch {
		s.mismatches++
	}
	s.reports = append(s.reports, d)
	if len(s.reports) > s.limit {
		s.reports = append([]Difference(nil), s.reports[len(s.reports)-s.limit:]...)
	}
	return d
}

// Reports returns detached recent reports and the cumulative mismatch count.
func (s *Shadow) Reports() (reports []Difference, mismatches uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reports = append([]Difference(nil), s.reports...)
	for i := range reports {
		reports[i].Expected = append([]byte(nil), reports[i].Expected...)
		reports[i].Actual = append([]byte(nil), reports[i].Actual...)
	}
	return reports, s.mismatches
}
