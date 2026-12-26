package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Redchar1992/go-tron/internal/block"
)

// RPCLog represents one canonical EVM/TVM event log returned by eth_getLogs.
type RPCLog struct {
	Address          [20]byte
	Topics           [][32]byte
	Data             []byte
	BlockNumber      int64
	BlockHash        [block.HashLen]byte
	TransactionHash  [32]byte
	TransactionIndex uint32
	LogIndex         uint32
}

type constantCallBackend interface {
	ConstantCall(from, to, data []byte, value int64, blockNum *int64) ([]byte, bool, error)
}

type logFilterBackend interface {
	FilterLogs(fromBlock, toBlock int64, addresses [][20]byte, topics [][][32]byte) ([]RPCLog, error)
}

// ServeJSONRPCForTest invokes the JSON-RPC HTTP handler directly in cross-package tests.
func (s *Server) ServeJSONRPCForTest(w http.ResponseWriter, r *http.Request) {
	s.handleJSONRPC(w, r)
}

func (s *Server) rpcEthCall(b Backend, params []json.RawMessage) (any, error) {
	if len(params) == 0 {
		return nil, errors.New("invalid params: missing call object")
	}
	var obj struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Data  string `json:"data"`
		Input string `json:"input"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(params[0], &obj); err != nil {
		return nil, fmt.Errorf("invalid params: call object: %w", err)
	}
	if strings.TrimSpace(obj.To) == "" {
		return nil, errors.New("invalid params: missing target address 'to'")
	}
	toAddr, err := parseAddress(obj.To)
	if err != nil {
		return nil, fmt.Errorf("invalid params: to: %w", err)
	}
	var fromAddr []byte
	if strings.TrimSpace(obj.From) != "" {
		fromAddr, err = parseAddress(obj.From)
		if err != nil {
			return nil, fmt.Errorf("invalid params: from: %w", err)
		}
	}
	rawData := obj.Data
	if rawData == "" {
		rawData = obj.Input
	}
	var data []byte
	if rawData != "" {
		rawData = strings.TrimPrefix(strings.TrimPrefix(rawData, "0x"), "0X")
		if len(rawData)%2 == 1 {
			rawData = "0" + rawData
		}
		data, err = hex.DecodeString(rawData)
		if err != nil {
			return nil, fmt.Errorf("invalid params: data hex: %w", err)
		}
	}
	var callVal int64
	if strings.TrimSpace(obj.Value) != "" {
		v, err := parseHexInt64(obj.Value)
		if err != nil || v < 0 {
			return nil, errors.New("invalid params: invalid value")
		}
		callVal = v
	}
	var blockNum *int64
	if len(params) >= 2 && len(bytes.TrimSpace(params[1])) > 0 && string(bytes.TrimSpace(params[1])) != "null" {
		n, isLatest, err := parseRPCBlockTag(params[1])
		if err != nil {
			return nil, err
		}
		if !isLatest {
			blockNum = &n
		}
	}
	caller, ok := b.(constantCallBackend)
	if !ok {
		return nil, errors.New("eth_call is not available on this backend")
	}
	out, reverted, err := caller.ConstantCall(fromAddr, toAddr, data, callVal, blockNum)
	if err != nil {
		return nil, &rpcIdentityError{code: -32000, message: fmt.Sprintf("execution reverted: %v", err)}
	}
	if reverted {
		return nil, &rpcIdentityError{code: -32000, message: fmt.Sprintf("execution reverted: 0x%x", out)}
	}
	return "0x" + hex.EncodeToString(out), nil
}

func (s *Server) rpcEthGetLogs(b Backend, params []json.RawMessage) (any, error) {
	if len(params) == 0 {
		return nil, errors.New("invalid params: missing log filter object")
	}
	var filter struct {
		FromBlock json.RawMessage `json:"fromBlock"`
		ToBlock   json.RawMessage `json:"toBlock"`
		BlockHash string          `json:"blockHash"`
		Address   json.RawMessage `json:"address"`
		Topics    json.RawMessage `json:"topics"`
	}
	if err := json.Unmarshal(params[0], &filter); err != nil {
		return nil, fmt.Errorf("invalid params: log filter: %w", err)
	}
	reader, ok := b.(logFilterBackend)
	if !ok {
		return nil, errors.New("eth_getLogs is not available on this backend")
	}
	var fromBlock, toBlock int64 = -1, -1
	if strings.TrimSpace(filter.BlockHash) != "" {
		bh := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(filter.BlockHash), "0x"), "0X")
		id, err := hex.DecodeString(bh)
		if err != nil || len(id) != block.HashLen {
			return nil, errors.New("invalid params: blockHash must be 32-byte hex")
		}
		br, ok := b.(blockBackend)
		if !ok {
			return []map[string]any{}, nil
		}
		blk, err := br.BlockByID(id)
		if err != nil || blk == nil || blk.GetBlockHeader().GetRawData() == nil {
			return []map[string]any{}, nil
		}
		num := blk.GetBlockHeader().GetRawData().GetNumber()
		fromBlock, toBlock = num, num
	} else {
		if len(bytes.TrimSpace(filter.FromBlock)) > 0 {
			n, isLatest, err := parseRPCBlockTag(filter.FromBlock)
			if err != nil {
				return nil, err
			}
			if !isLatest {
				fromBlock = n
			}
		}
		if len(bytes.TrimSpace(filter.ToBlock)) > 0 {
			n, isLatest, err := parseRPCBlockTag(filter.ToBlock)
			if err != nil {
				return nil, err
			}
			if !isLatest {
				toBlock = n
			}
		}
	}

	addresses, err := parseLogFilterAddresses(filter.Address)
	if err != nil {
		return nil, err
	}
	topics, err := parseLogFilterTopics(filter.Topics)
	if err != nil {
		return nil, err
	}

	logs, err := reader.FilterLogs(fromBlock, toBlock, addresses, topics)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(logs))
	for _, lg := range logs {
		tpHex := make([]string, len(lg.Topics))
		for i, tp := range lg.Topics {
			tpHex[i] = "0x" + hex.EncodeToString(tp[:])
		}
		out = append(out, map[string]any{
			"address":          "0x" + hex.EncodeToString(lg.Address[:]),
			"topics":           tpHex,
			"data":             "0x" + hex.EncodeToString(lg.Data),
			"blockNumber":      quantity(lg.BlockNumber),
			"blockHash":        "0x" + hex.EncodeToString(lg.BlockHash[:]),
			"transactionHash":  "0x" + hex.EncodeToString(lg.TransactionHash[:]),
			"transactionIndex": quantity(int64(lg.TransactionIndex)),
			"logIndex":         quantity(int64(lg.LogIndex)),
			"removed":          false,
		})
	}
	return out, nil
}

func parseRPCBlockTag(raw json.RawMessage) (int64, bool, error) {
	var tag string
	if err := json.Unmarshal(raw, &tag); err != nil {
		return 0, false, errors.New("invalid params: block tag must be a string")
	}
	tag = strings.TrimSpace(tag)
	switch strings.ToLower(tag) {
	case "", "latest", "pending", "safe", "finalized":
		return -1, true, nil
	case "earliest":
		return 0, false, nil
	default:
		n, err := parseHexInt64(tag)
		if err != nil || n < 0 {
			return 0, false, fmt.Errorf("invalid params: bad block tag %q", tag)
		}
		return n, false, nil
	}
}

func parseHexInt64(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		return strconv.ParseInt(s[2:], 16, 64)
	}
	return strconv.ParseInt(s, 10, 64)
}

func parseLogFilterAddresses(raw json.RawMessage) ([][20]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var list []string
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, errors.New("invalid params: address array")
		}
	} else {
		var single string
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil, errors.New("invalid params: address string")
		}
		if single != "" {
			list = []string{single}
		}
	}
	out := make([][20]byte, 0, len(list))
	for _, s := range list {
		addr, err := parseAddress(s)
		if err != nil {
			return nil, fmt.Errorf("invalid params: address %q: %w", s, err)
		}
		var a20 [20]byte
		if len(addr) == 21 && addr[0] == 0x41 {
			copy(a20[:], addr[1:])
		} else if len(addr) == 20 {
			copy(a20[:], addr)
		} else {
			return nil, fmt.Errorf("invalid params: unsupported address length %d", len(addr))
		}
		out = append(out, a20)
	}
	return out, nil
}

func parseLogFilterTopics(raw json.RawMessage) ([][][32]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var outer []json.RawMessage
	if err := json.Unmarshal(trimmed, &outer); err != nil {
		return nil, errors.New("invalid params: topics must be an array")
	}
	out := make([][][32]byte, len(outer))
	for i, item := range outer {
		t := bytes.TrimSpace(item)
		if len(t) == 0 || bytes.Equal(t, []byte("null")) {
			continue
		}
		var strs []string
		if t[0] == '[' {
			if err := json.Unmarshal(t, &strs); err != nil {
				return nil, errors.New("invalid params: topic sub-array")
			}
		} else {
			var single string
			if err := json.Unmarshal(t, &single); err != nil {
				return nil, errors.New("invalid params: topic hex string")
			}
			strs = []string{single}
		}
		opts := make([][32]byte, 0, len(strs))
		for _, s := range strs {
			h := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "0x"), "0X")
			b, err := hex.DecodeString(h)
			if err != nil || len(b) != 32 {
				return nil, fmt.Errorf("invalid params: topic %q must be 32-byte hex", s)
			}
			var t32 [32]byte
			copy(t32[:], b)
			opts = append(opts, t32)
		}
		out[i] = opts
	}
	return out, nil
}
