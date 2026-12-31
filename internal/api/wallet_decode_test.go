package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Decode the HTTP fixtures independently of the server formatter so the
// existing full-message equality assertions remain meaningful. UseNumber
// preserves selectors above 2^53. Unknown header fields affect blockID but are omitted from JSON.
func decodeWalletResponse(body []byte, dst proto.Message) error {
	if !json.Valid(body) {
		return fmt.Errorf("invalid wallet JSON")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	value, err := walletJSONValue(d)
	if err != nil {
		return err
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("expected wallet object")
	}
	id, _ := obj["blockID"].(string)
	if _, ok := dst.(*core.Block); ok {
		delete(obj, "blockID")
	}
	if err := normalizeWalletFields(obj); err != nil {
		return err
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	if err := protojson.Unmarshal(data, dst); err != nil {
		return err
	}
	if _, ok := dst.(*core.Block); ok {
		got, err := hex.DecodeString(id)
		if err != nil || len(got) != block.HashLen || strings.ToLower(id) != id {
			return fmt.Errorf("incorrect blockID %v", id)
		}
	}
	return nil
}

// json.Valid has checked the syntax. Build objects from decoded tokens so
// repeated (including escaped) names cannot be overwritten by Decode.
func walletJSONValue(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		obj := make(map[string]any)
		for d.More() {
			name, err := d.Token()
			if err != nil {
				return nil, err
			}
			key := name.(string)
			if _, exists := obj[key]; exists {
				return nil, fmt.Errorf("duplicate wallet field %q", key)
			}
			obj[key], err = walletJSONValue(d)
			if err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return obj, err
	case json.Delim('['):
		items := []any{}
		seen := make(map[string]bool)
		for d.More() {
			item, err := walletJSONValue(d)
			if err != nil {
				return nil, err
			}
			// Wallet maps are arrays of {key,value} entries. Check them
			// before normalization can collapse entries to a Go map.
			if entry, ok := item.(map[string]any); ok {
				key, hasKey := entry["key"]
				if _, hasValue := entry["value"]; hasKey && hasValue {
					name := fmt.Sprint(key)
					if seen[name] {
						return nil, fmt.Errorf("duplicate wallet map key %q", name)
					}
					seen[name] = true
				}
			}
			items = append(items, item)
		}
		_, err = d.Token()
		return items, err
	default:
		return token, nil
	}
}

func normalizeWalletFields(obj map[string]any) error {
	if raw, ok := obj["raw_data"].(map[string]any); ok && obj["block_header"] == nil && (obj["txID"] != nil || obj["raw_data_hex"] != nil || raw["contract"] != nil) {
		text, ok := obj["raw_data_hex"].(string)
		wire, err := hex.DecodeString(text)
		if !ok || err != nil || fmt.Sprintf("%x", sha256.Sum256(wire)) != obj["txID"] {
			return fmt.Errorf("incorrect txID/raw_data_hex: %v", obj)
		}
		delete(obj, "txID")
		delete(obj, "raw_data_hex")
	}
	for k, v := range obj {
		switch k {
		case "parameter":
			p := v.(map[string]any)
			value := p["value"].(map[string]any)
			value["@type"] = p["type_url"]
			obj[k] = value
			v = value
		case "parentHash", "txTrieRoot", "accountStateRoot", "witness_signature", "id", "data", "account_name", "ref_block_bytes", "ref_block_hash", "address", "owner_address", "to_address", "witness_address":
			text := v.(string)
			b, err := hex.DecodeString(text)
			if err != nil && (k == "address" || k == "witness_address" || k == "owner_address" || k == "to_address") {
				b, err = address.DecodeBase58Check(text)
			}
			if err != nil {
				return err
			}
			obj[k] = b
		case "signature", "contractResult", "topics":
			for i, s := range v.([]any) {
				b, err := hex.DecodeString(s.(string))
				if err != nil {
					return err
				}
				v.([]any)[i] = b
			}
		case "cancel_unfreezeV2_amount":
			m := make(map[string]any)
			for _, item := range v.([]any) {
				e := item.(map[string]any)
				key, ok := e["key"].(string)
				if !ok || e["value"] == nil {
					return fmt.Errorf("invalid wallet map entry")
				}
				m[key] = e["value"]
			}
			obj[k] = m
		}
		switch child := v.(type) {
		case map[string]any:
			if err := normalizeWalletFields(child); err != nil {
				return err
			}
		case []any:
			for _, item := range child {
				if m, ok := item.(map[string]any); ok {
					if err := normalizeWalletFields(m); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func TestDecodeWalletResponseDuplicateKeys(t *testing.T) {
	for _, body := range []string{
		`{"fee":1,"fee":2}`,
		`{"log":[{"data":"00","d\u0061ta":"01"}]}`,
		`{"cancel_unfreezeV2_amount":[{"key":"ENERGY","value":1},{"key":"ENERGY","value":2}]}`,
	} {
		if err := decodeWalletResponse([]byte(body), new(core.TransactionInfo)); err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Errorf("expected duplicate error for %s, got %v", body, err)
		}
	}
}
