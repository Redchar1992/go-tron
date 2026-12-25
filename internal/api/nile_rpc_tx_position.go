package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func (s *Server) rpcTransactionByBlockIndex(b Backend, revision uint64, method string, params []json.RawMessage) (any, error) {
	identity, err := s.rpcNetworkIdentity()
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, fmt.Errorf("method not found: %s", method)
	}
	if len(params) != 2 {
		return nil, errors.New("invalid params: expected one block selector and one transaction index")
	}
	number, id, err := parseNileRPCBlockSelector(params[0], method == "eth_getTransactionByBlockHashAndIndex")
	if err != nil {
		return nil, err
	}
	index, err := parseNileRPCTransactionIndex(params[1])
	if err != nil {
		return nil, err
	}

	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	return s.withNileRPCBlock(nileRPCSingleHeadSource(b, number, id), revision, number, id,
		func(candidate *core.Block, blockID string) (any, error) {
			var result any
			err := visitNileRPCBlockBody(candidate, func(i int, tx *core.Transaction, txID []byte) error {
				if i != index {
					return nil
				}
				wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(tx)
				if err != nil {
					return errRPCTxInvalid
				}
				result = nileRPCTransactionFields("0x"+hex.EncodeToString(txID), blockID,
					candidate.GetBlockHeader().GetRawData().GetNumber(), i, wire)
				return nil
			})
			if err != nil {
				return nil, err
			}
			return result, nil // nil means out of range only in a verified complete body.
		},
	)
}

func parseNileRPCTransactionIndex(param json.RawMessage) (int, error) {
	var text string
	if json.Unmarshal(param, &text) == nil {
		digits, prefixed := strings.CutPrefix(text, "0x")
		if prefixed && len(digits) >= 1 && len(digits) <= 8 && (len(digits) == 1 || digits[0] != '0') {
			if index, err := strconv.ParseUint(digits, 16, 31); err == nil {
				return int(index), nil
			}
		}
	}
	return 0, errors.New("invalid params: transaction index must be a 0x quantity from 0 to 0x7fffffff")
}
