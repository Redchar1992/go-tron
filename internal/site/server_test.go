package site

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLiveNavigationLinks(t *testing.T) {
	// Links must remain available when the node is offline.
	offline := httptest.NewServer(http.NotFoundHandler())
	defer offline.Close()
	for _, tc := range []struct {
		name string
		cfg  Config
		want map[string]string
	}{
		{"defaults", Config{}, map[string]string{
			"portal": "http://127.0.0.1:18080", "dex": "http://127.0.0.1:18200",
			"lend": "http://127.0.0.1:18380", "energy": "http://127.0.0.1:18480",
		}},
		{"custom", Config{
			PortalURL: " https://suite.example/ ", DEXURL: "https://dex.example/trade?pair=TRX",
			LendURL: "/lend/", EnergyURL: "http://localhost:8000/#energy",
		}, map[string]string{
			"portal": "https://suite.example/", "dex": "https://dex.example/trade?pair=TRX",
			"lend": "/lend/", "energy": "http://localhost:8000/#energy",
		}},
		{"independent fallbacks", Config{
			PortalURL: "javascript:void(0)", DEXURL: "/dex", EnergyURL: "https://user@example.org/",
		}, map[string]string{
			"portal": DefaultPortalURL, "dex": "/dex", "lend": DefaultLendURL, "energy": DefaultEnergyURL,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.HTTPURL, cfg.RPCURL, cfg.GRPCAddr = offline.URL, offline.URL, "127.0.0.1:1"
			rec := httptest.NewRecorder()
			NewServer(cfg).Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/live", nil))
			var live struct {
				Links map[string]string `json:"links"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &live); err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusOK || !maps.Equal(live.Links, tc.want) {
				t.Fatalf("status %d, links %v, want %v", rec.Code, live.Links, tc.want)
			}
		})
	}
}

type walletUpstream struct{}

func (u walletUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	u.ServeHTTP(w, r)
	return w.Result(), nil
}

func (walletUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/wallet/getnodeinfo":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"headBlockId":  "0000000004680f401d058ac14f289fffdbbb38446d7ccee8682517d686307c92",
			"headBlockNum": 73928512,
			"p2pPort":      18888,
			"p2pVersion":   201910292,
		})
	case "/wallet/getblockbynum":
		var req struct {
			Num int64 `json:"num"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"blockID": "0000000004680f401d058ac14f289fffdbbb38446d7ccee8682517d686307c92",
			"block_header": map[string]any{
				"raw_data": map[string]any{
					"number":          req.Num,
					"timestamp":       1798338384000,
					"witness_address": "411f960e7e84aaa63ef073b52568cf77a7d5262043",
				},
			},
			"transactions": []any{
				map[string]any{
					"raw_data": map[string]any{
						"timestamp": 1798338384000,
						"contract":  []any{map[string]any{"type": "TriggerSmartContract"}},
					},
					"ret": []any{map[string]any{"contractRet": "SUCCESS"}},
				},
			},
		})
	case "/wallet/getaccount":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"balance": 840647106254,
			"assetV2": []any{map[string]any{"key": "1000606", "value": 100}},
		})
	default:
		http.NotFound(w, r)
	}
}

func TestSiteLiveBlockAndProbe(t *testing.T) {
	httpUpstream := httptest.NewServer(walletUpstream{})

	defer httpUpstream.Close()

	rpcUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var res any
		switch req.Method {
		case "web3_clientVersion":
			res = "go-tron/v0.1.0"
		case "eth_chainId":
			res = "0xcd8690dc"
		case "eth_blockNumber":
			res = "0x4680f40"
		case "eth_gasPrice":
			res = "0x64"
		case "eth_getCode":
			res = "0x60806040"
		case "eth_call":
			res = "0x0000000000000000000000000000000000000000000000000000000035a4e900" // 900 * 1e6
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": res})
	}))
	defer rpcUpstream.Close()

	srv := NewServer(Config{
		HTTPURL:  httpUpstream.URL,
		RPCURL:   rpcUpstream.URL,
		GRPCAddr: "127.0.0.1:1",
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Index HTML
	resp, err := http.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	// 2. /api/live
	resp, err = http.Get(ts.URL + "/api/live")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/live failed: %v", err)
	}
	var live map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&live); err != nil {
		t.Fatalf("decode /api/live: %v", err)
	}
	resp.Body.Close()
	if live["headBlock"].(float64) != 73928512 {
		t.Fatalf("unexpected headBlock: %v", live["headBlock"])
	}

	// 3. /api/block
	resp, err = http.Get(ts.URL + "/api/block?num=73928512")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/block failed: %v", err)
	}
	resp.Body.Close()

	// 4. /api/probe preset perp_vault
	resp, err = http.Post(ts.URL+"/api/probe", "application/json", strings.NewReader(`{"preset":"perp_vault"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/probe perp_vault failed: %v", err)
	}
	var probe map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&probe)
	resp.Body.Close()
	raw := probe["raw"].(map[string]any)
	if raw["vaultBalance"] != "900 USDT" {
		t.Fatalf("expected 900 USDT, got %v", raw["vaultBalance"])
	}

	// 5. Reject disallowed write RPC method
	resp, err = http.Post(ts.URL+"/api/probe", "application/json", strings.NewReader(`{"method":"eth_sendRawTransaction"}`))
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for write RPC method, got %v %v", err, resp.StatusCode)
	}
	resp.Body.Close()
}

func TestSiteWalletJSON(t *testing.T) {
	srv := NewServer(Config{HTTPClient: &http.Client{Transport: walletUpstream{}}})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/api/block?num=73928512", nil))
	resp := w.Result()
	if resp.StatusCode != 200 {
		t.Fatal(w.Body.String())
	}
	var detail blockDetailResp
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if detail.Summary.Witness != "0x1f960e…2043" || detail.Summary.Hash != "0000000004680f401d058ac14f289fffdbbb38446d7ccee8682517d686307c92" || detail.Summary.ContractTypes["TriggerSmartContract"] != 1 {
		t.Fatalf("bad block summary %+v", detail.Summary)
	}
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/probe", strings.NewReader(`{"preset":"energy_pool"}`)))
	resp = w.Result()
	var pool struct{ Highlights []struct{ Value string } }
	if err := json.NewDecoder(resp.Body).Decode(&pool); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(pool.Highlights) < 3 || pool.Highlights[1].Value != "840647.11 TRX" || pool.Highlights[2].Value != "1" {
		t.Fatalf("bad energy pool response %+v", pool)
	}

	if got := decodeAddressShort(defaultEnergyPoolB58); got != "TCrDi8…WvoN" {
		t.Fatalf("visible witness %s", got)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWalletResponseLimit(t *testing.T) {
	// A valid JSON prefix must not hide additional bytes past the limit.
	body := "{}" + strings.Repeat(" ", (16<<20)-2)
	s := NewServer(Config{HTTPClient: &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}})
	const path = "/wallet/getblockbynum"
	got, err := s.postHTTPBytes(t.Context(), path, nil)
	if err != nil || len(got) != len(body) {
		t.Fatalf("at limit: read %d bytes, err %v", len(got), err)
	}
	body += "x"
	if got, err := s.postHTTPBytes(t.Context(), path, nil); err == nil || !strings.Contains(err.Error(), "exceeds") || got != nil {
		t.Fatalf("over limit: read %d bytes, err %v", len(got), err)
	}
}

func TestCachedRemoteHeadConcurrentFallback(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	first := true
	s := NewServer(Config{RemoteNile: "http://nile.test", HTTPClient: &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		if first {
			first = false
			close(started)
			<-release
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"block_header":{"raw_data":{"number":12}}}`))}, nil
	})}})
	s.remoteHead = 10
	fallback := make(chan int64, 1)
	go func() { fallback <- s.cachedRemoteHead(t.Context()) }()
	<-started
	refreshed := s.cachedRemoteHead(t.Context())
	close(release)
	if got := <-fallback; got != 10 || refreshed != 12 || s.cachedRemoteHead(t.Context()) != 12 {
		t.Fatalf("fallback %d, refreshed %d", got, refreshed)
	}
}
