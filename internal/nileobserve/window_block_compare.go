package nileobserve

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	maxCandidateBlockBytes  = 2_001_000
	maxCandidateBlockDepth  = 8
	maxCandidateBlockFields = 65_536
)

var (
	errInvalidCandidateBlock    = errors.New("invalid canonical core.Block")
	errCandidateBlockComplexity = errors.New("candidate block exceeds protobuf structure limits")
	errWindowBlockRootMismatch  = errors.New("candidate block transaction root does not match the recorded header")
)

type windowBlockComparison struct {
	Schema                   string `json:"schema"`
	Mode                     string `json:"mode"`
	Network                  string `json:"network"`
	Scope                    string `json:"scope"`
	Ready                    bool   `json:"ready"`
	CommonPoint              string `json:"common_point"`
	Header                   Header `json:"header"`
	TransactionCount         int    `json:"transaction_count"`
	TxTrieRoot               string `json:"tx_trie_root"`
	HistoricalStructureMatch bool   `json:"historical_structure_match"`
}

// CompareWindowBlock checks a local, unframed core.Block against a recorded
// common header and its transaction root, including the local index's
// within-block TxID uniqueness condition. It does not validate signatures or
// transaction semantics, execute the block, or establish provenance/finality.
func CompareWindowBlock(window, candidate io.Reader) ([]byte, error) {
	input, proof, err := replayHeaderComparisonWindow(window)
	if err != nil {
		return nil, err
	}
	b, err := readCandidateBlock(candidate)
	if err != nil {
		return nil, err
	}
	raw := b.GetBlockHeader().GetRawData()
	common, point, err := matchWindowCommonHeader(input, proof, raw)
	if err != nil {
		return nil, err
	}
	root, err := block.CalcTxTrieRoot(b.Transactions)
	if err != nil {
		return nil, errInvalidCandidateBlock
	}
	if !bytes.Equal(root, raw.TxTrieRoot) {
		return nil, errWindowBlockRootMismatch
	}
	if err := checkCandidateBlockTxIDs(b.Transactions); err != nil {
		return nil, err
	}
	out, err := json.Marshal(windowBlockComparison{
		Schema: "gotron.nile.window_block_comparison.v1", Mode: "compare-window-block",
		Network: "nile", Scope: scope, Ready: false, CommonPoint: point, Header: common,
		TransactionCount: len(b.Transactions), TxTrieRoot: hex.EncodeToString(root), HistoricalStructureMatch: true,
	})
	if err != nil {
		return nil, errors.New("cannot encode window block comparison")
	}
	return append(out, '\n'), nil
}

// Adapt the pure local identity check to the existing comparison diagnostics.
func checkCandidateBlockTxIDs(txs []*core.Transaction) error {
	err := txidentity.CheckUnique(txs)
	if err == nil {
		return nil
	}
	var duplicate *txidentity.DuplicateError
	if errors.As(err, &duplicate) {
		return fmt.Errorf("candidate block has duplicate transaction IDs at positions %d and %d", duplicate.First, duplicate.Second)
	}
	return errInvalidCandidateBlock
}

func readCandidateBlock(candidate io.Reader) (*core.Block, error) {
	if nilGapDependency(candidate) {
		return nil, errInvalidCandidateBlock
	}
	data, err := limited(candidate, maxCandidateBlockBytes)
	if err != nil {
		return nil, fmt.Errorf("candidate block: %w", err)
	}
	var b core.Block
	budget := maxCandidateBlockFields
	if err := checkCandidateBlockWire(data, b.ProtoReflect().Descriptor(), maxCandidateBlockDepth, &budget); err != nil {
		return nil, err
	}
	if (proto.UnmarshalOptions{RecursionLimit: maxCandidateBlockDepth}).Unmarshal(data, &b) != nil ||
		!hasCandidateHeaderFields(b.GetBlockHeader().GetRawData()) {
		return nil, errInvalidCandidateBlock
	}
	for _, tx := range b.Transactions {
		if tx.GetRawData() == nil {
			return nil, errInvalidCandidateBlock
		}
	}
	// Confirm the exact wire survives native decoding, including every
	// transaction byte used by CalcTxTrieRoot. The preflight disallows
	// multi-entry maps, whose native marshal order could otherwise change
	// this root. Treat Any.value as opaque bytes.
	native, err := proto.Marshal(&b)
	if err != nil || !bytes.Equal(native, data) {
		return nil, errInvalidCandidateBlock
	}
	return &b, nil
}

// Bound both recursion and the total number of fields (including repeated
// entries) before the native decoder allocates their objects and slices.
// The current Block schema uses only length-delimited and varint fields.
func checkCandidateBlockWire(data []byte, desc protoreflect.MessageDescriptor, depth int, budget *int) error {
	if depth <= 0 {
		return errCandidateBlockComplexity
	}
	var previous protowire.Number
	for len(data) != 0 {
		if *budget <= 0 {
			return errCandidateBlockComplexity
		}
		*budget -= 1
		num, wireType, n := protowire.ConsumeTag(data)
		if n < 0 || num < previous {
			return errInvalidCandidateBlock
		}
		field := desc.Fields().ByNumber(protoreflect.FieldNumber(num))
		// A protobuf map is not a list. Reject a second entry, even with
		// a different key, rather than re-hashing with an unstable order.
		if field == nil || (num == previous && !field.IsList()) {
			return errInvalidCandidateBlock
		}
		previous, data = num, data[n:]
		switch field.Kind() {
		case protoreflect.MessageKind, protoreflect.StringKind, protoreflect.BytesKind:
			if wireType != protowire.BytesType {
				return errInvalidCandidateBlock
			}
			payload, n := protowire.ConsumeBytes(data)
			if n < 0 {
				return errInvalidCandidateBlock
			}
			if child := field.Message(); child != nil {
				if err := checkCandidateBlockWire(payload, child, depth-1, budget); err != nil {
					return err
				}
			}
			data = data[n:]
		case protoreflect.EnumKind, protoreflect.Int32Kind, protoreflect.Int64Kind:
			if wireType != protowire.VarintType {
				return errInvalidCandidateBlock
			}
			_, n := protowire.ConsumeVarint(data)
			if n < 0 {
				return errInvalidCandidateBlock
			}
			data = data[n:]
		default:
			return errInvalidCandidateBlock
		}
	}
	return nil
}
