package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Optional read capability: code and the matching local account/head
// evidence are observed together. No Account or HeadBlock fallback.
type localContractCodeReader interface {
	LocalContractCodeAtHead([]byte) ([]byte, address.Address, *core.BlockHeaderRaw, [block.HashLen]byte, [block.HashLen]byte, error)
}

var (
	errRPCCodeUnavailable = &rpcIdentityError{-32001, "local runtime code view is unavailable"}
	errRPCCodeRead        = &rpcIdentityError{-32603, "could not verify local runtime code"}
	errRPCCodeAddress     = &rpcIdentityError{-32011, "local runtime code does not match requested address"}
)

func (s *Server) rpcRuntimeCode(b Backend, revision uint64, params []json.RawMessage) (any, error) {
	identity, err := s.rpcNetworkIdentity()
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, errors.New("method not found: eth_getCode")
	}
	target, err := parseNileCodeParams(params)
	if err != nil {
		return nil, err
	}
	reader, ok := b.(localContractCodeReader)
	if !ok {
		return nil, errRPCCodeUnavailable
	}
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	code, resolved, header, headID, genesisID, err := reader.LocalContractCodeAtHead(target.Bytes())
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	if err != nil {
		return nil, errRPCCodeRead
	}
	if header == nil || genesisID == ([block.HashLen]byte{}) {
		return nil, errRPCCodeUnavailable
	}
	if hex.EncodeToString(genesisID[:]) != identity.GenesisID {
		return nil, errRPCIdentityMismatch
	}
	id, err := checkedNileHeaderID(header)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(headID[:], id) {
		return nil, errRPCBlockHeader
	}
	if err := checkHeaderAnchor(header, id, identity.GenesisID); err != nil {
		return nil, err
	}
	if resolved != target {
		return nil, errRPCCodeAddress
	}
	encoded := "0x" + hex.EncodeToString(code)
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	return encoded, nil
}

func parseNileCodeParams(params []json.RawMessage) (address.Address, error) {
	var value, tag *string
	if len(params) != 2 || json.Unmarshal(params[0], &value) != nil || value == nil ||
		json.Unmarshal(params[1], &tag) != nil || tag == nil {
		return address.Address{}, errors.New("invalid params: expected one address and latest")
	}
	// Matching the ASCII byte length excludes Unicode folds such as ſ.
	if len(*tag) != len("latest") || !strings.EqualFold(*tag, "latest") {
		return address.Address{}, errors.New("invalid params: runtime code is only available at latest")
	}
	text := *value
	if strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
		text = text[2:]
	}
	if len(text) == 2*address.HashLength || len(text) == 2*address.Length {
		raw, err := hex.DecodeString(text)
		if err == nil {
			if len(raw) == address.HashLength {
				return address.FromHash(raw)
			}
			if addr, err := address.FromBytes(raw); err == nil {
				return addr, nil
			}
		}
	}
	return address.Address{}, errors.New("invalid params: expected a 20-byte or canonical Nile hex address")
}
