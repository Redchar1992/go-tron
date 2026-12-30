package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/Redchar1992/go-tron/internal/address"
)

var (
	accountRequestMethod    = &walletAccountFailure{http.StatusMethodNotAllowed, "account lookup requires GET or POST"}
	accountRequestBadQuery  = &walletAccountFailure{http.StatusBadRequest, "invalid account query"}
	accountRequestGetBody   = &walletAccountFailure{http.StatusBadRequest, "GET account lookup does not accept a request body"}
	accountRequestOneTarget = &walletAccountFailure{http.StatusBadRequest, "provide exactly one account address"}
	accountRequestPostQuery = &walletAccountFailure{http.StatusBadRequest, "use only the request body for account address and visible mode"}
	accountRequestMedia     = &walletAccountFailure{http.StatusUnsupportedMediaType, "account lookup POST requires UTF-8 application/json"}
	accountRequestJSON      = &walletAccountFailure{http.StatusBadRequest, "expected one JSON object with an address string and optional visible boolean"}
	accountRequestForm      = &walletAccountFailure{http.StatusBadRequest, "expected a form with one address and optional visible boolean"}
	accountRequestTooLarge  = &walletAccountFailure{http.StatusRequestEntityTooLarge, "account request body is too large"}
	errAccountRequestShape  = errors.New("invalid account request object")
)

func parseNileHTTPAccountTarget(r *http.Request) ([]byte, *walletAccountFailure) {
	return parseHTTPAccountTarget(r, false)
}

// Only getaccountresource accepts form submissions. Both POST formats use
// the same address validation and reject targets supplied in the query.
func parseHTTPAccountTarget(r *http.Request, allowForm bool) ([]byte, *walletAccountFailure) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return nil, accountRequestMethod
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, accountRequestBadQuery
	}
	if r.Method == http.MethodGet {
		// Refuse even an unannounced body rather than silently selecting the
		// URL address from a request carrying two potential sources.
		if r.ContentLength > 0 {
			return nil, accountRequestGetBody
		}
		if r.Body != nil {
			var b [1]byte
			if _, err := io.ReadFull(r.Body, b[:]); err != io.EOF {
				return nil, accountRequestGetBody
			}
		}
		values := query["address"]
		if len(values) != 1 {
			return nil, accountRequestOneTarget
		}
		// Allow all existing GET forms, including 0x and outer whitespace.
		// Valid Base58Check is shorter than native hex; don't decode an
		// arbitrary-length integer with the shared address parser.
		if len(strings.TrimSpace(values[0])) > hex.EncodedLen(address.Length)+2 {
			return nil, walletAccountBadAddress
		}
		addr, err := parseAddress(values[0])
		if err != nil {
			return nil, walletAccountBadAddress
		}
		return addr, nil
	}

	if query.Has("address") || query.Has("visible") {
		return nil, accountRequestPostQuery
	}
	contentTypes := r.Header.Values("Content-Type")
	if len(contentTypes) != 1 {
		return nil, accountRequestMedia
	}
	media, params, err := mime.ParseMediaType(contentTypes[0])
	if err != nil || (len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) {
		return nil, accountRequestMedia
	}
	decode, invalid := readNileAccountObject, accountRequestJSON
	if allowForm && media == "application/x-www-form-urlencoded" {
		decode, invalid = readAccountResourceForm, accountRequestForm
	} else if media != "application/json" {
		return nil, accountRequestMedia
	}
	if r.Body == nil {
		return nil, invalid
	}
	// The body is already bounded by httpHandler's MaxBytesReader.
	raw, visible, err := decode(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, accountRequestTooLarge
		}
		return nil, invalid
	}
	if len(raw) > hex.EncodedLen(address.Length) {
		return nil, walletAccountBadAddress
	}
	var addr address.Address
	if visible {
		addr, err = address.FromBase58(raw)
	} else {
		var data []byte
		data, err = hex.DecodeString(raw)
		if err == nil {
			addr, err = address.FromBytes(data)
		}
	}
	if err != nil {
		return nil, walletAccountBadAddress
	}
	return addr.Bytes(), nil
}

func readAccountResourceForm(body io.Reader) (string, bool, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return "", false, err
	}
	// Bound the number of pairs before allocating a map for untrusted keys.
	form := string(data)
	if strings.Count(form, "&") > 1 {
		return "", false, errAccountRequestShape
	}
	fields, err := url.ParseQuery(form)
	if err != nil || len(fields["address"]) != 1 {
		return "", false, errAccountRequestShape
	}
	if !fields.Has("visible") && len(fields) == 1 {
		return fields.Get("address"), false, nil
	}
	switch fields.Get("visible") {
	case "true":
		return fields.Get("address"), true, nil
	case "false":
		return fields.Get("address"), false, nil
	default:
		return "", false, errAccountRequestShape
	}
}

func readNileAccountObject(body io.Reader) (raw string, visible bool, err error) {
	dec := json.NewDecoder(body)
	start, err := dec.Token()
	if err != nil {
		return "", false, err
	}
	if start != json.Delim('{') {
		return "", false, errAccountRequestShape
	}
	haveAddress, haveVisible := false, false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return "", false, err
		}
		var ok bool
		switch key {
		case "address":
			if haveAddress {
				return "", false, errAccountRequestShape
			}
			val, err := dec.Token()
			if err != nil {
				return "", false, err
			}
			raw, ok = val.(string)
			haveAddress = ok
		case "visible":
			if haveVisible {
				return "", false, errAccountRequestShape
			}
			val, err := dec.Token()
			if err != nil {
				return "", false, err
			}
			visible, ok = val.(bool)
			haveVisible = ok
		}
		if !ok {
			return "", false, errAccountRequestShape
		}
	}
	end, err := dec.Token()
	if err != nil {
		return "", false, err
	}
	if end != json.Delim('}') || !haveAddress {
		return "", false, errAccountRequestShape
	}
	// Check EOF, including any trailing whitespace, before using the target.
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return "", false, err
		}
		return "", false, errAccountRequestShape
	}
	return raw, visible, nil
}
