// Package txidentity checks native transaction identity without executing a
// transaction or consulting a chain, index, or network.
package txidentity

import (
	"crypto/sha256"
	"errors"
	"fmt"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

// ID is the complete SHA-256 identity of a native transaction's raw_data.
type ID [sha256.Size]byte

// ErrMissingRawData means no native raw_data object was supplied.
var ErrMissingRawData = errors.New("transaction raw_data is missing")

// EncodingError preserves the serializer's failure without printing raw data.
type EncodingError struct{ cause error }

func (e *EncodingError) Error() string { return "cannot encode transaction raw_data" }
func (e *EncodingError) Unwrap() error { return e.cause }

// RawDataError locates a missing or unencodable raw_data object in a batch.
type RawDataError struct {
	Position int // 1-based
	Err      error
}

func (e *RawDataError) Error() string { return fmt.Sprintf("transaction %d: %v", e.Position, e.Err) }
func (e *RawDataError) Unwrap() error { return e.Err }

// DuplicateError identifies the first repetition encountered in input order.
// First is the original occurrence; Second is the repeated occurrence.
type DuplicateError struct {
	First  int // 1-based
	Second int // 1-based
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("duplicate transaction IDs at positions %d and %d", e.First, e.Second)
}

// RawID uses the deterministic raw_data encoding used by the local index.
// It does not hash results or signatures, or validate transaction semantics.
func RawID(raw *core.TransactionRaw) (ID, error) {
	if raw == nil {
		return ID{}, ErrMissingRawData
	}
	wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(raw)
	if err != nil {
		return ID{}, &EncodingError{cause: err}
	}
	return sha256.Sum256(wire), nil
}

// CheckUnique checks one ordered batch; it reports the first invalid raw_data
// object or repeated ID. Empty input is valid, and calls share no state.
func CheckUnique(txs []*core.Transaction) error {
	seen := make(map[ID]int, len(txs))
	for i, tx := range txs {
		id, err := RawID(tx.GetRawData())
		if err != nil {
			return &RawDataError{Position: i + 1, Err: err}
		}
		if first, ok := seen[id]; ok {
			return &DuplicateError{First: first, Second: i + 1}
		}
		seen[id] = i + 1
	}
	return nil
}
