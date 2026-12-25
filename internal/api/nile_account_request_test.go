package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type accountRequestFixture78 struct {
	a, b   address.Address
	server *Server
	cfg    *config.Config
	source *accountHead77Backend
	keys   []string
}

func newAccountRequestFixture78(t *testing.T) *accountRequestFixture78 {
	t.Helper()
	cfg, _ := nile44(t)
	a, err := address.FromBytes(nile45Bytes(t, balance49Native))
	if err != nil {
		t.Fatal(err)
	}
	b := a
	b[20]++
	f := &accountRequestFixture78{a: a, b: b, cfg: cfg, server: New(cfg, slog.Default())}
	f.source = newAccountHead77(t, firstHistoricalHead63(t).GetBlockHeader().GetRawData(), 0)
	f.source.read = f.read
	f.source.balance49Backend.read = f.read
	f.server.SetBackend(f.source)
	return f
}

func (f *accountRequestFixture78) read(addr []byte) (*core.Account, error) {
	f.keys = append(f.keys, hex.EncodeToString(addr))
	switch {
	case bytes.Equal(addr, f.a.Bytes()):
		return &core.Account{Address: bytes.Clone(addr), Balance: 123}, nil
	case bytes.Equal(addr, f.b.Bytes()):
		return &core.Account{Address: bytes.Clone(addr), Balance: 456}, nil
	default:
		return nil, db.ErrNotFound
	}
}

type accountHTTPRequest78 struct {
	method, query, body, contentType string
}

func (f *accountRequestFixture78) request(t *testing.T, req accountHTTPRequest78) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(req.method, "/wallet/getaccount"+req.query, strings.NewReader(req.body))
	if req.contentType != "" {
		r.Header.Set("Content-Type", req.contentType)
	}
	w := httptest.NewRecorder()
	f.server.httpHandler().ServeHTTP(w, r)
	return w
}

func (f *accountRequestFixture78) probe(t *testing.T, req accountHTTPRequest78, status int, id string, balance int64, message string) {
	t.Helper()
	n, calls := len(f.keys), f.source.headReads
	w := f.request(t, req)
	t.Logf("status=%d body=%s view=%d keys=%v fallback=%d other=%d", w.Code,
		strings.TrimSpace(w.Body.String()), f.source.headReads-calls, f.keys[n:], len(f.source.lookupIDs), f.source.otherCalls)
	if w.Code != status {
		t.Errorf("HTTP status=%d want=%d", w.Code, status)
	}
	var wanted []string
	if id != "" {
		wanted = []string{id}
	}
	if !slices.Equal(f.keys[n:], wanted) || f.source.headReads-calls != len(wanted) ||
		len(f.source.lookupIDs)+f.source.otherCalls != 0 {
		t.Errorf("account request did not use the expected single snapshot, without fallback")
	}
	if status == 200 {
		a := new(core.Account)
		if protojson.Unmarshal(w.Body.Bytes(), a) != nil || hex.EncodeToString(a.GetAddress()) != id || a.GetBalance() != balance {
			t.Errorf("wrong account: %s", w.Body.String())
		}
		if balance == 0 && bytes.Contains(w.Body.Bytes(), []byte("\"balance\"")) {
			t.Error("changed zero-account response encoding")
		}
		return
	}
	var body map[string]string
	if json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body) != 1 || body["Error"] != message {
		t.Errorf("expected only sanitized error %q, got %s", message, w.Body.String())
	}
	if status == http.StatusMethodNotAllowed && w.Header().Get("Allow") != "GET, POST" {
		t.Error("wrong methods in Allow")
	}
}

func TestNileAccountRequestBoundary78(t *testing.T) {
	f := newAccountRequestFixture78(t)
	a, b := f.a.Hex(), f.b.Hex()
	post := func(query, body string) accountHTTPRequest78 {
		return accountHTTPRequest78{"POST", query, body, "application/json"}
	}
	get := func(query string) accountHTTPRequest78 { return accountHTTPRequest78{"GET", query, "", ""} }
	native := "{\"address\":\"" + a + "\"}"
	visible := "{\"visible\":true,\"address\":\"" + f.a.Base58() + "\"}"
	for _, c := range []struct {
		name    string
		in      accountHTTPRequest78
		status  int
		id      string
		balance int64
		message string
	}{
		{"get-A", get("?address=" + a), 200, a, 123, ""},
		{"get-B", get("?address=" + b), 200, b, 456, ""},
		{"post-native-A", post("", native), 200, a, 123, ""},
		{"post-visible-A", post("", visible), 200, a, 123, ""},
		{"post-native-A-query-B", post("?address="+b, native), 400, "", 0, "use only the request body for account address and visible mode"},
		{"post-visible-A-query-B", post("?address="+b, visible), 400, "", 0, "use only the request body for account address and visible mode"},
		{"get-B-then-A", get("?address=" + b + "&address=" + a), 400, "", 0, "provide exactly one account address"},
		{"restored-get-A", get("?address=" + a), 200, a, 123, ""},
	} {
		t.Run(c.name, func(t *testing.T) { f.probe(t, c.in, c.status, c.id, c.balance, c.message) })
	}
}

func TestNileAccountRequestFormats78(t *testing.T) {
	f := newAccountRequestFixture78(t)
	a, b := f.a.Hex(), f.b.Hex()
	for _, c := range []struct {
		name    string
		in      accountHTTPRequest78
		id      string
		balance int64
	}{
		{"get-visible", accountHTTPRequest78{"GET", "?address=" + f.a.Base58(), "", ""}, a, 123},
		{"get-abi", accountHTTPRequest78{"GET", "?address=0x" + a[2:], "", ""}, a, 123},
		{"post-false-utf8", accountHTTPRequest78{"POST", "", "{\"address\":\"" + strings.ToUpper(b) + "\",\"visible\":false}", "application/json; charset=utf-8"}, b, 456},
		{"post-visible-utf8", accountHTTPRequest78{"POST", "", " {\"address\":\"" + f.b.Base58() + "\",\"visible\":true}\n", "application/json; charset=\"UTF-8\""}, b, 456},
	} {
		t.Run(c.name, func(t *testing.T) { f.probe(t, c.in, 200, c.id, c.balance, "") })
	}
	t.Run("stored-zero", func(t *testing.T) {
		req := accountHTTPRequest78{"POST", "", "{\"address\":\"" + a + "\"}", "application/json"}
		f.source.read = func(addr []byte) (*core.Account, error) {
			f.keys = append(f.keys, hex.EncodeToString(addr))
			return &core.Account{Address: bytes.Clone(addr)}, nil
		}
		f.probe(t, req, 200, a, 0, "")
	})
}

func TestNileAccountRequestRejectsBeforeLookup78(t *testing.T) {
	f := newAccountRequestFixture78(t)
	a, b, v := f.a.Hex(), f.b.Hex(), f.a.Base58()
	badChecksum := v[:len(v)-1] + "1"
	if badChecksum == v {
		badChecksum = v[:len(v)-1] + "2"
	}
	body := "{\"address\":\"" + a + "\"}"
	const badJSON = "expected one JSON object with an address string and optional visible boolean"
	const badADDR = "invalid account address"
	const badType = "account lookup POST requires UTF-8 application/json"
	const badQuery = "use only the request body for account address and visible mode"
	for _, c := range []struct {
		name, method, query, body, contentType string
		code                                   int
		msg                                    string
	}{
		{name: "get-absent", method: "GET", code: 400, msg: "provide exactly one account address"},
		{name: "get-repeated-equal", method: "GET", query: "?address=" + a + "&%61ddress=" + a, code: 400, msg: "provide exactly one account address"},
		{name: "get-bad-encoding", method: "GET", query: "?address=" + a + "&other=%zz", code: 400, msg: "invalid account query"},
		{name: "get-body", method: "GET", query: "?address=" + b, body: body, contentType: "application/json", code: 400, msg: "GET account lookup does not accept a request body"},
		{name: "put", method: "PUT", query: "?address=" + a, body: body, contentType: "application/json", code: 405, msg: "account lookup requires GET or POST"},
		{name: "post-query-only", method: "POST", query: "?address=" + a, contentType: "application/json", code: 400, msg: badQuery},
		{name: "post-same-query-address", method: "POST", query: "?%61ddress=" + a, body: body, contentType: "application/json", code: 400, msg: badQuery},
		{name: "post-query-mode", method: "POST", query: "?visible=true", body: body, contentType: "application/json", code: 400, msg: badQuery},
		{name: "no-media", method: "POST", body: body, code: 415, msg: badType},
		{name: "wrong-media", method: "POST", body: body, contentType: "application/x-www-form-urlencoded", code: 415, msg: badType},
		{name: "wrong-charset", method: "POST", body: body, contentType: "application/json; charset=iso-8859-1", code: 415, msg: badType},
		{name: "empty", method: "POST", contentType: "application/json", code: 400, msg: badJSON},
		{name: "missing-address", method: "POST", body: "{\"visible\":false}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "null-address", method: "POST", body: "{\"address\":null}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "object-address", method: "POST", body: "{\"address\":{\"value\":\"" + a + "\"}}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "duplicate-address", method: "POST", body: "{\"address\":\"" + a + "\",\"address\":\"" + b + "\"}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "escaped-duplicate-address", method: "POST", body: "{\"address\":\"" + a + "\",\"\\" + "u0061ddress\":\"" + a + "\"}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "duplicate-visible-equal", method: "POST", body: "{\"address\":\"" + a + "\",\"visible\":false,\"visible\":false}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "null-visible", method: "POST", body: "{\"address\":\"" + a + "\",\"visible\":null}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "string-visible", method: "POST", body: "{\"address\":\"" + a + "\",\"visible\":\"true\"}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "unknown-field", method: "POST", body: "{\"address\":\"" + a + "\",\"balance\":0}", contentType: "application/json", code: 400, msg: badJSON},
		{name: "array", method: "POST", body: "[" + body + "]", contentType: "application/json", code: 400, msg: badJSON},
		{name: "multiple-objects", method: "POST", body: body + " " + body, contentType: "application/json", code: 400, msg: badJSON},
		{name: "trailing-malformed", method: "POST", body: body + " !", contentType: "application/json", code: 400, msg: badJSON},
		{name: "truncated-object", method: "POST", body: body[:len(body)-1], contentType: "application/json", code: 400, msg: badJSON},
		{name: "hex-in-visible-mode", method: "POST", body: "{\"address\":\"" + a + "\",\"visible\":true}", contentType: "application/json", code: 400, msg: badADDR},
		{name: "base58-in-native-mode", method: "POST", body: "{\"address\":\"" + v + "\"}", contentType: "application/json", code: 400, msg: badADDR},
		{name: "base58-bad-checksum", method: "POST", body: "{\"address\":\"" + badChecksum + "\",\"visible\":true}", contentType: "application/json", code: 400, msg: badADDR},
		{name: "non-tron-prefix", method: "POST", body: "{\"address\":\"42" + a[2:] + "\"}", contentType: "application/json", code: 400, msg: badADDR},
		{name: "bare-abi-hex", method: "POST", body: "{\"address\":\"" + a[2:] + "\"}", contentType: "application/json", code: 400, msg: badADDR},
		{name: "hex-0x-prefix", method: "POST", body: "{\"address\":\"0x" + a + "\"}", contentType: "application/json", code: 400, msg: badADDR},
		{name: "hex-inner-whitespace", method: "POST", body: "{\"address\":\" " + a + "\"}", contentType: "application/json", code: 400, msg: badADDR},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.probe(t, accountHTTPRequest78{c.method, c.query, c.body, c.contentType}, c.code, "", 0, c.msg)
		})
	}
}

func TestNileAccountRequestBodyLimit78(t *testing.T) {
	f := newAccountRequestFixture78(t)
	body := "{\"address\":\"" + f.a.Hex() + "\"}"
	const max = 4 << 20 // Existing HTTP middleware limit, not a new parser limit.
	for _, delta := range []int{0, 1} {
		want := http.StatusOK
		if delta > 0 {
			want = http.StatusRequestEntityTooLarge
		}
		// The complete object is at the front. Even unannounced whitespace
		// beyond the existing limit must prevent the account read.
		r := httptest.NewRequest("POST", "/wallet/getaccount",
			io.NopCloser(strings.NewReader(body+strings.Repeat(" ", max-len(body)+delta))))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		old := f.source.headReads
		f.server.httpHandler().ServeHTTP(w, r)
		t.Logf("limitDelta=%d status=%d view=%d body=%s", delta, w.Code, f.source.headReads-old, strings.TrimSpace(w.Body.String()))
		wantReads := 1 - delta
		if w.Code != want || f.source.headReads-old != wantReads ||
			(wantReads == 0 && strings.TrimSpace(w.Body.String()) != "{\"Error\":\"account request body is too large\"}") {
			t.Fatal("body limit was not enforced before lookup")
		}
		if wantReads == 1 {
			a := new(core.Account)
			if protojson.Unmarshal(w.Body.Bytes(), a) != nil || a.GetBalance() != 123 || !bytes.Equal(a.Address, f.a.Bytes()) {
				t.Fatal("valid body at the limit lost its selected account")
			}
		}
	}
	if len(f.keys) != 1 || f.keys[0] != f.a.Hex() || len(f.source.lookupIDs)+f.source.otherCalls != 0 {
		t.Fatal("oversize body reached the backend")
	}
}

func TestNileAccountRequestViewAndLegacy78(t *testing.T) {
	f := newAccountRequestFixture78(t)
	a, b := f.a.Hex(), f.b.Hex()
	body := "{\"address\":\"" + a + "\"}"
	req := accountHTTPRequest78{"POST", "", body, "application/json; charset=utf-8"}
	f.source.proof.headID[31] ^= 1
	f.probe(t, req, 502, a, 0, "conflicting local account read result")
	f.source.proof.headID[31] ^= 1
	replacement := newAccountHead77(t, f.source.proof.header, 456)
	f.source.beforeReturn = func() { f.server.SetBackend(replacement); f.server.SetBackend(f.source) }
	f.probe(t, req, 503, a, 0, "node state source changed during account lookup")
	if replacement.headReads+replacement.otherCalls+len(replacement.lookupIDs) != 0 {
		t.Fatal("retried on the changed source")
	}
	f.source.beforeReturn = nil
	f.probe(t, req, 200, a, 123, "")

	// Absence and storage errors still use the G50/G77 classifications.
	f.source.read = func(addr []byte) (*core.Account, error) {
		f.keys = append(f.keys, hex.EncodeToString(addr))
		return nil, db.ErrNotFound
	}
	f.probe(t, req, 404, a, 0, "account not found")
	f.source.read = func(addr []byte) (*core.Account, error) {
		f.keys = append(f.keys, hex.EncodeToString(addr))
		return nil, errors.New("private storage diagnostic")
	}
	f.probe(t, req, 500, a, 0, "could not read selected local account")

	f.cfg.ChainID = "private-configuration-mismatch"
	f.probe(t, accountHTTPRequest78{"POST", "", "{", "text/plain"}, 503, "", 0, "invalid chain identity configuration")

	// The ordinary legacy route intentionally keeps its old URL-only
	// behavior. The new parser is never called on that profile.
	f.server = New(config.Default(), slog.Default())
	f.server.SetBackend(f.source)
	oldView, oldKeys := f.source.headReads, len(f.keys)
	w := f.request(t, accountHTTPRequest78{"POST", "?address=" + b, body, "text/plain"})
	out := new(core.Account)
	t.Logf("legacy status=%d body=%s", w.Code, strings.TrimSpace(w.Body.String()))
	if w.Code != 200 || protojson.Unmarshal(w.Body.Bytes(), out) != nil ||
		!bytes.Equal(out.Address, f.b.Bytes()) || out.Balance != 456 ||
		f.source.headReads != oldView || !slices.Equal(f.keys[oldKeys:], []string{b}) ||
		!slices.Equal(f.source.lookupIDs, []string{b}) {
		t.Fatal("legacy request changed")
	}
}
