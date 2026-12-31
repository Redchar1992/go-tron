package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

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
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&obj); err != nil {
		return err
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
				m[e["key"].(string)] = e["value"]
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
