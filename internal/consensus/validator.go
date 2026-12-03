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
	ErrScheduleUnavailable      = errors.New("consensus: witness schedule unavailable")
	ErrSignatureMissing         = errors.New("consensus: witness signature missing")
	ErrSignatureInvalid         = errors.New("consensus: witness signature invalid")
	ErrSignatureVerifierMissing = errors.New("consensus: witness signature verifier missing")
)

// Rules are the deterministic checks shared by shadow validation and the witness producer.
// Witnesses is an ordered active set for private-network schedule checks; an empty set leaves
// witness selection to the caller while still requiring a non-empty address when requested.
type Rules struct {
	Witnesses [][]byte
	// Schedule, when set, resolves the active witness for each block number from the
	// current chain state. It lets a long-running node rotate after maintenance instead of
	// freezing the genesis snapshot in memory. Returning nil means the schedule is not
	// available and is rejected when RequireSchedule is true.
	Schedule         func(number int64) []byte
	RequireSchedule  bool
	BlockInterval    time.Duration
	MaxFutureDrift   time.Duration
	RequireWitness   bool
	RequireSignature bool
	// VerifySignature is supplied by the key-management boundary. It receives the
	// SHA-256 of header.raw (not the height-prefixed id), raw signature, and expected signer; a public node must
	// not treat a non-empty byte slice as proof of authorship.
	VerifySignature func(digest, signature, signer []byte) bool
}

// ExpectedWitness returns the deterministic slot assignment used by the bring-up scheduler.
// A live Schedule callback may resolve the active set from current state; the static
// Witnesses slice remains useful for detached validation and private fixtures.
func (r Rules) ExpectedWitness(number int64) []byte {
	if r.Schedule != nil {
		return append([]byte(nil), r.Schedule(number)...)
	}
	if len(r.Witnesses) == 0 || number < 0 {
		return nil
	}
	idx := int(number % int64(len(r.Witnesses)))
	return append([]byte(nil), r.Witnesses[idx]...)
}

// ValidateChild checks a candidate block against its canonical parent and the configured
// schedule. It recomputes the parent ID, transaction root and (when required) signing digest.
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
	if r.RequireSchedule {
		expected := r.ExpectedWitness(h.GetNumber())
		if len(expected) == 0 {
			return ErrScheduleUnavailable
		}
		if !bytes.Equal(h.GetWitnessAddress(), expected) {
			return fmt.Errorf("%w: got %x want %x", ErrWitnessInvalid, h.GetWitnessAddress(), expected)
		}
	} else if expected := r.ExpectedWitness(h.GetNumber()); len(expected) > 0 && !bytes.Equal(h.GetWitnessAddress(), expected) {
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
	if r.RequireSignature {
		// Detached/private schedule validation uses the declared address. Historical
		// checkpoint validation resolves the effective key from the parent instead.
		return VerifyWitnessSignature(candidate.BlockHeader, h.GetWitnessAddress(), r.VerifySignature)
	}
	return nil
}

// VerifyWitnessSignature verifies the raw header with an independently supplied key.
// A signature changes neither the block ID nor the digest; never use the ID as the digest.
func VerifyWitnessSignature(h *core.BlockHeader, key []byte, verify func([]byte, []byte, []byte) bool) error {
	if h.GetRawData() == nil || len(h.GetWitnessSignature()) == 0 {
		return ErrSignatureMissing
	}
	if verify == nil {
		return ErrSignatureVerifierMissing
	}
	digest, err := block.HeaderRawHash(h.RawData)
	if err != nil {
		return fmt.Errorf("consensus: witness digest: %w", err)
	}
	if !verify(digest, h.WitnessSignature, key) {
		return ErrSignatureInvalid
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
