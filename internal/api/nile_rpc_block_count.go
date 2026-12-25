package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func (s *Server) rpcBlockTransactionCount(b Backend, revision uint64, method string, params []json.RawMessage) (any, error) {
	identity, err := s.rpcNetworkIdentity()
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, fmt.Errorf("method not found: %s", method)
	}

	if len(params) != 1 {
		return nil, errors.New("invalid params: expected exactly one block selector string")
	}
	number, id, err := parseNileRPCBlockSelector(params[0], method == "eth_getBlockTransactionCountByHash")
	if err != nil {
		return nil, err
	}

	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	b = nileRPCSingleHeadSource(b, number, id)
	// Reuse the compact, hash-only block projection. A list is emitted only
	// after root/encoding/uniqueness checks; an unknown body is projected as
	// null. This avoids preparing or serializing full transaction objects.
	projected, err := s.nileRPCBlock(b, revision, number, id, false)
	if err != nil {
		return nil, err
	}
	view, _ := projected.(map[string]any)
	switch txs := view["transactions"].(type) {
	case []string:
		return quantity(int64(len(txs))), nil
	case []any:
		if len(txs) == 0 {
			// The compact view uses this shape for a checked empty root.
			return quantity(0), nil
		}
	}
	return nil, errRPCBlockTxUnavailable
}

func parseNileRPCBlockSelector(param json.RawMessage, byHash bool) (int64, []byte, error) {
	var selector *string
	if json.Unmarshal(param, &selector) != nil || selector == nil {
		return 0, nil, errors.New("invalid params: expected exactly one block selector string")
	}
	if !byHash {
		if *selector == "pending" {
			return 0, nil, errors.New("invalid params: expected a block quantity or latest")
		}
		number, err := rpcBlockNumber([]json.RawMessage{param}, true)
		return number, nil, err
	}
	digits, prefixed := strings.CutPrefix(*selector, "0x")
	if !prefixed {
		digits, prefixed = strings.CutPrefix(*selector, "0X")
	}
	if prefixed && len(digits) == 2*block.HashLen {
		if id, err := hex.DecodeString(digits); err == nil {
			return -1, id, nil
		}
	}
	return 0, nil, errors.New("invalid params: block hash must be a prefixed 32-byte hex value")
}

// A tag or hash that resolves to genesis already needs a canonical-zero
// lookup. Reuse the first observed head's detached header for that check,
// without taking a second physical snapshot or borrowing any other body.
func nileRPCSingleHeadSource(b Backend, number int64, id []byte) Backend {
	if number < 0 && (id == nil || block.NumberFromID(id) == 0) {
		if reader, ok := b.(blockBackend); ok {
			return &nileSingleHeadBlockSource{Backend: b, blockBackend: reader}
		}
	}
	return b
}

type nileSingleHeadBlockSource struct {
	Backend
	blockBackend
	headForIdentity *core.Block
}

func (s *nileSingleHeadBlockSource) HeadBlock() *core.Block {
	if s.headForIdentity != nil {
		return s.headForIdentity
	}
	head := s.Backend.HeadBlock()
	s.headForIdentity = &core.Block{BlockHeader: &core.BlockHeader{
		RawData: proto.CloneOf(head.GetBlockHeader().GetRawData()),
	}}
	return head
}
