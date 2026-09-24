// Package api hosts the node's external interfaces. The live slice implements the high-value
// HTTP wallet reads, signed transaction submission, JSON-RPC compatibility, and a protobuf
// gRPC read/submission surface; broad Wallet method parity remains explicit follow-up work
// rather than silent stubs.
package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/consensus"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Backend is the read-only node surface consumed by HTTP/JSON-RPC. Keeping this interface
// in api avoids an import cycle with node.Manager and makes handler tests deterministic.
type Backend interface {
	HeadBlock() *core.Block
	Account([]byte) (*core.Account, error)
}

// Server aggregates the API endpoints.
type Server struct {
	cfg *config.Config
	log *slog.Logger

	mu       sync.Mutex
	backend  Backend
	httpSrv  *http.Server
	jsonSrv  *http.Server
	grpcSrv  *grpc.Server
	httpAddr string
	jsonAddr string
	grpcAddr string
}

// New constructs the API server. SetBackend must be called before Start for state reads;
// the health endpoint still starts without a backend so process supervision can observe a
// node that is bootstrapping.
func New(cfg *config.Config, log *slog.Logger) *Server {
	return &Server{cfg: cfg, log: log}
}

// SetBackend attaches the live Manager read surface. It is safe before Start only.
func (s *Server) SetBackend(b Backend) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backend = b
}

// Start binds enabled HTTP, JSON-RPC, and gRPC endpoints. The endpoint listeners are real TCP
// servers (port 0 is accepted for tests); each protocol is independent so disabling one does
// not change the others.
func (s *Server) Start(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.httpSrv != nil || s.jsonSrv != nil || s.grpcSrv != nil {
		return errors.New("api: already started")
	}
	var opened []*http.Server
	closeOpened := func() {
		for _, srv := range opened {
			_ = srv.Close()
		}
		if s.grpcSrv != nil {
			s.grpcSrv.Stop()
		}
	}
	if s.cfg.HTTP.Enable {
		srv, addr, err := s.listen(s.cfg.HTTP.Port, s.httpHandler())
		if err != nil {
			return fmt.Errorf("api: listen http: %w", err)
		}
		s.httpSrv, s.httpAddr = srv, addr
		opened = append(opened, srv)
	}
	if s.cfg.JSONRPC.Enable {
		srv, addr, err := s.listen(s.cfg.JSONRPC.Port, s.jsonRPCHandler())
		if err != nil {
			closeOpened()
			s.httpSrv, s.httpAddr = nil, ""
			return fmt.Errorf("api: listen jsonrpc: %w", err)
		}
		s.jsonSrv, s.jsonAddr = srv, addr
		opened = append(opened, srv)
	}
	if s.cfg.GRPC.Enable {
		srv, addr, err := s.listenGRPC()
		if err != nil {
			closeOpened()
			s.httpSrv, s.httpAddr = nil, ""
			s.jsonSrv, s.jsonAddr = nil, ""
			return fmt.Errorf("api: listen grpc: %w", err)
		}
		s.grpcSrv, s.grpcAddr = srv, addr
	}
	s.log.Info("api: started", "http", s.httpAddr, "jsonrpc", s.jsonAddr,
		"grpc", s.grpcAddr)
	return nil
}

func (s *Server) listen(port int, handler http.Handler) (*http.Server, string, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
	if err != nil {
		return nil, "", err
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("api: serve", "addr", ln.Addr().String(), "err", err)
		}
	}()
	return srv, ln.Addr().String(), nil
}

// Stop shuts the endpoints down. Close is intentionally used rather than waiting for
// in-flight RPCs: Node.Stop first stops producers/peers, then makes reads fail fast before
// committing and closing chain state.
func (s *Server) Stop() error {
	s.mu.Lock()
	httpSrv, jsonSrv, grpcSrv := s.httpSrv, s.jsonSrv, s.grpcSrv
	s.httpSrv, s.jsonSrv, s.grpcSrv = nil, nil, nil
	s.httpAddr, s.jsonAddr, s.grpcAddr = "", "", ""
	s.mu.Unlock()
	var first error
	for _, srv := range []*http.Server{httpSrv, jsonSrv} {
		if srv == nil {
			continue
		}
		if err := srv.Close(); err != nil && first == nil {
			first = err
		}
	}
	if grpcSrv != nil {
		grpcSrv.Stop()
	}
	s.log.Info("api: stopped")
	return first
}

// HTTPAddr and JSONRPCAddr expose the bound address for health checks and integration tests.
func (s *Server) HTTPAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.httpAddr
}

func (s *Server) JSONRPCAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jsonAddr
}

// GRPCAddr exposes the bound gRPC address for integration tests and process supervision.
func (s *Server) GRPCAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grpcAddr
}

func (s *Server) httpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/wallet/getnowblock", s.handleNowBlock)
	mux.HandleFunc("/wallet/getblockbynum", s.handleBlockByNumber)
	mux.HandleFunc("/wallet/getblockbyid", s.handleBlockByID)
	mux.HandleFunc("/wallet/gettransactionbyid", s.handleTransactionByID)
	mux.HandleFunc("/wallet/gettransactioninfobyid", s.handleTransactionInfoByID)
	mux.HandleFunc("/wallet/getaccount", s.handleAccount)
	mux.HandleFunc("/wallet/getnodeinfo", s.handleNodeInfo)
	mux.HandleFunc("/wallet/getshadowstatus", s.handleShadowStatus)
	mux.HandleFunc("/wallet/broadcasttransaction", s.handleBroadcastTransaction)
	return limitBody(mux, 4<<20)
}

func (s *Server) jsonRPCHandler() http.Handler {
	return limitBody(http.HandlerFunc(s.handleJSONRPC), 4<<20)
}

func limitBody(next http.Handler, max int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, max)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) backendSnapshot() Backend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backend
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleNowBlock(w http.ResponseWriter, _ *http.Request) {
	b := s.backendSnapshot()
	if b == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "node state is not ready")
		return
	}
	head := b.HeadBlock()
	if head == nil {
		writeAPIError(w, http.StatusNotFound, "chain head is not initialized")
		return
	}
	writeProtoJSON(w, head)
}

type blockBackend interface {
	BlockByNumber(int64) (*core.Block, error)
	BlockByID([]byte) (*core.Block, error)
}

type transactionReader interface {
	TransactionByID([]byte) (*core.Transaction, *core.Block, error)
	TransactionInfoByID([]byte) (*core.TransactionInfo, error)
}

func (s *Server) handleBlockByNumber(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backendSnapshot().(blockBackend)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "block lookup is not available")
		return
	}
	value := strings.TrimSpace(r.URL.Query().Get("num"))
	if value == "" {
		writeAPIError(w, http.StatusBadRequest, "num is required")
		return
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number < 0 {
		writeAPIError(w, http.StatusBadRequest, "num must be a non-negative decimal height")
		return
	}
	block, err := b.BlockByNumber(number)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "block not found")
		return
	}
	writeProtoJSON(w, block)
}

func (s *Server) handleBlockByID(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backendSnapshot().(blockBackend)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "block lookup is not available")
		return
	}
	value := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("value")), "0x"), "0X")
	id, err := hex.DecodeString(value)
	if err != nil || len(id) != block.HashLen {
		writeAPIError(w, http.StatusBadRequest, "value must be a 32-byte block id hex")
		return
	}
	result, err := b.BlockByID(id)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "block not found")
		return
	}
	writeProtoJSON(w, result)
}

func (s *Server) handleTransactionByID(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.backendSnapshot().(transactionReader)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "transaction lookup is not available")
		return
	}
	id, err := parseBytesParam(r, block.HashLen)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	tx, _, err := reader.TransactionByID(id)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "transaction not found")
		return
	}
	writeProtoJSON(w, tx)
}

func (s *Server) handleTransactionInfoByID(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.backendSnapshot().(transactionReader)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "transaction lookup is not available")
		return
	}
	id, err := parseBytesParam(r, block.HashLen)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := reader.TransactionInfoByID(id)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "transaction info not found")
		return
	}
	writeProtoJSON(w, info)
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	b := s.backendSnapshot()
	if b == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "node state is not ready")
		return
	}
	addr, err := parseAddress(r.URL.Query().Get("address"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	a, err := b.Account(addr)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "account not found")
		return
	}
	writeProtoJSON(w, a)
}

func (s *Server) handleNodeInfo(w http.ResponseWriter, _ *http.Request) {
	result := map[string]any{"p2pVersion": s.cfg.Net.P2PVersion, "p2pPort": s.cfg.Net.P2PPort}
	if b := s.backendSnapshot(); b != nil {
		if head := b.HeadBlock(); head != nil {
			result["headBlockNum"] = head.GetBlockHeader().GetRawData().GetNumber()
			result["headBlockId"] = hex.EncodeToString(mustBlockID(head))
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// shadowBackend is intentionally optional so ordinary API backends do not need to
// allocate a monitor. The endpoint is read-only and reports only detached diagnostics.
type shadowBackend interface {
	ShadowReports() ([]consensus.Difference, uint64)
	ShadowEnabled() bool
}

func (s *Server) handleShadowStatus(w http.ResponseWriter, _ *http.Request) {
	b := s.backendSnapshot()
	sb, ok := b.(shadowBackend)
	if !ok || !sb.ShadowEnabled() {
		writeAPIError(w, http.StatusNotFound, "shadow monitor is disabled")
		return
	}
	reports, mismatches := sb.ShadowReports()
	type report struct {
		BlockNumber  int64  `json:"blockNumber"`
		Expected     string `json:"expected"`
		Actual       string `json:"actual"`
		BlockIDMatch bool   `json:"blockIdMatch"`
		NumberMatch  bool   `json:"numberMatch"`
		ParentMatch  bool   `json:"parentMatch"`
		TxRootMatch  bool   `json:"txRootMatch"`
		Error        string `json:"error,omitempty"`
	}
	out := make([]report, len(reports))
	for i, r := range reports {
		out[i] = report{
			BlockNumber:  r.BlockNumber,
			Expected:     hex.EncodeToString(r.Expected),
			Actual:       hex.EncodeToString(r.Actual),
			BlockIDMatch: r.BlockIDMatch,
			NumberMatch:  r.NumberMatch,
			ParentMatch:  r.ParentMatch,
			TxRootMatch:  r.TxRootMatch,
			Error:        r.Error,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"mismatches": mismatches, "reports": out})
}

type transactionBackend interface {
	PushTransaction(*core.Transaction) ([]byte, error)
}

func (s *Server) handleBroadcastTransaction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "broadcasttransaction requires POST")
		return
	}
	tb, ok := s.backendSnapshot().(transactionBackend)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "transaction submission is not available")
		return
	}
	var tx core.Transaction
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, fmt.Sprintf("read transaction: %v", err))
		return
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(body, &tx); err != nil {
		writeAPIError(w, http.StatusBadRequest, fmt.Sprintf("invalid transaction: %v", err))
		return
	}
	txID, err := tb.PushTransaction(&tx)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": true, "txid": hex.EncodeToString(txID)})
}

type rpcRequest struct {
	JSONRPC string            `json:"jsonrpc"`
	ID      json.RawMessage   `json:"id"`
	Method  string            `json:"method"`
	Params  []json.RawMessage `json:"params"`
}

func (s *Server) handleJSONRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeRPCError(w, nil, -32600, "JSON-RPC requires POST")
		return
	}
	var req rpcRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(&req); err != nil || req.Method == "" {
		writeRPCError(w, req.ID, -32600, "invalid JSON-RPC request")
		return
	}
	result, err := s.rpcResult(req.Method, req.Params)
	if err != nil {
		code := -32601
		if strings.HasPrefix(err.Error(), "invalid params:") {
			code = -32602
		}
		writeRPCError(w, req.ID, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "result": result})
}

func (s *Server) rpcResult(method string, params []json.RawMessage) (any, error) {
	b := s.backendSnapshot()
	switch method {
	case "web3_clientVersion":
		return "go-tron/dev", nil
	case "net_version":
		return "728126428", nil
	case "eth_chainId":
		return "0x2b6653dc", nil // 728126428, TRON mainnet
	case "eth_blockNumber":
		if b == nil || b.HeadBlock() == nil {
			return nil, errors.New("node state is not ready")
		}
		return quantity(b.HeadBlock().GetBlockHeader().GetRawData().GetNumber()), nil
	case "eth_getBalance":
		if len(params) == 0 {
			return nil, errors.New("invalid params: missing address")
		}
		var raw string
		if err := json.Unmarshal(params[0], &raw); err != nil {
			return nil, errors.New("invalid params: address must be a string")
		}
		addr, err := parseAddress(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
		if b == nil {
			return nil, errors.New("node state is not ready")
		}
		a, err := b.Account(addr)
		if err != nil {
			return quantity(0), nil
		}
		return quantity(a.GetBalance()), nil
	case "eth_getBlockByNumber":
		if b == nil || b.HeadBlock() == nil {
			return nil, errors.New("node state is not ready")
		}
		if len(params) == 0 {
			return rpcBlock(b.HeadBlock()), nil
		}
		var value string
		if err := json.Unmarshal(params[0], &value); err != nil {
			return nil, errors.New("invalid params: block number must be a string")
		}
		if value == "latest" || value == "pending" {
			return rpcBlock(b.HeadBlock()), nil
		}
		value = strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
		number, err := strconv.ParseInt(value, 16, 64)
		if err != nil || number < 0 {
			return nil, errors.New("invalid params: block number is not a quantity")
		}
		if reader, ok := b.(blockBackend); ok {
			block, err := reader.BlockByNumber(number)
			if err != nil {
				return nil, nil
			}
			return rpcBlock(block), nil
		}
		return nil, nil
	case "eth_getBlockByHash":
		if len(params) == 0 {
			return nil, errors.New("invalid params: missing block hash")
		}
		var value string
		if err := json.Unmarshal(params[0], &value); err != nil {
			return nil, errors.New("invalid params: block hash must be a string")
		}
		value = strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
		id, err := hex.DecodeString(value)
		if err != nil || len(id) != block.HashLen {
			return nil, errors.New("invalid params: block hash must be 32-byte hex")
		}
		if reader, ok := b.(blockBackend); ok {
			candidate, err := reader.BlockByID(id)
			if err != nil {
				return nil, nil
			}
			return rpcBlock(candidate), nil
		}
		return nil, nil
	case "eth_getTransactionByHash":
		if len(params) == 0 {
			return nil, errors.New("invalid params: missing transaction hash")
		}
		var value string
		if err := json.Unmarshal(params[0], &value); err != nil {
			return nil, errors.New("invalid params: transaction hash must be a string")
		}
		id, err := decodeFixedHex(value, block.HashLen)
		if err != nil {
			return nil, fmt.Errorf("invalid params: transaction hash: %w", err)
		}
		reader, ok := b.(transactionReader)
		if !ok {
			return nil, nil
		}
		tx, containing, err := reader.TransactionByID(id)
		if err != nil {
			return nil, nil
		}
		return rpcTransaction(tx, containing), nil
	case "eth_getTransactionReceipt":
		if len(params) == 0 {
			return nil, errors.New("invalid params: missing transaction hash")
		}
		var value string
		if err := json.Unmarshal(params[0], &value); err != nil {
			return nil, errors.New("invalid params: transaction hash must be a string")
		}
		id, err := decodeFixedHex(value, block.HashLen)
		if err != nil {
			return nil, fmt.Errorf("invalid params: transaction hash: %w", err)
		}
		reader, ok := b.(transactionReader)
		if !ok {
			return nil, nil
		}
		info, err := reader.TransactionInfoByID(id)
		if err != nil {
			return nil, nil
		}
		return rpcTransactionReceipt(info), nil
	case "eth_sendRawTransaction":
		if len(params) == 0 {
			return nil, errors.New("invalid params: missing raw transaction")
		}
		var encoded string
		if err := json.Unmarshal(params[0], &encoded); err != nil {
			return nil, errors.New("invalid params: raw transaction must be a hex string")
		}
		encoded = strings.TrimPrefix(strings.TrimPrefix(encoded, "0x"), "0X")
		raw, err := hex.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("invalid params: raw transaction hex: %w", err)
		}
		tb, ok := b.(transactionBackend)
		if !ok {
			return nil, errors.New("transaction submission is not available")
		}
		tx := new(core.Transaction)
		if err := proto.Unmarshal(raw, tx); err != nil {
			return nil, fmt.Errorf("invalid params: decode transaction: %w", err)
		}
		txID, err := tb.PushTransaction(tx)
		if err != nil {
			return nil, err
		}
		return "0x" + hex.EncodeToString(txID), nil
	default:
		return nil, fmt.Errorf("method not found: %s", method)
	}
}

func rpcBlock(b *core.Block) map[string]any {
	head := b.GetBlockHeader().GetRawData()
	id := mustBlockID(b)
	return map[string]any{
		"number":       quantity(head.GetNumber()),
		"hash":         "0x" + hex.EncodeToString(id),
		"parentHash":   "0x" + hex.EncodeToString(head.GetParentHash()),
		"timestamp":    quantity(head.GetTimestamp()),
		"transactions": []any{},
	}
}

func rpcTransaction(tx *core.Transaction, containing *core.Block) map[string]any {
	id := actuator.TxID(tx)
	blockID := mustBlockID(containing)
	number := containing.GetBlockHeader().GetRawData().GetNumber()
	return map[string]any{
		"hash":             "0x" + hex.EncodeToString(id),
		"blockHash":        "0x" + hex.EncodeToString(blockID),
		"blockNumber":      quantity(number),
		"transactionIndex": quantity(0),
		"input":            "0x" + hex.EncodeToString(mustMarshalTransaction(tx)),
	}
}

func rpcTransactionReceipt(info *core.TransactionInfo) map[string]any {
	status := "0x1"
	if info.GetResult() == core.TransactionInfo_FAILED {
		status = "0x0"
	}
	return map[string]any{
		"transactionHash":   "0x" + hex.EncodeToString(info.GetId()),
		"blockNumber":       quantity(info.GetBlockNumber()),
		"status":            status,
		"cumulativeGasUsed": quantity(info.GetReceipt().GetEnergyUsageTotal()),
	}
}

func mustMarshalTransaction(tx *core.Transaction) []byte {
	encoded, _ := proto.MarshalOptions{Deterministic: true}.Marshal(tx)
	return encoded
}

func decodeFixedHex(value string, size int) ([]byte, error) {
	value = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(value), "0x"), "0X")
	b, err := hex.DecodeString(value)
	if err != nil || len(b) != size {
		return nil, fmt.Errorf("want %d-byte hex", size)
	}
	return b, nil
}

func parseBytesParam(r *http.Request, size int) ([]byte, error) {
	value := strings.TrimSpace(r.URL.Query().Get("value"))
	if value == "" && r.Body != nil {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			return nil, fmt.Errorf("read request: %w", err)
		}
		var message apiProto.BytesMessage
		if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(body, &message); err == nil && len(message.GetValue()) == size {
			return append([]byte(nil), message.GetValue()...), nil
		}
		var object struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(body, &object); err == nil {
			value = object.Value
		}
	}
	if value == "" {
		return nil, errors.New("value is required")
	}
	return decodeFixedHex(value, size)
}

func parseAddress(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("address is required")
	}
	if strings.HasPrefix(raw, "0x") || strings.HasPrefix(raw, "0X") {
		raw = raw[2:]
	}
	if len(raw) == 40 {
		h, err := hex.DecodeString(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid address hex: %w", err)
		}
		a, err := address.FromHash(h)
		if err != nil {
			return nil, err
		}
		return a.Bytes(), nil
	}
	if len(raw) == 42 {
		b, err := hex.DecodeString(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid address hex: %w", err)
		}
		a, err := address.FromBytes(b)
		if err != nil {
			return nil, err
		}
		return a.Bytes(), nil
	}
	a, err := address.FromBase58(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid address: %w", err)
	}
	return a.Bytes(), nil
}

func quantity(v int64) string {
	if v < 0 {
		return "0x0"
	}
	return "0x" + strconv.FormatInt(v, 16)
}

func rawID(id json.RawMessage) any {
	if len(id) == 0 || string(id) == "null" {
		return nil
	}
	var v any
	if json.Unmarshal(id, &v) == nil {
		return v
	}
	return nil
}

func writeProtoJSON(w http.ResponseWriter, msg proto.Message) {
	b, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(msg)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"Error": message})
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"jsonrpc": "2.0", "id": rawID(id), "error": map[string]any{"code": code, "message": message},
	})
}

func mustBlockID(b *core.Block) []byte {
	id, err := block.ID(b)
	if err != nil {
		return nil
	}
	return id
}
