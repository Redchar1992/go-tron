package block

import (
	"errors"

	"google.golang.org/protobuf/encoding/protowire"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// WalkNilePQ reads TIP-899's repeated pq_auth_sig (field 6) from the
// legacy descriptor's unknown fields. Report only the field-6 wire size.
// A billing measurement never substitutes for verifying the entries.
func WalkNilePQ(tx *core.Transaction, visit func([]byte) error) (count, size int, err error) {
	if tx == nil {
		return 0, 0, nil
	}
	return walkNilePQ(tx.ProtoReflect().GetUnknown(), 6, visit)
}

// NileWitnessPQ returns the single header field 3, or nil for a legacy
// signature. Unknown fields survive gRPC and deterministic block storage.
func NileWitnessPQ(h *core.BlockHeader) ([]byte, error) {
	if h == nil {
		return nil, nil
	}
	var entry []byte
	count, _, err := walkNilePQ(h.ProtoReflect().GetUnknown(), 3, func(v []byte) error {
		if len(v) == 0 || len(h.WitnessSignature) != 0 {
			return errors.New("empty or mixed Nile witness signature")
		}
		entry = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	if count > 1 {
		return nil, errors.New("duplicate Nile witness signature")
	}
	return entry, nil
}

func walkNilePQ(rest []byte, field protowire.Number, visit func([]byte) error) (count, size int, err error) {
	for len(rest) > 0 {
		num, kind, n := protowire.ConsumeTag(rest)
		if n < 0 {
			return 0, 0, protowire.ParseError(n)
		}
		if num != field {
			m := protowire.ConsumeFieldValue(num, kind, rest[n:])
			if m < 0 {
				return 0, 0, protowire.ParseError(m)
			}
			rest = rest[n+m:]
			continue
		}
		if kind != protowire.BytesType {
			return 0, 0, errors.New("invalid Nile PQ signature field type")
		}
		entry, m := protowire.ConsumeBytes(rest[n:])
		if m < 0 {
			return 0, 0, protowire.ParseError(m)
		}
		if visit != nil {
			if err := visit(entry); err != nil {
				return 0, 0, err
			}
		}
		count++
		size += n + m
		rest = rest[n+m:]
	}
	return count, size, nil
}
