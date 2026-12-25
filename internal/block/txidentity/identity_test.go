package txidentity_test

import (
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/types/known/anypb"
)

func unencodable111() *core.TransactionRaw {
	return &core.TransactionRaw{Contract: []*core.Transaction_Contract{
		{Parameter: &anypb.Any{TypeUrl: string([]byte{0xff})}},
	}}
}

func TestRawID111(t *testing.T) {
	t.Run("native-raw-wire", func(t *testing.T) {
		raw := &core.TransactionRaw{Data: []byte{42}, Timestamp: 7}
		// Native Data (tag 10) and Timestamp (tag 14), without a
		// Transaction envelope, signatures or result.
		want := sha256.Sum256([]byte{0x52, 0x01, 0x2a, 0x70, 0x07})
		got, err := txidentity.RawID(raw)
		if err != nil || got != want {
			t.Fatalf("RawID not the full independent raw hash: %v", err)
		}
	})
	t.Run("present-empty-raw", func(t *testing.T) {
		got, err := txidentity.RawID(&core.TransactionRaw{})
		if err != nil || got != sha256.Sum256(nil) {
			t.Fatalf("present empty raw_data changed meaning: %v", err)
		}
	})
	t.Run("missing-raw", func(t *testing.T) {
		id, err := txidentity.RawID(nil)
		if id != (txidentity.ID{}) || !errors.Is(err, txidentity.ErrMissingRawData) {
			t.Fatalf("missing raw_data must not get an identity: %v", err)
		}
	})
	t.Run("encoding-error", func(t *testing.T) {
		id, err := txidentity.RawID(unencodable111())
		var encoding *txidentity.EncodingError
		if id != (txidentity.ID{}) || !errors.As(err, &encoding) || errors.Unwrap(encoding) == nil {
			t.Fatalf("encoding failure must not get an identity: %v", err)
		}
	})
}

func TestCheckUniqueEmptyAndNil111(t *testing.T) {
	if err := txidentity.CheckUnique(nil); err != nil {
		t.Fatalf("empty batch should pass: %v", err)
	}
	for _, invalid := range []*core.Transaction{nil, {}} {
		err := txidentity.CheckUnique([]*core.Transaction{{RawData: &core.TransactionRaw{}}, invalid})
		var position *txidentity.RawDataError
		if !errors.As(err, &position) || position.Position != 2 || !errors.Is(err, txidentity.ErrMissingRawData) {
			t.Fatalf("missing raw_data did not report position 2 with a typed cause: %v", err)
		}
	}
}
