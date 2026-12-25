package nileobserve

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// object rejects ambiguous duplicate fields, including in raw_data. Large
// peripheral fields (e.g. transactions) are never interpreted or returned.
func object(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok {
			return nil, errors.New("invalid object key")
		}
		if _, exists := fields[key]; exists {
			return nil, errors.New("duplicate object field")
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, errors.New("invalid object value")
		}
		fields[key] = v
	}
	if _, err := d.Token(); err != nil {
		return nil, errors.New("unterminated JSON object")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON data")
	}
	return fields, nil
}

func field[T any](m map[string]json.RawMessage, key string, optional bool) (T, error) {
	var v T
	b, ok := m[key]
	if !ok && optional {
		return v, nil
	}
	if !ok || bytes.Equal(b, []byte("null")) || json.Unmarshal(b, &v) != nil {
		return v, fmt.Errorf("missing or invalid %s", key)
	}
	return v, nil
}

func hexField(m map[string]json.RawMessage, key string, size int, optional bool) ([]byte, error) {
	s, err := field[string](m, key, optional)
	if err != nil {
		return nil, err
	}
	if optional && s == "" {
		return nil, nil
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) == 0 || (size >= 0 && len(b) != size) {
		return nil, fmt.Errorf("invalid %s bytes", key)
	}
	return b, nil
}

func parseHeader(body []byte) (Header, error) {
	return parseHeaderWithRecord(body, nil)
}

func parseHeaderWithRecord(body []byte, record *recordedHeader) (Header, error) {
	return parseHeaderInto(body, record, new(core.BlockHeaderRaw))
}

// parseHeaderInto also exposes the validated raw fields to callers comparing
// two complete headers, without deserializing a second time.
func parseHeaderInto(body []byte, record *recordedHeader, h *core.BlockHeaderRaw) (Header, error) {
	m, err := object(body)
	if err != nil {
		return Header{}, err
	}
	id, err := hexField(m, "blockID", 32, false)
	if err != nil {
		return Header{}, err
	}
	wrapper, err := object(m["block_header"])
	if err != nil {
		return Header{}, errors.New("invalid block_header")
	}
	fields, err := object(wrapper["raw_data"])
	if err != nil {
		return Header{}, fmt.Errorf("invalid header raw_data: %w", err)
	}
	for name := range fields {
		switch name {
		case "number", "timestamp", "witness_id", "version", "parentHash", "txTrieRoot", "witness_address", "accountStateRoot":
		default:
			return Header{}, errors.New("unsupported raw header field")
		}
	}
	if h.Number, err = field[int64](fields, "number", true); err != nil {
		return Header{}, err
	}
	if h.Timestamp, err = field[int64](fields, "timestamp", true); err != nil {
		return Header{}, err
	}
	if h.WitnessId, err = field[int64](fields, "witness_id", true); err != nil {
		return Header{}, err
	}
	if h.Version, err = field[int32](fields, "version", true); err != nil {
		return Header{}, err
	}
	if h.TxTrieRoot, err = hexField(fields, "txTrieRoot", 32, false); err != nil {
		return Header{}, err
	}
	if h.ParentHash, err = hexField(fields, "parentHash", 32, false); err != nil {
		return Header{}, err
	}
	if h.AccountStateRoot, err = hexField(fields, "accountStateRoot", 32, true); err != nil {
		return Header{}, err
	}
	// The historical Nile genesis witness is not a normal 21-byte address.
	sz := 21
	if h.Number == 0 {
		sz = -1
	}
	if h.WitnessAddress, err = hexField(fields, "witness_address", sz, false); err != nil {
		return Header{}, err
	}
	if h.Number < 0 || h.Timestamp < 0 || h.Version < 0 || h.WitnessId < 0 ||
		block.NumberFromID(id) != h.Number {
		return Header{}, errors.New("invalid header height or fields")
	}
	parent := hex.EncodeToString(h.ParentHash)
	if h.Number > 0 && (h.Timestamp == 0 || h.WitnessAddress[0] != 0x41 ||
		block.NumberFromID(h.ParentHash) != h.Number-1 || parent == strings.Repeat("0", 64) ||
		(h.Number == 1 && parent != config.NileGenesisID)) {
		return Header{}, errors.New("invalid header timestamp, witness or parent")
	}
	recomputed, err := block.IDFromHeaderRaw(h)
	if err != nil || !bytes.Equal(recomputed, id) {
		return Header{}, errors.New("declared blockID does not match raw header")
	}
	header := Header{Height: h.Number, ID: hex.EncodeToString(id), TimestampMS: h.Timestamp, Parent: parent}
	if record != nil {
		record.BlockID = header.ID
		record.BlockHeader.RawData = fields // already checked against the raw_data whitelist above
	}
	return header, nil
}
