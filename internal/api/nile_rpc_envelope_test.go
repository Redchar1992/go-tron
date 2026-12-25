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

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	rpcLargeID83    = "9007199254740993"
	addressB83      = "410000000000000000000000000000000000000043"
	envelopeLimit83 = 4 << 20
	badEnvelope83   = "invalid JSON-RPC request"
)

type envelopeBackend83 struct {
	zero, head   *core.Block
	accounts     []string
	heads, zeros int
	onRead       func()
}

func (b *envelopeBackend83) HeadBlock() *core.Block                   { b.heads++; return b.head }
func (b *envelopeBackend83) BlockByNumber(int64) (*core.Block, error) { b.zeros++; return b.zero, nil }
func (b *envelopeBackend83) Account(addr []byte) (*core.Account, error) {
	id := hex.EncodeToString(addr)
	b.accounts = append(b.accounts, id)
	if b.onRead != nil {
		b.onRead()
	}
	balance := int64(123)
	if id == addressB83 {
		balance = 456
	}
	return &core.Account{Address: bytes.Clone(addr), Balance: balance}, nil
}

func envelopeServer83(t *testing.T) (*Server, *envelopeBackend83, *config.Config) {
	t.Helper()
	cfg, zero := nile44(t)
	b := &envelopeBackend83{zero: zero, head: firstHistoricalHead63(t)}
	s := New(cfg, slog.Default())
	s.SetBackend(b)
	return s, b, cfg
}

func rawBalance83(id, addr string) string {
	return "{\"jsonrpc\":\"2.0\",\"id\":" + id + ",\"method\":\"eth_getBalance\",\"params\":[\"" + addr + "\"]}"
}

type envelopeWant83 struct {
	id, result   string
	code         int
	why          string
	accounts     []string
	heads, zeros int
}

func invalidEnvelope83(id string) envelopeWant83 {
	return envelopeWant83{id: id, code: -32600, why: badEnvelope83}
}

func envelopeProbe83(t *testing.T, s *Server, b *envelopeBackend83, r *http.Request, want envelopeWant83) {
	t.Helper()
	n, h, z := len(b.accounts), b.heads, b.zeros
	w := httptest.NewRecorder()
	s.jsonRPCHandler().ServeHTTP(w, r)
	var reply rpc44Reply
	err := json.Unmarshal(w.Body.Bytes(), &reply)
	t.Logf("status=%d id=%s result=%s error=%+v accounts=%v heads=%d zero=%d",
		w.Code, reply.ID, reply.Result, reply.Error, b.accounts[n:], b.heads-h, b.zeros-z)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || err != nil ||
		reply.JSONRPC != "2.0" || string(reply.ID) != want.id {
		t.Errorf("wrong response envelope; want id=%s, got %s parse=%v", want.id, w.Body.String(), err)
	}
	if want.code != 0 {
		if reply.Result != nil || reply.Error == nil || reply.Error.Code != want.code || reply.Error.Message != want.why {
			t.Errorf("wrong sanitized error: %s", w.Body.String())
		}
	} else {
		var result string
		if reply.Error != nil || json.Unmarshal(reply.Result, &result) != nil || result != want.result {
			t.Errorf("wrong result: got %s want %q", w.Body.String(), want.result)
		}
	}
	if !slices.Equal(b.accounts[n:], want.accounts) || b.heads-h != want.heads || b.zeros-z != want.zeros {
		t.Error("unexpected backend call or target before envelope decision")
	}
}

func rpcPost83(wire string) *http.Request {
	return httptest.NewRequest("POST", "/", io.NopCloser(strings.NewReader(wire)))
}

func TestNileRPCEnvelopeBaseline83(t *testing.T) {
	s, b, _ := envelopeServer83(t)
	a := rawBalance83(rpcLargeID83, balance49Native)
	other := rawBalance83(rpcLargeID83, addressB83)
	atLimit := a + strings.Repeat(" ", envelopeLimit83-len(a))
	for _, c := range []struct {
		name, body string
		want       envelopeWant83
	}{
		{"A", a, envelopeWant83{id: rpcLargeID83, result: "0x7b", accounts: []string{balance49Native}}},
		{"B", other, envelopeWant83{id: rpcLargeID83, result: "0x1c8", accounts: []string{addressB83}}},
		{"params-A-B", a[:len(a)-1] + ",\"params\":[\"" + addressB83 + "\"]}", invalidEnvelope83(rpcLargeID83)},
		{"case-A-B", a[:len(a)-1] + ",\"PARAMS\":[\"" + addressB83 + "\"]}", invalidEnvelope83(rpcLargeID83)},
		{"escaped-A-B", a[:len(a)-1] + ",\"\\" + "u0070arams\":[\"" + addressB83 + "\"]}", invalidEnvelope83(rpcLargeID83)},
		{"method-height-chain", "{\"jsonrpc\":\"2.0\",\"id\":" + rpcLargeID83 + ",\"method\":\"eth_blockNumber\",\"method\":\"eth_chainId\"}", invalidEnvelope83(rpcLargeID83)},
		{"id-two", a[:len(a)-1] + ",\"id\":2}", invalidEnvelope83("null")},
		{"two-documents", a + "\n" + other, invalidEnvelope83("null")},
		{"trailing", a + " !not JSON", invalidEnvelope83(rpcLargeID83)},
		{"boundary", atLimit, envelopeWant83{id: rpcLargeID83, result: "0x7b", accounts: []string{balance49Native}}},
		{"over-limit", atLimit + " ", invalidEnvelope83(rpcLargeID83)},
		{"restore-A", a, envelopeWant83{id: rpcLargeID83, result: "0x7b", accounts: []string{balance49Native}}},
	} {
		t.Run(c.name, func(t *testing.T) { envelopeProbe83(t, s, b, rpcPost83(c.body), c.want) })
	}
}

func TestNileRPCEnvelopeMemberUniqueness83(t *testing.T) {
	s, b, _ := envelopeServer83(t)
	id := "\"request-83\""
	base := rawBalance83(id, balance49Native)
	for _, c := range []struct{ name, wire, id string }{
		{"same-params", base[:len(base)-1] + ",\"params\":[\"" + balance49Native + "\"]}", id},
		{"unicode-fold-params", base[:len(base)-1] + ",\"paramſ\":[\"" + addressB83 + "\"]}", id},
		{"version-fold", base[:len(base)-1] + ",\"JSONRPC\":\"2.0\"}", id},
		{"version-escaped-alias", base[:len(base)-1] + ",\"jsonr\\" + "u0070c\":\"2.0\"}", id},
		{"same-method", base[:len(base)-1] + ",\"METHOD\":\"eth_getBalance\"}", id},
		{"late-unique-id", "{\"method\":\"eth_chainId\",\"Method\":\"eth_blockNumber\",\"id\":" + id + "}", id},
		{"same-id", base[:len(base)-1] + ",\"id\":" + id + "}", "null"},
		{"escaped-id", base[:len(base)-1] + ",\"i\\" + "u0064\":\"other83\"}", "null"},
		{"folded-id", base[:len(base)-1] + ",\"ID\":2}", "null"},
		{"multiple-disputes", base[:len(base)-1] + ",\"params\":[],\"id\":2,\"method\":\"eth_chainId\"}", "null"},
		{"incomplete-envelope-cannot-prove-id", base[:len(base)-1] + ",\"", "null"},
		{"batch-still-unsupported", "[" + base + "]", "null"},
		{"trailing-array", base + " [" + base + "]", "null"},
		{"trailing-incomplete-object", base + " {", "null"},
		{"trailing-scalar", base + " 2", id},
		{"not-json-whitespace", base + "\u00a0", id},
	} {
		t.Run(c.name, func(t *testing.T) { envelopeProbe83(t, s, b, rpcPost83(c.wire), invalidEnvelope83(c.id)) })
	}
	t.Run("nested-and-string-members-not-top-level", func(t *testing.T) {
		wire := "{\"JSONRPC\":\"1.0\",\"ID\":" + id + ",\"METHOD\":\"eth_getBalance\",\"PARAMS\":[\"" + addressB83 +
			"\"],\"note\":{\"params\":[],\"params\":[1],\"method\":\"eth_chainId\",\"id\":2}," +
			"\"note\":\"{ \\\"method\\\": 7, \\\"id\\\": 0 }\"}"
		envelopeProbe83(t, s, b, rpcPost83(wire), envelopeWant83{id: id, result: "0x1c8", accounts: []string{addressB83}})
	})
}

type envelopeBrokenBody83 struct {
	*strings.Reader
	reads int
}

func (b *envelopeBrokenBody83) Read(dst []byte) (int, error) {
	b.reads++
	n, err := b.Reader.Read(dst)
	if err == io.EOF {
		return n, errors.New("private stream failure83")
	}
	return n, err
}

func TestNileRPCEnvelopeEOFAndLimits83(t *testing.T) {
	s, b, _ := envelopeServer83(t)
	a := rawBalance83(rpcLargeID83, balance49Native)
	for _, c := range []struct{ name, wire, id string }{
		{"broken-after-complete", a, rpcLargeID83},
		{"broken-mid-object", a[:len(a)-1], "null"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reader := &envelopeBrokenBody83{Reader: strings.NewReader(c.wire)}
			r := httptest.NewRequest("POST", "/", io.NopCloser(reader))
			envelopeProbe83(t, s, b, r, invalidEnvelope83(c.id))
			if reader.reads < 2 {
				t.Fatal("decoder did not check termination after the first chunk")
			}
		})
	}
	atLimit := a + strings.Repeat(" ", envelopeLimit83-len(a)-4) + " \t\r\n"
	for _, contentLength := range []int64{-1, 31} {
		name := "unknown-length"
		if contentLength > 0 {
			name = "misleading-length"
		}
		t.Run(name, func(t *testing.T) {
			req := rpcPost83(atLimit)
			req.ContentLength = contentLength
			envelopeProbe83(t, s, b, req, envelopeWant83{id: rpcLargeID83, result: "0x7b", accounts: []string{balance49Native}})
			req = rpcPost83(atLimit + " ")
			req.ContentLength = contentLength
			envelopeProbe83(t, s, b, req, invalidEnvelope83(rpcLargeID83))
		})
	}
	t.Run("limit-before-object-end", func(t *testing.T) {
		req := rpcPost83(strings.Repeat(" ", envelopeLimit83-len(a)+1) + a)
		envelopeProbe83(t, s, b, req, invalidEnvelope83("null"))
	})
}

func TestNileRPCEnvelopeCompatibility83(t *testing.T) {
	s, b, cfg := envelopeServer83(t)
	const id = "\"confirm-83\""
	for _, c := range []struct {
		name, wire string
		want       envelopeWant83
	}{
		{"empty-method", "{\"id\":" + rpcLargeID83 + "}", invalidEnvelope83(rpcLargeID83)},
		{"bad-method-type", "{\"method\":42,\"id\":" + id + "}", invalidEnvelope83(id)},
		{"bad-param-array-type", "{\"method\":\"eth_gasPrice\",\"params\":{},\"id\":" + rpcLargeID83 + "}", invalidEnvelope83(rpcLargeID83)},
		{"bad-param-value", "{\"method\":\"eth_gasPrice\",\"params\":[false],\"id\":" + id + "}", envelopeWant83{id: id, code: -32602, why: "invalid params: eth_gasPrice takes no arguments"}},
		{"identity-with-large-id", "{\"method\":\"eth_chainId\",\"id\":" + rpcLargeID83 + "}", envelopeWant83{id: rpcLargeID83, result: config.NileChainID, heads: 1, zeros: 1}},
		{"opaque-exponent-id", rawBalance83("9007199254740993e0", balance49Native), envelopeWant83{id: "9007199254740993e0", result: "0x7b", accounts: []string{balance49Native}}},
		{"null-id-remains-supported", rawBalance83("null", balance49Native), envelopeWant83{id: "null", result: "0x7b", accounts: []string{balance49Native}}},
	} {
		t.Run(c.name, func(t *testing.T) { envelopeProbe83(t, s, b, rpcPost83(c.wire), c.want) })
	}
	t.Run("configuration-and-only-read-policy", func(t *testing.T) {
		cfg.ChainID = "private-mismatching-chain"
		envelopeProbe83(t, s, b, rpcPost83(rawBalance83(id, balance49Native)), envelopeWant83{id: id, code: -32003, why: "invalid chain identity configuration"})
		cfg.ChainID = config.NileChainID
		// Inspect policy without calling or dispatching any submission method.
		if s.transactionSubmissionError() != errRPCNileReadOnly {
			t.Fatal("Nile no longer rejects submission by policy")
		}
	})
	t.Run("swap-away-and-back", func(t *testing.T) {
		other := &envelopeBackend83{zero: b.zero, head: b.head}
		b.onRead = func() { s.SetBackend(other); s.SetBackend(b) }
		envelopeProbe83(t, s, b, rpcPost83(rawBalance83(id, balance49Native)),
			envelopeWant83{id: id, code: -32001, why: "node state source changed during balance lookup", accounts: []string{balance49Native}})
		if len(other.accounts)+other.heads+other.zeros != 0 {
			t.Fatal("queried a replacement source")
		}
		b.onRead = nil
		envelopeProbe83(t, s, b, rpcPost83(rawBalance83(id, addressB83)), envelopeWant83{id: id, result: "0x1c8", accounts: []string{addressB83}})
	})
	t.Run("non-post", func(t *testing.T) {
		reader := &envelopeBrokenBody83{Reader: strings.NewReader(rawBalance83(id, balance49Native))}
		envelopeProbe83(t, s, b, httptest.NewRequest("GET", "/", io.NopCloser(reader)),
			envelopeWant83{id: "null", code: -32600, why: "JSON-RPC requires POST"})
		if reader.reads != 0 {
			t.Fatal("non-POST body was read")
		}
	})
	t.Run("legacy-and-other-network", func(t *testing.T) {
		legacyCfg := config.Default()
		legacy := New(legacyCfg, slog.Default())
		legacy.SetBackend(b)
		wire := rawBalance83(id, balance49Native)
		duplicate := wire[:len(wire)-1] + ",\"params\":[\"" + addressB83 + "\"]}" + wire
		envelopeProbe83(t, legacy, b, rpcPost83(duplicate), envelopeWant83{id: id, result: "0x1c8", accounts: []string{addressB83}})
		legacyCfg.Network = "other-synthetic-network"
		envelopeProbe83(t, legacy, b, rpcPost83("{\"method\":\"eth_chainId\",\"id\":7,\"id\":2}"),
			envelopeWant83{id: "2", code: -32003, why: "invalid chain identity configuration"})
	})
}
