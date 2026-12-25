package api

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const nileRPCEnvelopeLimit = 4 << 20

type nileRPCMember uint8

const (
	nileRPCVersionMember nileRPCMember = 1 << iota
	nileRPCIDMember
	nileRPCMethodMember
	nileRPCParamsMember
)

func criticalNileRPCMember(name string) nileRPCMember {
	// encoding/json can bind the tagged struct fields case-insensitively.
	// Compare the decoded field name, including Unicode case folding.
	switch {
	case strings.EqualFold(name, "jsonrpc"):
		return nileRPCVersionMember
	case strings.EqualFold(name, "id"):
		return nileRPCIDMember
	case strings.EqualFold(name, "method"):
		return nileRPCMethodMember
	case strings.EqualFold(name, "params"):
		return nileRPCParamsMember
	default:
		return 0
	}
}

// decodeNileRPCEnvelope validates the outer request only. On failure, the
// returned request may carry a uniquely determined ID for the error, but
// must not be dispatched.
func decodeNileRPCEnvelope(body io.Reader) (rpcRequest, bool) {
	if body == nil {
		return rpcRequest{}, false
	}
	// Read through EOF or fail. The extra byte also detects an over-limit
	// body when this helper is used without the HTTP MaxBytesReader.
	input, readErr := io.ReadAll(io.LimitReader(body, nileRPCEnvelopeLimit+1))
	d := json.NewDecoder(bytes.NewReader(input))
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return rpcRequest{}, false
	}

	var id json.RawMessage
	var seen, repeated nileRPCMember
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return rpcRequest{}, false
		}
		// Consume the whole value without inspecting nested keys or strings.
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return rpcRequest{}, false
		}
		member := criticalNileRPCMember(name)
		if seen&member != 0 {
			repeated |= member
		} else if member == nileRPCIDMember {
			id = value
		}
		seen |= member
	}
	closeToken, err := d.Token()
	if err != nil || closeToken != json.Delim('}') {
		return rpcRequest{}, false
	}
	if repeated&nileRPCIDMember != 0 {
		id = nil
	}
	end := d.InputOffset()
	// Only JSON whitespace may follow the object. A second possible
	// request envelope cannot be attributed to the first object's ID.
	tail := bytes.Trim(input[end:], " \t\r\n")
	if len(tail) != 0 && (tail[0] == '{' || tail[0] == '[') {
		id = nil
	}
	if repeated != 0 || len(tail) != 0 || readErr != nil || len(input) > nileRPCEnvelopeLimit {
		return rpcRequest{ID: id}, false
	}

	// Keep the existing struct decoding and field type/error semantics,
	// including an opaque RawMessage ID, after ruling out ambiguities.
	var req rpcRequest
	err = json.Unmarshal(input[:end], &req)
	return req, err == nil
}
