package site

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/*
var webFS embed.FS

// Default navigation targets for the local TRON suite.
const (
	DefaultPortalURL = "http://127.0.0.1:18080"
	DefaultDEXURL    = "http://127.0.0.1:18200"
	DefaultLendURL   = "http://127.0.0.1:18380"
	DefaultEnergyURL = "http://127.0.0.1:18480"
)

// Config configures upstream endpoints for the go-tron official site & live explorer.
type Config struct {
	HTTPURL    string
	RPCURL     string
	GRPCAddr   string
	RemoteNile string
	ProcName   string
	PortalURL  string
	DEXURL     string
	LendURL    string
	EnergyURL  string
	HTTPClient *http.Client
}

// Server serves the embedded go-tron official site and live telemetry/probe APIs.
type Server struct {
	cfg    Config
	client *http.Client
	web    http.Handler

	remoteMu      sync.Mutex
	remoteHead    int64
	remoteFetched time.Time
}

const (
	defaultPerpVaultEVM  = "0x662ae3a939a985260a417d035d175ab9f82730c6"
	defaultPerpVaultB58  = "TKHRJdJ3cTGS8d3gZR7kTcbAezdTjW7yzp"
	defaultMockUSDTEVM   = "0x096a4fc7c28d4ff9a4fefdd1fa6debbc522dc38c"
	defaultMockUSDTB58   = "TApzSSvogm16wGT3WHoeigVEtocUGDr2RZ"
	defaultLendMorphoEVM = "0x84e5B02B5aED3F66c10dbF53d1D4ca0AFa631BF4"
	defaultLendLoanEVM   = "0xB8fA0154Fd3991a16cb74462439f7fE6a76E769c"
	defaultEnergyPoolB58 = "TCrDi83pUoK17GbwxN1SckM3YNXzahWvoN"
	balanceOfSelectorHex = "0x70a08231"
	totalSupplySelector  = "0x18160ddd"
)

var allowedProbeRPCMethods = map[string]bool{
	"web3_clientVersion":   true,
	"eth_chainId":          true,
	"eth_blockNumber":      true,
	"eth_gasPrice":         true,
	"eth_getCode":          true,
	"eth_getBalance":       true,
	"eth_getBlockByNumber": true,
	"eth_call":             true,
}

// Navigation URLs are published to browsers. Accept web links and paths
// served by the same reverse proxy, without forwarding URL credentials.
func navigationURL(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return fallback
	}
	if (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" {
		return raw
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") && !strings.Contains(raw, "\\") {
		return raw
	}
	return fallback
}

// NewServer constructs a go-tron official website HTTP server.
func NewServer(cfg Config) *Server {
	if cfg.HTTPURL == "" {
		cfg.HTTPURL = "http://127.0.0.1:8090"
	}
	if cfg.RPCURL == "" {
		cfg.RPCURL = "http://127.0.0.1:8545"
	}
	if cfg.GRPCAddr == "" {
		cfg.GRPCAddr = "127.0.0.1:50051"
	}
	cfg.PortalURL = navigationURL(cfg.PortalURL, DefaultPortalURL)
	cfg.DEXURL = navigationURL(cfg.DEXURL, DefaultDEXURL)
	cfg.LendURL = navigationURL(cfg.LendURL, DefaultLendURL)
	cfg.EnergyURL = navigationURL(cfg.EnergyURL, DefaultEnergyURL)
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Second}
	}
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	return &Server{
		cfg:    cfg,
		client: client,
		web:    http.FileServer(http.FS(sub)),
	}
}

// Handler returns the HTTP handler for the website and JSON APIs.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/live", s.handleLive)
	mux.HandleFunc("GET /api/block", s.handleBlock)
	mux.HandleFunc("POST /api/probe", s.handleProbe)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "gotron-site"})
	})
	mux.Handle("/", s.web)
	return mux
}

type nodeInfoResp struct {
	HeadBlockID  string `json:"headBlockId"`
	HeadBlockNum int64  `json:"headBlockNum"`
	P2PPort      int    `json:"p2pPort"`
	P2PVersion   int64  `json:"p2pVersion"`
}

type blockSummary struct {
	Number        int64          `json:"number"`
	Hash          string         `json:"hash"`
	Timestamp     int64          `json:"timestamp"`
	Witness       string         `json:"witness"`
	TxCount       int            `json:"txCount"`
	ContractTypes map[string]int `json:"contractTypes"`
}

type blockTxDetail struct {
	Index        int    `json:"index"`
	ContractType string `json:"contractType"`
	Result       string `json:"result"`
	Timestamp    int64  `json:"timestamp"`
}

type blockDetailResp struct {
	Summary      blockSummary    `json:"summary"`
	Transactions []blockTxDetail `json:"transactions"`
}

type processMetrics struct {
	Available bool    `json:"available"`
	PID       int     `json:"pid,omitempty"`
	RSSMB     float64 `json:"rssMb,omitempty"`
	CPUPct    float64 `json:"cpuPct,omitempty"`
	Uptime    string  `json:"uptime,omitempty"`
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	var (
		wg            sync.WaitGroup
		nodeInfo      nodeInfoResp
		nodeInfoErr   error
		chainID       string
		clientVersion string
		evmBlock      int64
		gasPriceHex   string
		rpcLatencyMs  int64
		rpcOK         bool
		grpcOpen      bool
		remoteHead    int64
		proc          processMetrics
	)

	wg.Add(4)
	go func() {
		defer wg.Done()
		nodeInfo, nodeInfoErr = s.fetchNodeInfo(ctx)
	}()
	go func() {
		defer wg.Done()
		t0 := time.Now()
		var okCount int
		if v, err := s.rpcCallString(ctx, "eth_chainId", []any{}); err == nil {
			chainID = v
			okCount++
		}
		if v, err := s.rpcCallString(ctx, "eth_blockNumber", []any{}); err == nil {
			if n, perr := parseHexInt64(v); perr == nil {
				evmBlock = n
				okCount++
			}
		}
		if v, err := s.rpcCallString(ctx, "web3_clientVersion", []any{}); err == nil {
			clientVersion = v
		}
		if v, err := s.rpcCallString(ctx, "eth_gasPrice", []any{}); err == nil {
			gasPriceHex = v
		}
		rpcLatencyMs = time.Since(t0).Milliseconds()
		rpcOK = okCount >= 2
	}()
	go func() {
		defer wg.Done()
		d := net.Dialer{Timeout: 800 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", s.cfg.GRPCAddr)
		if err == nil {
			grpcOpen = true
			_ = conn.Close()
		}
	}()
	go func() {
		defer wg.Done()
		remoteHead = s.cachedRemoteHead(ctx)
		proc = sampleProcessMetrics(ctx, s.cfg.ProcName)
	}()
	wg.Wait()

	head := nodeInfo.HeadBlockNum
	if head == 0 {
		head = evmBlock
	}
	var lag *int64
	if remoteHead > 0 && head > 0 {
		diff := remoteHead - head
		if diff < 0 {
			diff = 0
		}
		lag = &diff
	}

	recent := s.fetchRecentBlocks(ctx, head, 8)
	var latestBlockTime int64
	if len(recent) > 0 {
		latestBlockTime = recent[0].Timestamp
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         nodeInfoErr == nil || rpcOK,
		"fetchedAt":  time.Now().UTC().Format(time.RFC3339),
		"network":    "TRON Nile",
		"headBlock":  head,
		"headHash":   nodeInfo.HeadBlockID,
		"headTimeMs": latestBlockTime,
		"remoteHead": remoteHead,
		"lag":        lag,
		"p2pPort":    nodeInfo.P2PPort,
		"p2pVersion": nodeInfo.P2PVersion,
		"process":    proc,
		"links": map[string]string{
			"portal": s.cfg.PortalURL,
			"dex":    s.cfg.DEXURL,
			"lend":   s.cfg.LendURL,
			"energy": s.cfg.EnergyURL,
		},
		"protocols": map[string]any{
			"http": map[string]any{"ok": nodeInfoErr == nil, "endpoint": s.cfg.HTTPURL},
			"evm": map[string]any{
				"ok":            rpcOK,
				"endpoint":      s.cfg.RPCURL,
				"chainId":       chainID,
				"blockNumber":   evmBlock,
				"clientVersion": clientVersion,
				"gasPrice":      gasPriceHex,
				"latencyMs":     rpcLatencyMs,
			},
			"grpc": map[string]any{"ok": grpcOpen, "endpoint": s.cfg.GRPCAddr},
		},
		"recentBlocks": recent,
	})
}

func (s *Server) handleBlock(w http.ResponseWriter, r *http.Request) {
	rawNum := strings.TrimSpace(r.URL.Query().Get("num"))
	if rawNum == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing num parameter"})
		return
	}
	num, err := strconv.ParseInt(rawNum, 10, 64)
	if err != nil || num < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid block number"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()

	detail, err := s.fetchBlockDetail(ctx, num)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

type probeRequest struct {
	Preset string `json:"preset"`
	Method string `json:"method"`
	Params []any  `json:"params"`
}

func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	t0 := time.Now()
	switch req.Preset {
	case "perp_vault":
		vaultCode, err1 := s.rpcCallString(ctx, "eth_getCode", []any{defaultPerpVaultEVM, "latest"})
		usdtCode, err2 := s.rpcCallString(ctx, "eth_getCode", []any{defaultMockUSDTEVM, "latest"})
		callData := balanceOfSelectorHex + strings.Repeat("0", 24) + strings.TrimPrefix(defaultPerpVaultEVM, "0x")
		balHex, err3 := s.rpcCallString(ctx, "eth_call", []any{map[string]any{"to": defaultMockUSDTEVM, "data": callData}, "latest"})
		if err1 != nil || err2 != nil || err3 != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": firstErr(err1, err2, err3).Error()})
			return
		}
		vaultUsdt := formatUnitsHex(balHex, 6)
		writeJSON(w, http.StatusOK, map[string]any{
			"preset":    "perp_vault",
			"title":     "TRON Perp DEX · PerpVault 实测合约",
			"latencyMs": time.Since(t0).Milliseconds(),
			"highlights": []map[string]string{
				{"label": "PerpVault 地址", "value": defaultPerpVaultB58},
				{"label": "PerpVault 字节码", "value": fmt.Sprintf("%d bytes", hexByteLen(vaultCode))},
				{"label": "MockUSDT 字节码", "value": fmt.Sprintf("%d bytes", hexByteLen(usdtCode))},
				{"label": "金库链上余额", "value": vaultUsdt + " USDT"},
			},
			"tronscanUrl": "https://nile.tronscan.org/#/contract/" + defaultPerpVaultB58,
			"raw": map[string]any{
				"perpVaultEvm":   defaultPerpVaultEVM,
				"mockUsdtEvm":    defaultMockUSDTEVM,
				"vaultCodeBytes": hexByteLen(vaultCode),
				"usdtCodeBytes":  hexByteLen(usdtCode),
				"vaultBalance":   vaultUsdt + " USDT",
				"balanceHex":     balHex,
			},
		})
	case "lend_morpho":
		engineCode, err1 := s.rpcCallString(ctx, "eth_getCode", []any{defaultLendMorphoEVM, "latest"})
		totHex, err2 := s.rpcCallString(ctx, "eth_call", []any{map[string]any{"to": defaultLendLoanEVM, "data": totalSupplySelector}, "latest"})
		if err1 != nil || err2 != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": firstErr(err1, err2).Error()})
			return
		}
		totSupply := formatUnitsHex(totHex, 18)
		writeJSON(w, http.StatusOK, map[string]any{
			"preset":    "lend_morpho",
			"title":     "Lend-Solvent · Morpho Blue Nile 引擎",
			"latencyMs": time.Since(t0).Milliseconds(),
			"highlights": []map[string]string{
				{"label": "Engine 合约", "value": shortAddr(defaultLendMorphoEVM)},
				{"label": "Engine 字节码", "value": fmt.Sprintf("%d bytes", hexByteLen(engineCode))},
				{"label": "LoanToken 总供应", "value": totSupply},
				{"label": "EVM 读状态", "value": "TVM 本地执行通过"},
			},
			"raw": map[string]any{
				"engine":          defaultLendMorphoEVM,
				"engineCodeBytes": hexByteLen(engineCode),
				"loanToken":       defaultLendLoanEVM,
				"totalSupply":     totSupply,
				"totalSupplyHex":  totHex,
			},
		})
	case "energy_pool":
		acct, err := s.postHTTPMap(ctx, "/wallet/getaccount", map[string]any{
			"address": defaultEnergyPoolB58,
			"visible": true,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		balSun := parseAnyInt64(acct["balance"])
		balTrx := fmt.Sprintf("%.2f TRX", float64(balSun)/1e6)
		trc10Count := 0
		switch m := acct["assetV2"].(type) {
		case []any:
			trc10Count = len(m)
		case map[string]any:
			trc10Count = len(m)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"preset":    "energy_pool",
			"title":     "TRON Energy · Nile 能量池账户",
			"latencyMs": time.Since(t0).Milliseconds(),
			"highlights": []map[string]string{
				{"label": "能量池地址", "value": defaultEnergyPoolB58},
				{"label": "可用 TRX 余额", "value": balTrx},
				{"label": "持有 TRC10 种类", "value": strconv.Itoa(trc10Count)},
				{"label": "读取接口", "value": "HTTP /wallet/getaccount"},
			},
			"tronscanUrl": "https://nile.tronscan.org/#/address/" + defaultEnergyPoolB58,
			"raw":         acct,
		})
	case "rpc_status":
		cv, err1 := s.rpcCallString(ctx, "web3_clientVersion", []any{})
		cid, err2 := s.rpcCallString(ctx, "eth_chainId", []any{})
		bnHex, err3 := s.rpcCallString(ctx, "eth_blockNumber", []any{})
		gpHex, err4 := s.rpcCallString(ctx, "eth_gasPrice", []any{})
		if err1 != nil && err2 != nil && err3 != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": firstErr(err1, err2, err3, err4).Error()})
			return
		}
		bn, _ := parseHexInt64(bnHex)
		gp, _ := parseHexInt64(gpHex)
		writeJSON(w, http.StatusOK, map[string]any{
			"preset":    "rpc_status",
			"title":     "go-tron · EVM JSON-RPC 实测探针",
			"latencyMs": time.Since(t0).Milliseconds(),
			"highlights": []map[string]string{
				{"label": "Client", "value": cv},
				{"label": "Chain ID", "value": cid},
				{"label": "最新高度", "value": fmt.Sprintf("#%d", bn)},
				{"label": "Gas Price", "value": fmt.Sprintf("%d SUN", gp)},
			},
			"raw": map[string]any{
				"web3_clientVersion": cv,
				"eth_chainId":        cid,
				"eth_blockNumber":    bnHex,
				"eth_gasPrice":       gpHex,
			},
		})
	default:
		method := strings.TrimSpace(req.Method)
		if !allowedProbeRPCMethods[method] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported preset or read-only RPC method"})
			return
		}
		params := req.Params
		if params == nil {
			params = []any{}
		}
		res, err := s.rpcCallRaw(ctx, method, params)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"method":    method,
			"latencyMs": time.Since(t0).Milliseconds(),
			"raw":       res,
		})
	}
}

func (s *Server) fetchNodeInfo(ctx context.Context) (nodeInfoResp, error) {
	var out nodeInfoResp
	body, err := s.postHTTPBytes(ctx, "/wallet/getnodeinfo", nil)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, err
	}
	return out, nil
}

func (s *Server) fetchRecentBlocks(ctx context.Context, head int64, count int) []blockSummary {
	if head <= 0 || count <= 0 {
		return nil
	}
	if int64(count) > head {
		count = int(head)
	}
	out := make([]blockSummary, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		idx := i
		num := head - int64(i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			detail, err := s.fetchBlockDetail(ctx, num)
			if err == nil {
				out[idx] = detail.Summary
			}
		}()
	}
	wg.Wait()
	filtered := make([]blockSummary, 0, count)
	for _, b := range out {
		if b.Number > 0 {
			filtered = append(filtered, b)
		}
	}
	return filtered
}

func (s *Server) fetchBlockDetail(ctx context.Context, num int64) (blockDetailResp, error) {
	raw, err := s.postHTTPMap(ctx, "/wallet/getblockbynum", map[string]any{"num": num})
	if err != nil {
		return blockDetailResp{}, err
	}
	hdr, _ := raw["block_header"].(map[string]any)
	rawData, _ := hdr["raw_data"].(map[string]any)
	bNum := parseAnyInt64(rawData["number"])
	if bNum == 0 {
		bNum = num
	}
	ts := parseAnyInt64(rawData["timestamp"])
	witness := decodeAddressShort(rawData["witness_address"])
	blockID, _ := raw["blockID"].(string)

	txList, _ := raw["transactions"].([]any)
	counts := make(map[string]int)
	txs := make([]blockTxDetail, 0, len(txList))
	for i, item := range txList {
		tm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		traw, _ := tm["raw_data"].(map[string]any)
		ctype := "Unknown"
		if cs, ok := traw["contract"].([]any); ok && len(cs) > 0 {
			if c0, ok := cs[0].(map[string]any); ok {
				if s, ok := c0["type"].(string); ok && s != "" {
					ctype = s
				}
			}
		}
		counts[ctype]++
		res := "SUCCESS"
		if rets, ok := tm["ret"].([]any); ok && len(rets) > 0 {
			if r0, ok := rets[0].(map[string]any); ok {
				if cr, ok := r0["contractRet"].(string); ok && cr != "" {
					res = cr
				}
			}
		}
		txs = append(txs, blockTxDetail{
			Index:        i,
			ContractType: ctype,
			Result:       res,
			Timestamp:    parseAnyInt64(traw["timestamp"]),
		})
	}

	return blockDetailResp{
		Summary: blockSummary{
			Number:        bNum,
			Hash:          blockID,
			Timestamp:     ts,
			Witness:       witness,
			TxCount:       len(txs),
			ContractTypes: counts,
		},
		Transactions: txs,
	}, nil
}

func (s *Server) cachedRemoteHead(ctx context.Context) int64 {
	if strings.TrimSpace(s.cfg.RemoteNile) == "" {
		return 0
	}
	s.remoteMu.Lock()
	cached := s.remoteHead
	fresh := cached > 0 && time.Since(s.remoteFetched) < 6*time.Second
	s.remoteMu.Unlock()
	if fresh {
		return cached
	}

	url := strings.TrimRight(s.cfg.RemoteNile, "/") + "/wallet/getnowblock"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte("{}")))
	if err != nil {
		return cached
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return cached
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cached
	}
	var payload struct {
		BlockHeader struct {
			RawData struct {
				Number int64 `json:"number"`
			} `json:"raw_data"`
		} `json:"block_header"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&payload); err != nil {
		return cached
	}
	if payload.BlockHeader.RawData.Number > 0 {
		s.remoteMu.Lock()
		s.remoteHead = payload.BlockHeader.RawData.Number
		s.remoteFetched = time.Now()
		s.remoteMu.Unlock()
		return payload.BlockHeader.RawData.Number
	}
	return cached
}

const walletResponseLimit = 16 << 20

func (s *Server) postHTTPBytes(ctx context.Context, path string, body any) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	url := strings.TrimRight(s.cfg.HTTPURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, walletResponseLimit+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream %s returned HTTP %d", path, resp.StatusCode)
	}
	if len(data) > walletResponseLimit {
		return nil, fmt.Errorf("upstream %s response exceeds %d bytes", path, walletResponseLimit)
	}
	return data, nil
}

func (s *Server) postHTTPMap(ctx context.Context, path string, body any) (map[string]any, error) {
	data, err := s.postHTTPBytes(ctx, path, body)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected trailing wallet response data")
	}
	return out, nil
}

func (s *Server) rpcCallRaw(ctx context.Context, method string, params []any) (any, error) {
	reqBody, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.RPCURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var parsed struct {
		Result any `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&parsed); err != nil {
		return nil, err
	}
	if parsed.Error != nil {
		return nil, errors.New(parsed.Error.Message)
	}
	return parsed.Result, nil
}

func (s *Server) rpcCallString(ctx context.Context, method string, params []any) (string, error) {
	res, err := s.rpcCallRaw(ctx, method, params)
	if err != nil {
		return "", err
	}
	str, ok := res.(string)
	if !ok {
		return "", fmt.Errorf("rpc %s returned non-string", method)
	}
	return str, nil
}

func sampleProcessMetrics(ctx context.Context, procName string) processMetrics {
	if strings.TrimSpace(procName) == "" {
		return processMetrics{}
	}
	pctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(pctx, "pgrep", "-x", procName).Output()
	if err != nil {
		return processMetrics{}
	}
	lines := strings.Fields(string(out))
	if len(lines) == 0 {
		return processMetrics{}
	}
	pidStr := lines[0]
	psOut, err := exec.CommandContext(pctx, "ps", "-o", "pid=,rss=,pcpu=,etime=", "-p", pidStr).Output()
	if err != nil {
		return processMetrics{}
	}
	fields := strings.Fields(string(psOut))
	if len(fields) < 4 {
		return processMetrics{}
	}
	pid, _ := strconv.Atoi(fields[0])
	rssKB, _ := strconv.ParseFloat(fields[1], 64)
	cpuPct, _ := strconv.ParseFloat(fields[2], 64)
	return processMetrics{
		Available: pid > 0 && rssKB > 0,
		PID:       pid,
		RSSMB:     float64(int((rssKB/1024.0)*10+0.5)) / 10.0,
		CPUPct:    cpuPct,
		Uptime:    fields[3],
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func parseHexInt64(h string) (int64, error) {
	h = strings.TrimPrefix(strings.TrimSpace(h), "0x")
	if h == "" {
		return 0, errors.New("empty hex")
	}
	return strconv.ParseInt(h, 16, 64)
}

func parseAnyInt64(v any) int64 {
	switch t := v.(type) {
	case json.Number:
		n, _ := t.Int64()
		return n
	case float64:
		return int64(t)
	case int64:
		return t
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	default:
		return 0
	}
}

func hexByteLen(h string) int {
	clean := strings.TrimPrefix(strings.TrimSpace(h), "0x")
	return len(clean) / 2
}

func formatUnitsHex(h string, decimals int) string {
	clean := strings.TrimPrefix(strings.TrimSpace(h), "0x")
	if clean == "" {
		return "0"
	}
	val, ok := new(big.Int).SetString(clean, 16)
	if !ok {
		return "0"
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	whole := new(big.Int).Quo(val, scale)
	rem := new(big.Int).Mod(val, scale)
	if rem.Sign() == 0 {
		return whole.String()
	}
	remStr := fmt.Sprintf("%0*s", decimals, rem.String())
	if len(remStr) > 2 {
		remStr = remStr[:2]
	}
	remStr = strings.TrimRight(remStr, "0")
	if remStr == "" {
		return whole.String()
	}
	return whole.String() + "." + remStr
}

func decodeAddressShort(v any) string {
	s, ok := v.(string)
	if !ok || s == "" {
		return "--"
	}
	if len(s) == 42 && strings.HasPrefix(s, "41") {
		return "0x" + s[2:8] + "…" + s[len(s)-4:]
	}
	if len(s) > 12 {
		return s[:6] + "…" + s[len(s)-4:]
	}
	return s
}

func shortAddr(a string) string {
	if len(a) <= 14 {
		return a
	}
	return a[:8] + "…" + a[len(a)-6:]
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return errors.New("probe failed")
}
