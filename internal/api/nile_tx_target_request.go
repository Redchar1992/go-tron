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

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Redchar1992/go-tron/internal/block"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
)

// Keep the existing narrower parseBytesParam body cap, in addition to the
// HTTP middleware's limit. Unlike LimitReader, signal excess input.
const nileTransactionBodyLimit = 1 << 20

var (
	txTargetMethod    = &walletTransactionFailure{http.StatusMethodNotAllowed, "transaction lookup requires GET or POST"}
	txTargetBadQuery  = &walletTransactionFailure{http.StatusBadRequest, "invalid transaction query"}
	txTargetGetBody   = &walletTransactionFailure{http.StatusBadRequest, "GET transaction lookup does not accept a request body"}
	txTargetOne       = &walletTransactionFailure{http.StatusBadRequest, "provide exactly one transaction id"}
	txTargetPostQuery = &walletTransactionFailure{http.StatusBadRequest, "use only the request body for transaction id and visible mode"}
	txTargetMedia     = &walletTransactionFailure{http.StatusUnsupportedMediaType, "transaction lookup POST requires UTF-8 application/json"}
	txTargetJSON      = &walletTransactionFailure{http.StatusBadRequest, "expected one JSON object with a value string and optional visible boolean"}
	txTargetTooLarge  = &walletTransactionFailure{http.StatusRequestEntityTooLarge, "transaction request body is too large"}
	errTxTargetShape  = errors.New("invalid transaction target object")
)

// Used by the two ordinary HTTP transaction read routes after checking their
// Nile profile. All request errors are static and contain no target data.
func readNileHTTPTransactionID(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	id, failure := parseNileHTTPTransactionID(w, r)
	if failure != nil {
		if failure.httpCode == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", "GET, POST")
		}
		writeAPIError(w, failure.httpCode, failure.message)
		return nil, false
	}
	return id, true
}

func parseNileHTTPTransactionID(w http.ResponseWriter, r *http.Request) ([]byte, *walletTransactionFailure) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return nil, txTargetMethod
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, txTargetBadQuery
	}
	if r.Method == http.MethodGet {
		if r.ContentLength > 0 {
			return nil, txTargetGetBody
		}
		if r.Body != nil {
			var b [1]byte
			if _, err := io.ReadFull(r.Body, b[:]); err != io.EOF {
				return nil, txTargetGetBody
			}
		}
		values := query["value"]
		if len(values) > 1 {
			return nil, txTargetOne
		}
		if len(values) != 1 {
			return nil, walletTxBadID
		}
		if id := nileTxTargetHex(values[0]); id != nil {
			return id, nil
		}
		return nil, walletTxBadID
	}

	if query.Has("value") || query.Has("visible") {
		return nil, txTargetPostQuery
	}
	switch types := r.Header.Values("Content-Type"); len(types) {
	case 0:
		// Preserve JSON bodies sent by existing clients without this header.
	case 1:
		media, params, err := mime.ParseMediaType(types[0])
		if err != nil || media != "application/json" ||
			(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) {
			return nil, txTargetMedia
		}
	default:
		return nil, txTargetMedia
	}
	if r.Body == nil {
		return nil, txTargetJSON
	}
	raw, err := readNileTxTargetObject(http.MaxBytesReader(w, r.Body, nileTransactionBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, txTargetTooLarge
		}
		return nil, txTargetJSON
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, txTargetJSON
	}
	if id := nileTxTargetHex(text); id != nil {
		return id, nil
	}
	// visible is only a compatibility flag for this request; a transaction
	// ID is not an address. Preserve protojson's existing bytes decoding,
	// but only after checking the original object's fields and full extent.
	encoded := append([]byte("{\"value\":"), raw...)
	encoded = append(encoded, '}')
	var message apiProto.BytesMessage
	if err := protojson.Unmarshal(encoded, &message); err == nil && len(message.GetValue()) == block.HashLen {
		return message.GetValue(), nil
	}
	return nil, walletTxBadID
}

func nileTxTargetHex(text string) []byte {
	text = strings.TrimSpace(text)
	if t, ok := strings.CutPrefix(text, "0x"); ok {
		text = t
	} else {
		text = strings.TrimPrefix(text, "0X")
	}
	if len(text) != hex.EncodedLen(block.HashLen) {
		return nil
	}
	id, err := hex.DecodeString(text)
	if err != nil {
		return nil
	}
	return id
}

func readNileTxTargetObject(body io.Reader) (json.RawMessage, error) {
	dec := json.NewDecoder(body)
	start, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if start != json.Delim('{') {
		return nil, errTxTargetShape
	}
	var value json.RawMessage
	haveVisible := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch key {
		case "value":
			if value != nil {
				return nil, errTxTargetShape
			}
			if err := dec.Decode(&value); err != nil {
				return nil, err
			}
			if len(value) == 0 || value[0] != '"' {
				return nil, errTxTargetShape
			}
		case "visible":
			if haveVisible {
				return nil, errTxTargetShape
			}
			token, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if _, ok := token.(bool); !ok {
				return nil, errTxTargetShape
			}
			haveVisible = true
		default:
			return nil, errTxTargetShape
		}
	}
	end, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if end != json.Delim('}') || value == nil {
		return nil, errTxTargetShape
	}
	// EOF includes consuming trailing whitespace through the bounded
	// reader. Never accept a valid prefix followed by more input.
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errTxTargetShape
	}
	return value, nil
}
