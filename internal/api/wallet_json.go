package api

import (
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// walletJSON is request-local. Selector parsers set visible while validating
// the POST object, so presentation never needs a second read of the body.
type walletJSON struct {
	visible, asString bool
}

func walletFormat(r *http.Request) walletJSON {
	q := r.URL.Query()
	return walletJSON{
		visible:  strings.EqualFold(q.Get("visible"), "true"),
		asString: r.Method == http.MethodGet && strings.EqualFold(q.Get("int64_as_string"), "true"),
	}
}

// Both servlets use request.getParameter even for POST. Query parameters
// precede form values, and JSON bodies don't supply servlet parameters.
func walletListFormat(r *http.Request) walletJSON {
	f := walletFormat(r)
	if r.Method == http.MethodPost && !r.URL.Query().Has("visible") && r.ParseForm() == nil {
		f.visible = strings.EqualFold(r.PostForm.Get("visible"), "true")
	}
	return f
}

func (f walletJSON) write(w http.ResponseWriter, msg proto.Message) {
	out, err := f.message(msg)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "invalid local wallet encoding")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// Like JsonFormat, visit present protobuf fields using their original names.
// Transaction contracts need Util's unpacked representation instead of Any.
func (f walletJSON) message(msg proto.Message) (map[string]any, error) {
	out := make(map[string]any)
	var err error
	msg.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.FullName() == "protocol.Transaction.raw.contract" {
			return true
		}
		name := string(fd.Name())
		switch {
		case fd.IsMap():
			out[name], err = f.entries(fd, v.Map())
		case fd.IsList():
			list := v.List()
			items := make([]any, list.Len())
			for i := range items {
				items[i], err = f.value(fd, list.Get(i))
				if err != nil {
					return false
				}
			}
			out[name] = items
		default:
			out[name], err = f.value(fd, v)
		}
		return err == nil
	})
	if err != nil {
		return nil, err
	}
	switch m := msg.(type) {
	case *core.Block:
		id, err := block.ID(m)
		if err != nil {
			return nil, err
		}
		out["blockID"] = hex.EncodeToString(id)
	case *core.Transaction:
		if err := f.transaction(out, m); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (f walletJSON) transaction(out map[string]any, tx *core.Transaction) error {
	raw, ok := out["raw_data"].(map[string]any)
	if !ok {
		return errors.New("missing raw transaction")
	}
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(tx.GetRawData())
	if err != nil {
		return err
	}
	id := crypto.Sha256(data)
	out["txID"] = hex.EncodeToString(id)
	out["raw_data_hex"] = hex.EncodeToString(data)
	contracts := make([]any, 0, len(tx.GetRawData().GetContract()))
	for _, c := range tx.GetRawData().GetContract() {
		p := c.GetParameter()
		typ := c.GetType().String()
		if p == nil || string(p.MessageName()) != "protocol."+typ {
			return errors.New("invalid contract type")
		}
		decoded, err := p.UnmarshalNew()
		if err != nil {
			return err
		}
		value, err := f.message(decoded)
		if err != nil {
			return err
		}
		if deploy, ok := decoded.(*core.CreateSmartContract); ok {
			hash := crypto.Keccak256(id, deploy.GetOwnerAddress())
			out["contract_address"] = hex.EncodeToString(append([]byte{address.Prefix}, hash[12:]...))
		}
		item := map[string]any{"type": typ, "parameter": map[string]any{"type_url": p.TypeUrl, "value": value}}
		if c.GetPermissionId() > 0 {
			item["Permission_id"] = c.GetPermissionId()
		}
		contracts = append(contracts, item)
	}
	raw["contract"] = contracts
	return nil
}

// All maps reachable from these Wallet messages have int64 values and
// string (assets) or int64 (proposal parameters) keys.
func (f walletJSON) entries(fd protoreflect.FieldDescriptor, m protoreflect.Map) (any, error) {
	keys := make([]protoreflect.MapKey, 0, m.Len())
	m.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool { keys = append(keys, k); return true })
	slices.SortFunc(keys, func(a, b protoreflect.MapKey) int { return strings.Compare(a.String(), b.String()) })
	type entry struct {
		Key   any `json:"key"`
		Value any `json:"value"`
	}
	entries := make([]entry, 0, len(keys))
	for _, k := range keys {
		key, err := f.value(fd.MapKey(), k.Value())
		if err != nil {
			return nil, err
		}
		value, err := f.value(fd.MapValue(), m.Get(k))
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry{key, value})
	}
	return entries, nil
}

func (f walletJSON) value(fd protoreflect.FieldDescriptor, v protoreflect.Value) (any, error) {
	switch fd.Kind() {
	case protoreflect.MessageKind:
		return f.message(v.Message().Interface())
	case protoreflect.BytesKind:
		return f.bytes(fd, v.Bytes()), nil
	case protoreflect.StringKind:
		if !utf8.ValidString(v.String()) {
			return nil, errors.New("invalid UTF-8")
		}
	case protoreflect.EnumKind:
		if e := fd.Enum().Values().ByNumber(v.Enum()); e != nil {
			return string(e.Name()), nil
		}
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		if f.asString {
			return strconv.FormatInt(v.Int(), 10), nil
		}
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		if f.asString {
			return strconv.FormatUint(v.Uint(), 10), nil
		}
	}
	return v.Interface(), nil
}

func (f walletJSON) bytes(fd protoreflect.FieldDescriptor, b []byte) string {
	if !f.visible {
		if fd.FullName() == "protocol.Account.asset_issued_ID" {
			return string(b)
		}
		return hex.EncodeToString(b)
	}
	// GetTransactionInfoByIdServlet left-pads short EVM log addresses.
	if fd.FullName() == "protocol.TransactionInfo.Log.address" && len(b) > 0 && len(b) <= address.HashLength {
		var a address.Address
		a[0] = address.Prefix
		copy(a[len(a)-len(b):], b)
		return a.Base58()
	}
	switch fd.Name() {
	case "address", "owner_address", "ownerAddress", "to_address", "account_address", "vote_address",
		"contract_address", "origin_address", "receiver_address", "witness_address", "caller_address",
		"transferTo_address", "transparent_from_address", "transparent_to_address":
		if len(b) <= 128 {
			return address.EncodeBase58Check(b)
		}
	case "account_name", "account_id", "asset_issued_name", "asset_issued_ID", "asset_name", "url", "update_url", "name",
		"abbr", "description", "first_token_id", "second_token_id", "token_id", "sell_token_id", "buy_token_id", "permission_name", "resMessage":
		if utf8.Valid(b) {
			return string(b)
		}
	}
	return hex.EncodeToString(b)
}
