package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Redchar1992/go-tron/internal/block"
)

// Only explicit Nile requires exactly one ID and validates the decoded
// string as-is. Keep the older positional and hex behavior for unbound RPC.
func rpcTransactionHashParam(params []json.RawMessage, strictNile bool) ([]byte, error) {
	if len(params) == 0 {
		return nil, errors.New("invalid params: missing transaction hash")
	}
	if strictNile && len(params) != 1 {
		return nil, errors.New("invalid params: expected one transaction hash")
	}
	var value string
	if err := json.Unmarshal(params[0], &value); err != nil {
		return nil, errors.New("invalid params: transaction hash must be a string")
	}
	if !strictNile {
		id, err := decodeFixedHex(value, block.HashLen)
		if err != nil {
			return nil, fmt.Errorf("invalid params: transaction hash: %w", err)
		}
		return id, nil
	}
	if strings.HasPrefix(value, "0x") || strings.HasPrefix(value, "0X") {
		value = value[2:]
	}
	if len(value) == hex.EncodedLen(block.HashLen) {
		if id, err := hex.DecodeString(value); err == nil {
			return id, nil
		}
	}
	// null decodes to an empty string above and cannot pass the length check.
	return nil, fmt.Errorf("invalid params: transaction hash: want %d-byte hex", block.HashLen)
}
