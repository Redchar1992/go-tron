package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type nileHTTPBlockTarget struct {
	number int64
	id     []byte
}

var (
	blockTargetMethod    = &walletBlockFailure{http.StatusMethodNotAllowed, "block lookup requires GET or POST"}
	blockTargetBadQuery  = &walletBlockFailure{http.StatusBadRequest, "invalid block query"}
	blockTargetGetBody   = &walletBlockFailure{http.StatusBadRequest, "GET block lookup does not accept a request body"}
	blockTargetOne       = &walletBlockFailure{http.StatusBadRequest, "provide exactly one block selector"}
	blockTargetNumAbsent = &walletBlockFailure{http.StatusBadRequest, "num is required"}
	blockTargetPostQuery = &walletBlockFailure{http.StatusBadRequest, "use only the request body for the block selector and visible mode"}
	blockTargetMedia     = &walletBlockFailure{http.StatusUnsupportedMediaType, "block lookup POST requires UTF-8 application/json"}
	blockTargetJSON      = &walletBlockFailure{http.StatusBadRequest, "expected one JSON object with the block selector and optional visible boolean"}
	blockTargetTooLarge  = &walletBlockFailure{http.StatusRequestEntityTooLarge, "block request body is too large"}
	errBlockTargetShape  = errors.New("invalid block selector object")
)

// The ordinary Wallet HTTP routes call this only after binding a valid Nile
// profile. The other transports and the unbound handlers keep their parsers.
func readNileHTTPBlockTarget(w http.ResponseWriter, r *http.Request, field string) (nileHTTPBlockTarget, bool) {
	target, failure := parseNileHTTPBlockTarget(r, field)
	if failure != nil {
		if failure.httpCode == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", "GET, POST")
		}
		writeAPIError(w, failure.httpCode, failure.message)
		return target, false
	}
	return target, true
}

func parseNileHTTPBlockTarget(r *http.Request, field string) (target nileHTTPBlockTarget, failure *walletBlockFailure) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return target, blockTargetMethod
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return target, blockTargetBadQuery
	}
	var text string
	if r.Method == http.MethodGet {
		if r.ContentLength > 0 {
			return target, blockTargetGetBody
		}
		if r.Body != nil {
			var b [1]byte
			if _, err := io.ReadFull(r.Body, b[:]); err != io.EOF {
				return target, blockTargetGetBody
			}
		}
		values := query[field]
		if len(values) > 1 || (field == "num" && query.Has("value")) || (field == "value" && query.Has("num")) {
			return target, blockTargetOne
		}
		text = strings.TrimSpace(query.Get(field))
		if field == "num" && text == "" {
			return target, blockTargetNumAbsent
		}
	} else {
		if query.Has("num") || query.Has("value") || query.Has("visible") {
			return target, blockTargetPostQuery
		}
		values := r.Header.Values("Content-Type")
		if len(values) != 1 {
			return target, blockTargetMedia
		}
		media, params, err := mime.ParseMediaType(values[0])
		if err != nil || media != "application/json" ||
			(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) {
			return target, blockTargetMedia
		}
		if r.Body == nil {
			return target, blockTargetJSON
		}
		// httpHandler already wraps this body in the existing MaxBytesReader.
		text, err = readNileBlockSelectorObject(r.Body, field)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return target, blockTargetTooLarge
			}
			return target, blockTargetJSON
		}
	}

	if field == "num" {
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil || number < 0 || (r.Method == http.MethodPost && strings.HasPrefix(text, "-")) {
			return target, walletBlockBadNumber
		}
		target.number = number
	} else {
		// Both native ID selectors use the same single-prefix, full-width hex
		// lexical rule. The block lookup itself checks the encoded height.
		target.id = nileTxTargetHex(text)
		if target.id == nil {
			return target, walletBlockBadID
		}
	}
	return target, nil
}

func readNileBlockSelectorObject(body io.Reader, field string) (text string, err error) {
	d := json.NewDecoder(body)
	d.UseNumber() // Retain the original integer token; never round through float64.
	if start, err := d.Token(); err != nil {
		return "", err
	} else if start != json.Delim('{') {
		return "", errBlockTargetShape
	}
	haveTarget, haveVisible := false, false
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return "", err
		}
		switch key {
		case field:
			if haveTarget {
				return "", errBlockTargetShape
			}
			token, err := d.Token()
			if err != nil {
				return "", err
			}
			if field == "num" {
				num, ok := token.(json.Number)
				if !ok {
					return "", errBlockTargetShape
				}
				text = num.String()
			} else {
				var ok bool
				if text, ok = token.(string); !ok {
					return "", errBlockTargetShape
				}
			}
			haveTarget = true
		case "visible":
			if haveVisible {
				return "", errBlockTargetShape
			}
			token, err := d.Token()
			if err != nil {
				return "", err
			}
			if _, ok := token.(bool); !ok {
				return "", errBlockTargetShape
			}
			haveVisible = true
		default:
			return "", errBlockTargetShape
		}
	}
	if end, err := d.Token(); err != nil {
		return "", err
	} else if end != json.Delim('}') || !haveTarget {
		return "", errBlockTargetShape
	}
	// Consume the remainder through the bounded body reader, including
	// whitespace; an apparently complete prefix is not a complete request.
	if _, err := d.Token(); err != io.EOF {
		if err != nil {
			return "", err
		}
		return "", errBlockTargetShape
	}
	return text, nil
}
