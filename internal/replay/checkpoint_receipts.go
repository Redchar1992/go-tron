package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// encoding/json also accepts case-insensitive spellings for struct keys.
// The independent receipt reader uses exact field names.
var receiptKeys = func() map[string]string {
	keys := make(map[string]string)
	for _, typ := range []reflect.Type{reflect.TypeFor[blockInfo](), reflect.TypeFor[bulkResource](), reflect.TypeFor[ReceiptLog]()} {
		for i := 0; i < typ.NumField(); i++ {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			keys[strings.ToLower(name)] = name
		}
	}
	return keys
}()

// Keep the original HTTP bytes, including unmodelled fields. Reject JSON
// ambiguities which could give Go and a second reviewer different oracles.
func decodeCheckpointReceipts(raw []byte, out *[]blockInfo) error {
	if !utf8.Valid(raw) {
		return errors.New("non-UTF-8 receipt archive")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return checkReceiptValue(d)
}

func checkReceiptValue(d *json.Decoder) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	switch tok {
	case nil:
		return errors.New("null value in receipt archive")
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			fold := strings.ToLower(name)
			if exact, ok := receiptKeys[fold]; ok && name != exact {
				return fmt.Errorf("noncanonical receipt key %q", name)
			}
			if seen[fold] {
				return fmt.Errorf("duplicate receipt key %q", name)
			}
			seen[fold] = true
			if err := checkReceiptValue(d); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for d.More() {
			if err := checkReceiptValue(d); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.Token()
	return err
}

func sameHexList(values []string, raw [][]byte) bool {
	if len(values) != len(raw) {
		return false
	}
	for i, v := range values {
		if v != HexBytes(raw[i]) {
			return false
		}
	}
	return true
}

// Check the overlap of the HTTP receipt and Java's TransactionInfo. Missing
// totals/penalties stay missing; an explicit zero IS a measurement.
func (r blockInfo) matchObservation(id string, obs CheckpointObservation) error {
	info := obs.Info
	if info == nil || info.Receipt == nil || r.Resource == nil ||
		r.ID != id || id != HexBytes(info.Id) || r.BlockNumber != info.BlockNumber || r.BlockTimeStamp != info.BlockTimeStamp {
		return errors.New("HTTP/Java identity mismatch or missing receipt")
	}
	overall := r.Overall
	if overall == "" {
		overall = "SUCESS" // protocol spelling of the omitted default
	}
	a, b := r.Resource, info.Receipt
	result := b.Result.String()
	if b.Result == core.Transaction_Result_DEFAULT {
		result = ""
	}
	if overall != info.Result.String() || a.Result != result || r.ResMessageHex != HexBytes(info.ResMessage) ||
		r.ContractAddress != HexBytes(info.ContractAddress) || !sameHexList(r.ContractResult, info.ContractResult) {
		return errors.New("HTTP/Java result mismatch")
	}
	if (result != "") != (obs.Writes != nil) || (result != "SUCCESS" && len(obs.Writes) != 0) {
		return errors.New("missing or unexpected committed storage")
	}
	if r.Fee != info.Fee || a.NetUsage != b.NetUsage || a.NetFee != b.NetFee || a.EnergyFee != b.EnergyFee ||
		a.EnergyUsage != b.EnergyUsage || a.OriginEnergyUsage != b.OriginEnergyUsage ||
		(a.EnergyUsageTotal != nil && *a.EnergyUsageTotal != b.EnergyUsageTotal) ||
		(a.EnergyPenaltyTotal != nil && *a.EnergyPenaltyTotal != b.EnergyPenaltyTotal) {
		return errors.New("HTTP/Java fee or resource mismatch")
	}
	if len(r.Logs) != len(info.Log) {
		return errors.New("HTTP/Java log count mismatch")
	}
	for i, l := range r.Logs {
		want := info.Log[i]
		if want == nil || l.Address != HexBytes(want.Address) || l.Data != HexBytes(want.Data) ||
			!sameHexList(l.Topics, want.Topics) {
			return fmt.Errorf("HTTP/Java log %d mismatch", i)
		}
	}
	return nil
}
