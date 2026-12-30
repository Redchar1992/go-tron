// Package api hosts the node's external interfaces. The live slice implements the high-value
// HTTP wallet reads, signed transaction submission, JSON-RPC compatibility, and a protobuf
// gRPC read/submission surface; broad Wallet method parity remains explicit follow-up work
// rather than silent stubs.
package api

import (
	"bytes"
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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/merkle"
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

	mu              sync.Mutex
	backend         Backend
	backendRevision uint64
	httpSrv         *http.Server
	jsonSrv         *http.Server
	grpcSrv         *grpc.Server
	httpAddr        string
	jsonAddr        string
	grpcAddr        string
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
	s.backendRevision++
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
		srv, addr, err := s.listen(s.cfg.HTTP.Host, s.cfg.HTTP.Port, s.httpHandler())
		if err != nil {
			return fmt.Errorf("api: listen http: %w", err)
		}
		s.httpSrv, s.httpAddr = srv, addr
		opened = append(opened, srv)
	}
	if s.cfg.JSONRPC.Enable {
		srv, addr, err := s.listen(s.cfg.JSONRPC.Host, s.cfg.JSONRPC.Port, s.jsonRPCHandler())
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

func (s *Server) listen(host string, port int, handler http.Handler) (*http.Server, string, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(host), strconv.Itoa(port)))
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
	mux.HandleFunc("/wallet/getaccountresource", s.handleAccountResource)
	mux.HandleFunc("/wallet/getchainparameters", s.handleChainParameters)
	mux.HandleFunc("/wallet/listwitnesses", s.handleListWitnesses)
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
	b, _ := s.backendBinding()
	return b
}

func (s *Server) backendBinding() (Backend, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backend, s.backendRevision
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleNowBlock(w http.ResponseWriter, _ *http.Request) {
	b, revision := s.backendBinding()
	if head, checked, failure := s.readNileWalletNowBlock(b, revision); checked {
		(walletBlockRead{checked: true}).writeHTTP(w, head, failure)
		return
	}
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

type witnessLister interface {
	ListWitnesses() ([]*core.Witness, error)
}

func (s *Server) handleListWitnesses(w http.ResponseWriter, _ *http.Request) {
	b := s.backendSnapshot()
	if b == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "node state is not ready")
		return
	}
	lister, ok := b.(witnessLister)
	if !ok {
		writeAPIError(w, http.StatusNotImplemented, "witness listing is not available")
		return
	}
	list, err := lister.ListWitnesses()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeProtoJSON(w, &apiProto.WitnessList{Witnesses: list})
}

func (s *Server) readNileWalletNowBlock(b Backend, revision uint64) (*core.Block, bool, *walletBlockFailure) {
	head, checked, err := s.readNileNowHead(b, revision)
	if !checked || err != nil {
		return nil, checked, walletNowHeadFailure(err)
	}
	head, failure := s.checkNileWalletBlockBody(head, revision)
	return head, true, failure
}

func walletNowHeadFailure(err error) *walletBlockFailure {
	if err == nil {
		return nil
	}
	code := http.StatusServiceUnavailable
	if err == errRPCBlockHeader || err == errRPCIdentityMismatch {
		code = http.StatusBadGateway
	}
	return &walletBlockFailure{httpCode: code, message: err.Error()}
}

type nileNowSnapshot struct {
	head *core.Block
	id   []byte
}

func (s *Server) readNileNowHead(b Backend, revision uint64) (*core.Block, bool, error) {
	snapshot, checked, err := s.readNileNowSnapshot(b, revision)
	return snapshot.head, checked, err
}

// Read one detached head, not a height-zero lookup or a proof of ancestry.
// checked also covers invalid profiles so they never fall back to legacy.
func (s *Server) readNileNowSnapshot(b Backend, revision uint64) (empty nileNowSnapshot, checked bool, err error) {
	if s.cfg == nil {
		return empty, false, nil
	}
	identity, err := s.rpcNetworkIdentity()
	if err != nil {
		return empty, true, err
	}
	if identity == nil {
		return empty, false, nil
	}
	if _, current := s.backendBinding(); current != revision {
		return empty, true, errRPCIdentityRebound
	}
	if b == nil {
		return empty, true, errRPCBlockUnavailable
	}
	head := b.HeadBlock()
	if _, current := s.backendBinding(); current != revision {
		return empty, true, errRPCIdentityRebound
	}
	raw := head.GetBlockHeader().GetRawData()
	id, err := checkedNileHeaderID(raw)
	if err != nil {
		return empty, true, err
	}
	if err := s.checkHeaderAnchor(raw, id); err != nil {
		return empty, true, err
	}
	if _, current := s.backendBinding(); current != revision {
		return empty, true, errRPCIdentityRebound
	}
	return nileNowSnapshot{head: head, id: id}, true, nil
}

// Check the original raw message before hashing. Legal unknown fields stay
// in the input; dropping them would identify a different header.
func checkedNileHeaderID(raw *core.BlockHeaderRaw) ([]byte, error) {
	if raw == nil {
		return nil, errRPCBlockUnavailable
	}
	if raw.GetNumber() < 0 || raw.GetTimestamp() < 0 {
		return nil, errRPCBlockHeader
	}
	// Reject malformed supplied fields on non-genesis Nile headers. Keep
	// omitted fields for header-only backends and the pinned genesis as-is.
	if raw.GetNumber() > 0 {
		witness, stateRoot := raw.GetWitnessAddress(), raw.GetAccountStateRoot()
		if raw.GetVersion() < 0 || raw.GetWitnessId() < 0 ||
			(len(witness) != 0 && (len(witness) != address.Length || witness[0] != address.Prefix)) ||
			(len(stateRoot) != 0 && len(stateRoot) != block.HashLen) {
			return nil, errRPCBlockHeader
		}
	}
	// At higher heights an omitted parent is still allowed. A supplied ID
	// must encode the previous height, not prove the rest of the ancestry.
	// Height one retains its separate full genesis anchor check.
	if height := raw.GetNumber(); height > 1 {
		if parent := raw.GetParentHash(); len(parent) != 0 &&
			(len(parent) != block.HashLen || block.NumberFromID(parent) != height-1) {
			return nil, errRPCBlockHeader
		}
	}
	// Go's protobuf encoder may copy malformed unknown wire bytes verbatim
	// from a constructed message; do not hash such bytes as a valid header.
	for unknown := raw.ProtoReflect().GetUnknown(); len(unknown) > 0; {
		_, _, n := protowire.ConsumeField(unknown)
		if n <= 0 {
			return nil, errRPCBlockHeader
		}
		unknown = unknown[n:]
	}
	id, err := block.IDFromHeaderRaw(raw)
	if err != nil {
		return nil, errRPCBlockHeader
	}
	return id, nil
}

// Only block zero and the immediate child of block zero have a locally
// checkable relationship to the fixed network genesis.
func checkHeaderAnchor(raw *core.BlockHeaderRaw, id []byte, genesisID string) error {
	height := raw.GetNumber()
	if (height == 0 && hex.EncodeToString(id) != genesisID) ||
		(height == 1 && hex.EncodeToString(raw.GetParentHash()) != genesisID) {
		return errRPCIdentityMismatch
	}
	return nil
}

func (s *Server) expectedGenesisID() string {
	if identity, err := s.rpcNetworkIdentity(); err == nil && identity != nil && identity.GenesisID != "" {
		return identity.GenesisID
	}
	return config.NileGenesisID
}

func (s *Server) checkHeaderAnchor(raw *core.BlockHeaderRaw, id []byte) error {
	return checkHeaderAnchor(raw, id, s.expectedGenesisID())
}

type blockNumberReader interface {
	BlockByNumber(int64) (*core.Block, error)
}

type blockBackend interface {
	blockNumberReader
	BlockByID([]byte) (*core.Block, error)
}

type transactionReader interface {
	TransactionByID([]byte) (*core.Transaction, *core.Block, error)
	TransactionInfoByID([]byte) (*core.TransactionInfo, error)
}

type walletBlockFailure struct {
	httpCode int
	message  string
}

var (
	walletBlockBadConfig   = &walletBlockFailure{http.StatusServiceUnavailable, "invalid chain identity configuration"}
	walletBlockUnavailable = &walletBlockFailure{http.StatusServiceUnavailable, "block lookup is not available"}
	walletBlockReadFailed  = &walletBlockFailure{http.StatusServiceUnavailable, "could not read selected local block"}
	walletBlockNotFound    = &walletBlockFailure{http.StatusNotFound, "block not found"}
	walletBlockBadNumber   = &walletBlockFailure{http.StatusBadRequest, "num must be a non-negative decimal height"}
	walletBlockBadID       = &walletBlockFailure{http.StatusBadRequest, "value must be a 32-byte block id hex"}
	walletBlockBadIDHeight = &walletBlockFailure{http.StatusBadRequest, "block id encodes a negative height"}
	walletBlockBadHeader   = &walletBlockFailure{http.StatusBadGateway, "invalid local block header"}
	walletBlockConflict    = &walletBlockFailure{http.StatusBadGateway, "local block conflicts with requested height, ID, or Nile genesis"}
	walletBlockRebound     = &walletBlockFailure{http.StatusServiceUnavailable, "node state source changed; retry"}
)

// walletBlockRead binds an exact native lookup to one backend. The checked
// path validates the returned capsule and any attached transactions, not
// the block's nonzero ancestry or finality.
type walletBlockRead struct {
	server   *Server
	reader   blockBackend
	revision uint64
	checked  bool
}

func (s *Server) walletBlockReader() (walletBlockRead, *walletBlockFailure) {
	var checked bool
	if s.cfg != nil {
		identity, err := s.cfg.NetworkIdentity()
		if err != nil {
			return walletBlockRead{}, walletBlockBadConfig
		}
		checked = identity != nil
	}
	b, revision := s.backendBinding()
	reader, ok := b.(blockBackend)
	if !ok && !checked {
		return walletBlockRead{}, walletBlockUnavailable
	}
	return walletBlockRead{server: s, reader: reader, revision: revision, checked: checked}, nil
}

func (q walletBlockRead) byNumber(number int64) (*core.Block, *walletBlockFailure) {
	if q.checked && number < 0 {
		return nil, walletBlockBadNumber
	}
	if q.reader == nil {
		return nil, walletBlockUnavailable
	}
	candidate, err := q.reader.BlockByNumber(number)
	return q.checkResult(candidate, err, number, nil)
}

func (q walletBlockRead) byID(id []byte) (*core.Block, *walletBlockFailure) {
	lookup := id
	if q.checked {
		if len(id) != block.HashLen {
			return nil, walletBlockBadID
		}
		if block.NumberFromID(id) < 0 {
			return nil, walletBlockBadIDHeight
		}
		// Keep the original selector even if a backend reuses its input buffer.
		lookup = bytes.Clone(id)
	}
	if q.reader == nil {
		return nil, walletBlockUnavailable
	}
	candidate, err := q.reader.BlockByID(lookup)
	return q.checkResult(candidate, err, 0, id)
}

func (q walletBlockRead) checkResult(candidate *core.Block, err error, number int64, id []byte) (*core.Block, *walletBlockFailure) {
	if !q.checked {
		if err != nil {
			return nil, walletBlockNotFound
		}
		return candidate, nil
	}
	if err != nil {
		// Native backends may collapse storage errors and missing history.
		// Neither proves the requested block is absent.
		return nil, walletBlockReadFailed
	}
	if candidate == nil {
		return nil, walletBlockUnavailable
	}
	raw := candidate.GetBlockHeader().GetRawData()
	computed, err := checkedNileHeaderID(raw)
	if err != nil {
		return nil, walletBlockBadHeader
	}
	if (id == nil && number != raw.GetNumber()) || (id != nil && !bytes.Equal(id, computed)) ||
		q.server.checkHeaderAnchor(raw, computed) != nil {
		return nil, walletBlockConflict
	}
	return q.server.checkNileWalletBlockBody(candidate, q.revision)
}

// Keep the same block after verifying its attached body. An omitted body
// keeps the existing header-only contract, not a proof of zero transactions.
func (s *Server) checkNileWalletBlockBody(candidate *core.Block, revision uint64) (*core.Block, *walletBlockFailure) {
	if _, current := s.backendBinding(); current != revision {
		return nil, walletBlockRebound
	}
	txs := candidate.GetTransactions()
	if len(txs) == 0 {
		return candidate, nil
	}
	failure := checkNileWalletBlockTransactions(txs, candidate.GetBlockHeader().GetRawData().GetTxTrieRoot())
	if _, current := s.backendBinding(); current != revision {
		return nil, walletBlockRebound
	}
	if failure != nil {
		code := http.StatusBadGateway
		if failure == errRPCTxRootBytes {
			code = http.StatusServiceUnavailable
		}
		return nil, &walletBlockFailure{httpCode: code, message: failure.message}
	}
	return candidate, nil
}

func checkNileWalletBlockTransactions(txs []*core.Transaction, declared []byte) *rpcIdentityError {
	root, failure := checkedNileTxRoot(txs)
	if failure != nil {
		return failure
	}
	if !bytes.Equal(root, declared) {
		return errRPCBlockTxRoot
	}
	seen := make(nileTxIDs, len(txs))
	for _, tx := range txs {
		if seen.repeated(actuator.TxID(tx)) {
			return errRPCBlockTxDuplicate
		}
	}
	return nil
}

type nileTxIDs map[string]struct{}

// Record membership using the raw transaction ID, not a full-message hash.
func (seen nileTxIDs) repeated(id []byte) bool {
	key := string(id)
	if _, duplicate := seen[key]; duplicate {
		return true
	}
	seen[key] = struct{}{}
	return false
}

func (q walletBlockRead) writeHTTP(w http.ResponseWriter, result *core.Block, failure *walletBlockFailure) {
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	if !q.checked {
		writeProtoJSON(w, result)
		return
	}
	raw, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(result)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "invalid local block encoding")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) handleBlockByNumber(w http.ResponseWriter, r *http.Request) {
	q, failure := s.walletBlockReader()
	if failure != nil {
		q.writeHTTP(w, nil, failure)
		return
	}
	if q.checked {
		target, ok := readNileHTTPBlockTarget(w, r, "num")
		if !ok {
			return
		}
		result, failure := q.byNumber(target.number)
		q.writeHTTP(w, result, failure)
		return
	}
	value := strings.TrimSpace(r.URL.Query().Get("num"))
	if value == "" {
		writeAPIError(w, http.StatusBadRequest, "num is required")
		return
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number < 0 {
		q.writeHTTP(w, nil, walletBlockBadNumber)
		return
	}
	result, failure := q.byNumber(number)
	q.writeHTTP(w, result, failure)
}

func (s *Server) handleBlockByID(w http.ResponseWriter, r *http.Request) {
	q, failure := s.walletBlockReader()
	if failure != nil {
		q.writeHTTP(w, nil, failure)
		return
	}
	if q.checked {
		target, ok := readNileHTTPBlockTarget(w, r, "value")
		if !ok {
			return
		}
		result, failure := q.byID(target.id)
		q.writeHTTP(w, result, failure)
		return
	}
	value := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("value")), "0x"), "0X")
	id, err := hex.DecodeString(value)
	if err != nil || len(id) != block.HashLen {
		q.writeHTTP(w, nil, walletBlockBadID)
		return
	}
	result, failure := q.byID(id)
	q.writeHTTP(w, result, failure)
}

type walletTransactionFailure struct {
	httpCode int
	message  string
}

var (
	walletTxBadConfig   = &walletTransactionFailure{http.StatusServiceUnavailable, "invalid chain identity configuration"}
	walletTxNoReader    = &walletTransactionFailure{http.StatusServiceUnavailable, "transaction lookup is not available"}
	walletTxBadID       = &walletTransactionFailure{http.StatusBadRequest, "transaction id must be 32 bytes"}
	walletTxNotFound    = &walletTransactionFailure{http.StatusNotFound, "transaction not found"}
	walletTxReadFailed  = &walletTransactionFailure{http.StatusInternalServerError, errRPCTxRead.message}
	walletTxConflict    = &walletTransactionFailure{http.StatusBadGateway, errRPCTxConflict.message}
	walletTxRebound     = &walletTransactionFailure{http.StatusServiceUnavailable, errRPCTxRebound.message}
	walletTxUnavailable = &walletTransactionFailure{http.StatusServiceUnavailable, errRPCTxUnavailable.message}
)

type walletTransactionRead struct {
	server   *Server
	reader   transactionReader
	revision uint64
	checked  bool
}

func (s *Server) walletTransactionReader() (walletTransactionRead, *walletTransactionFailure) {
	var checked bool
	if s.cfg != nil {
		identity, err := s.cfg.NetworkIdentity()
		if err != nil {
			return walletTransactionRead{}, walletTxBadConfig
		}
		checked = identity != nil
	}
	b, revision := s.backendBinding()
	reader, ok := b.(transactionReader)
	if !ok && !checked {
		return walletTransactionRead{}, walletTxNoReader
	}
	return walletTransactionRead{server: s, reader: reader, revision: revision, checked: checked}, nil
}

func (q walletTransactionRead) get(id []byte) (*core.Transaction, *walletTransactionFailure) {
	if len(id) != block.HashLen {
		return nil, walletTxBadID
	}
	if q.reader == nil {
		return nil, walletTxNoReader
	}
	lookup := id
	if q.checked {
		lookup = bytes.Clone(id)
	}
	tx, containing, err := q.reader.TransactionByID(lookup)
	if !q.checked {
		if err != nil {
			return nil, walletTxNotFound
		}
		return tx, nil
	}
	if _, current := q.server.backendBinding(); current != q.revision {
		return nil, walletTxRebound
	}
	if err != nil {
		// Opaque Manager "not retained" errors cannot prove local absence.
		if walletAccountIsAbsent(err) {
			if tx != nil || containing != nil {
				return nil, walletTxConflict
			}
			return nil, walletTxNotFound
		}
		if errors.Is(err, db.ErrClosed) {
			return nil, walletTxUnavailable
		}
		return nil, walletTxReadFailed
	}
	_, failure := q.server.checkNileTransactionLookup(tx, containing, id)
	if _, current := q.server.backendBinding(); current != q.revision {
		return nil, walletTxRebound
	}
	if failure != nil {
		code := http.StatusBadGateway
		if failure == errRPCTxUnavailable || failure == errRPCTxRootBytes {
			code = http.StatusServiceUnavailable
		}
		return nil, &walletTransactionFailure{code, failure.message}
	}
	return tx, nil
}

func (s *Server) handleTransactionByID(w http.ResponseWriter, r *http.Request) {
	q, failure := s.walletTransactionReader()
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	var id []byte
	if q.checked {
		var ok bool
		id, ok = readNileHTTPTransactionID(w, r)
		if !ok {
			return
		}
	} else {
		var err error
		id, err = parseBytesParam(r, block.HashLen)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	tx, failure := q.get(id)
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	if !q.checked {
		writeProtoJSON(w, tx)
		return
	}
	raw, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(tx)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "invalid local transaction encoding")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

type walletReceiptFailure struct {
	httpCode int
	message  string
}

var (
	walletReceiptBadConfig   = &walletReceiptFailure{http.StatusServiceUnavailable, "invalid chain identity configuration"}
	walletReceiptUnavailable = &walletReceiptFailure{http.StatusServiceUnavailable, "transaction lookup is not available"}
	walletReceiptBadID       = &walletReceiptFailure{http.StatusBadRequest, "transaction id must be 32 bytes"}
	walletReceiptNotFound    = &walletReceiptFailure{http.StatusNotFound, "transaction info not found"}
	walletReceiptConflict    = &walletReceiptFailure{http.StatusBadGateway, "conflicting local receipt read result"}
	walletReceiptReadFailed  = &walletReceiptFailure{http.StatusInternalServerError, "could not read selected local receipt"}
)

type walletReceiptRead struct {
	server   *Server
	reader   transactionReader
	revision uint64
	checked  bool
}

func (s *Server) walletReceiptReader() (walletReceiptRead, *walletReceiptFailure) {
	var checked bool
	if s.cfg != nil {
		identity, err := s.cfg.NetworkIdentity()
		if err != nil {
			return walletReceiptRead{}, walletReceiptBadConfig
		}
		checked = identity != nil
	}
	b, revision := s.backendBinding()
	reader, ok := b.(transactionReader)
	if !ok && !checked {
		return walletReceiptRead{}, walletReceiptUnavailable
	}
	return walletReceiptRead{server: s, reader: reader, revision: revision, checked: checked}, nil
}

func (q walletReceiptRead) get(id []byte) (*core.TransactionInfo, *walletReceiptFailure) {
	if len(id) != block.HashLen {
		return nil, walletReceiptBadID
	}
	if q.reader == nil {
		return nil, walletReceiptUnavailable
	}
	if !q.checked {
		info, err := q.reader.TransactionInfoByID(id)
		if err != nil {
			return nil, walletReceiptNotFound
		}
		return info, nil
	}
	snapshot, err := readNileReceiptSnapshot(q.reader, id)
	info := snapshot.info
	if _, current := q.server.backendBinding(); current != q.revision {
		return nil, &walletReceiptFailure{http.StatusServiceUnavailable, errRPCReceiptRebound.message}
	}
	if err != nil {
		// Use the same definite-absence contract as the native account read.
		// Manager's opaque "not retained" error is not this sentinel.
		if walletAccountIsAbsent(err) {
			if info != nil || snapshot.header != nil {
				return nil, walletReceiptConflict
			}
			return nil, walletReceiptNotFound
		}
		if errors.Is(err, db.ErrClosed) {
			return nil, &walletReceiptFailure{http.StatusServiceUnavailable, errRPCReceiptUnavailable.message}
		}
		return nil, walletReceiptReadFailed
	}
	if _, failure := checkNileTransactionReceipt(info, id); failure != nil {
		code := http.StatusBadGateway
		switch failure {
		case errRPCReceiptUnavailable, errRPCReceiptNoOutcome, errRPCReceiptNoLocation:
			code = http.StatusServiceUnavailable
		}
		return nil, &walletReceiptFailure{code, failure.message}
	}
	if failure := snapshot.checkHeader(q.server.expectedGenesisID()); failure != nil {
		code := http.StatusBadGateway
		if failure == errRPCReceiptNoLocation {
			code = http.StatusServiceUnavailable
		}
		return nil, &walletReceiptFailure{code, failure.Error()}
	}
	return info, nil
}

func (s *Server) handleTransactionInfoByID(w http.ResponseWriter, r *http.Request) {
	q, failure := s.walletReceiptReader()
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	var id []byte
	if q.checked {
		var ok bool
		id, ok = readNileHTTPTransactionID(w, r)
		if !ok {
			return
		}
	} else {
		var err error
		id, err = parseBytesParam(r, block.HashLen)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	info, failure := q.get(id)
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	if !q.checked {
		writeProtoJSON(w, info)
		return
	}
	raw, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(info)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "invalid local receipt encoding")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

type walletAccountFailure struct {
	httpCode int
	message  string
}

var (
	walletAccountBadConfig   = &walletAccountFailure{http.StatusServiceUnavailable, "invalid chain identity configuration"}
	walletAccountBadAddress  = &walletAccountFailure{http.StatusBadRequest, "invalid account address"}
	walletAccountNoBackend   = &walletAccountFailure{http.StatusServiceUnavailable, "node state is not ready"}
	walletAccountUnavailable = &walletAccountFailure{http.StatusServiceUnavailable, "selected local account state is unavailable"}
	walletAccountRebound     = &walletAccountFailure{http.StatusServiceUnavailable, "node state source changed during account lookup"}
	walletAccountNotFound    = &walletAccountFailure{http.StatusNotFound, "account not found"}
	walletAccountReadFailed  = &walletAccountFailure{http.StatusInternalServerError, "could not read selected local account"}
	walletAccountConflict    = &walletAccountFailure{http.StatusBadGateway, "conflicting local account read result"}
	walletAccountWrongAddr   = &walletAccountFailure{http.StatusBadGateway, "local account does not match requested address"}
	walletAccountBadBalance  = &walletAccountFailure{http.StatusBadGateway, "invalid local account balance"}
)

type walletAccountRead struct {
	server   *Server
	backend  Backend
	revision uint64
	checked  bool
}

func (s *Server) walletAccountReader() (walletAccountRead, *walletAccountFailure) {
	var checked bool
	if s.cfg != nil {
		identity, err := s.cfg.NetworkIdentity()
		if err != nil {
			return walletAccountRead{}, walletAccountBadConfig
		}
		checked = identity != nil
	}
	b, revision := s.backendBinding()
	if b == nil && !checked {
		return walletAccountRead{}, walletAccountNoBackend
	}
	return walletAccountRead{server: s, backend: b, revision: revision, checked: checked}, nil
}

func walletAccountIsAbsent(err error) bool {
	// A single "not found" cause in a joined read failure does not prove absence.
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		for _, cause := range causes {
			if !walletAccountIsAbsent(cause) {
				return false
			}
		}
		return len(causes) != 0
	}
	if cause := errors.Unwrap(err); cause != nil {
		return walletAccountIsAbsent(cause)
	}
	return errors.Is(err, db.ErrNotFound)
}

func (q walletAccountRead) get(addr []byte) (*core.Account, *walletAccountFailure) {
	if q.checked {
		if _, err := address.FromBytes(addr); err != nil {
			return nil, walletAccountBadAddress
		}
	}
	if q.backend == nil {
		return nil, walletAccountNoBackend
	}
	if !q.checked {
		a, err := q.backend.Account(addr)
		if err != nil {
			return nil, walletAccountNotFound
		}
		return a, nil
	}
	a, err, viewErr := q.server.readNileAccount(q.backend, q.revision, addr)
	switch viewErr {
	case nil:
	case errRPCBalanceRebound:
		return nil, walletAccountRebound
	case errRPCBalanceUnavailable:
		return nil, walletAccountUnavailable
	case errRPCBalanceRead:
		return nil, walletAccountReadFailed
	default:
		return nil, walletAccountConflict
	}
	// A successful read or a negative lookup is only about the bound source.
	if _, current := q.server.backendBinding(); current != q.revision {
		return nil, walletAccountRebound
	}
	if err != nil {
		if walletAccountIsAbsent(err) {
			if a != nil {
				return nil, walletAccountConflict
			}
			return nil, walletAccountNotFound
		}
		if errors.Is(err, db.ErrClosed) {
			return nil, walletAccountUnavailable
		}
		return nil, walletAccountReadFailed
	}
	if failure := checkNileAccount(a, addr); failure != nil {
		return nil, failure
	}
	return a, nil
}

func checkNileAccount(a *core.Account, addr []byte) *walletAccountFailure {
	if a == nil {
		return walletAccountUnavailable
	}
	if !bytes.Equal(a.GetAddress(), addr) {
		return walletAccountWrongAddr
	}
	if a.GetBalance() < 0 {
		return walletAccountBadBalance
	}
	return nil
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	q, failure := s.walletAccountReader()
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	var addr []byte
	if q.checked {
		var invalid *walletAccountFailure
		addr, invalid = parseNileHTTPAccountTarget(r)
		if invalid != nil {
			if invalid.httpCode == http.StatusMethodNotAllowed {
				w.Header().Set("Allow", "GET, POST")
			}
			writeAPIError(w, invalid.httpCode, invalid.message)
			return
		}
	} else {
		var err error
		addr, err = parseAddress(r.URL.Query().Get("address"))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	a, failure := q.get(addr)
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	if !q.checked {
		writeProtoJSON(w, a)
		return
	}
	raw, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(a)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "invalid local account encoding")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) handleNodeInfo(w http.ResponseWriter, _ *http.Request) {
	b, revision := s.backendBinding()
	snapshot, checked, err := s.readNileNowSnapshot(b, revision)
	if failure := walletNowHeadFailure(err); failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	result := map[string]any{"p2pVersion": s.cfg.Net.P2PVersion, "p2pPort": s.cfg.Net.P2PPort}
	if checked {
		result["headBlockNum"] = snapshot.head.GetBlockHeader().GetRawData().GetNumber()
		result["headBlockId"] = hex.EncodeToString(snapshot.id)
	} else if b != nil {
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

var errRPCNileReadOnly = &rpcIdentityError{-32017, "Nile is read-only; transaction submission is disabled"}

// Only a valid, unbound legacy configuration may reach the existing
// submission path. This decision never depends on a backend being attached.
func (s *Server) transactionSubmissionError() *rpcIdentityError {
	if s == nil {
		return errRPCIdentityConfig
	}
	identity, err := s.rpcNetworkIdentity()
	if err != nil {
		return errRPCIdentityConfig
	}
	if identity != nil {
		return errRPCNileReadOnly
	}
	return nil
}

func (s *Server) handleBroadcastTransaction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "broadcasttransaction requires POST")
		return
	}
	if failure := s.transactionSubmissionError(); failure != nil {
		code := http.StatusServiceUnavailable
		if failure == errRPCNileReadOnly {
			code = http.StatusForbidden
		}
		writeAPIError(w, code, failure.message)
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

type rpcIdentityError struct {
	code    int
	message string
}

func (e *rpcIdentityError) Error() string { return e.message }

var (
	errRPCIdentityConfig   = &rpcIdentityError{-32003, "invalid chain identity configuration"}
	errRPCIdentityNotReady = &rpcIdentityError{-32001, "node state is not ready for chain identity"}
	errRPCIdentityMismatch = &rpcIdentityError{-32002, "local block does not match the Nile genesis identity"}
	errRPCIdentityLookup   = &rpcIdentityError{-32603, "could not read local genesis"}
	errRPCIdentityRebound  = &rpcIdentityError{-32001, "node state source changed; retry"}
	errRPCBlockUnavailable = &rpcIdentityError{-32001, "selected local block is unavailable"}
	errRPCBlockMismatch    = &rpcIdentityError{-32004, "local block does not match requested height or hash"}
	errRPCBlockHeader      = &rpcIdentityError{-32005, "invalid local block header"}
	errRPCBlockLookup      = &rpcIdentityError{-32603, "could not read selected local block"}

	errRPCBlockHeadConflict = &rpcIdentityError{-32004, "selected local block conflicts with the observed Nile head"}
	errRPCBlockHeadParent   = &rpcIdentityError{-32001, "observed local head parent reference is unavailable"}
)

func (s *Server) rpcNetworkIdentity() (*config.Identity, error) {
	if s.cfg == nil {
		return nil, errRPCIdentityConfig
	}
	id, err := s.cfg.NetworkIdentity()
	if err != nil {
		return nil, errRPCIdentityConfig
	}
	return id, nil
}

func verifyZeroForGenesis(h *core.BlockHeaderRaw, genesisID string) error {
	if h == nil {
		return errRPCIdentityNotReady
	}
	if h.GetNumber() != 0 {
		return errRPCIdentityMismatch
	}
	id, err := block.IDFromHeaderRaw(h)
	if err != nil {
		return errRPCIdentityLookup
	}
	if hex.EncodeToString(id) != genesisID {
		return errRPCIdentityMismatch
	}
	return nil
}

func (s *Server) verifyZero(h *core.BlockHeaderRaw) error {
	return verifyZeroForGenesis(h, s.expectedGenesisID())
}

// nileRPCGenesis is only for a validated, explicitly bound network profile.
// Never borrow the head or a configured capsule as proof of the local
// canonical height-zero lookup, or cache a proof across backend changes.
func (s *Server) nileRPCGenesis(b Backend, revision uint64) (*core.Block, error) {
	return s.readNileRPCGenesis(b, revision, s.checkBlockZero, s.checkIdentityHead)
}

func (s *Server) checkIdentityHead(raw *core.BlockHeaderRaw) error {
	id, err := checkedNileHeaderID(raw)
	if err != nil {
		return err
	}
	return s.checkHeaderAnchor(raw, id)
}

func (s *Server) checkBlockZero(raw *core.BlockHeaderRaw) error {
	if raw == nil {
		return errRPCIdentityNotReady
	}
	if raw.GetNumber() != 0 {
		return errRPCIdentityMismatch
	}
	return s.checkIdentityHead(raw)
}

// A by-hash genesis lookup already observes the head again before reading
// canonical zero. Preserve the old zero check and reject a visible height-one
// anchor conflict, without treating a higher head as ancestry evidence.
func (s *Server) checkHashGenesisHead(raw *core.BlockHeaderRaw) error {
	if raw.GetNumber() <= 0 {
		return s.checkBlockZero(raw)
	}
	if raw.GetNumber() == 1 {
		return s.checkIdentityHead(raw)
	}
	return nil
}

func (s *Server) readNileRPCGenesis(b Backend, revision uint64, checkZero, checkHead func(*core.BlockHeaderRaw) error) (*core.Block, error) {
	reader, ok := b.(blockNumberReader)
	if !ok {
		return nil, errRPCIdentityNotReady
	}
	atBoundSource := func() bool {
		_, current := s.backendBinding()
		return current == revision
	}
	if checkHead != nil && !atBoundSource() {
		return nil, errRPCIdentityRebound
	}
	head := b.HeadBlock().GetBlockHeader().GetRawData()
	if checkHead != nil && !atBoundSource() {
		return nil, errRPCIdentityRebound
	}
	if head == nil {
		return nil, errRPCIdentityNotReady
	}
	if checkHead != nil {
		if err := checkHead(head); err != nil {
			return nil, err
		}
		if !atBoundSource() {
			return nil, errRPCIdentityRebound
		}
	} else if head.GetNumber() <= 0 {
		if err := checkZero(head); err != nil {
			return nil, err
		}
	}
	zero, err := reader.BlockByNumber(0)
	if checkHead != nil && !atBoundSource() {
		return nil, errRPCIdentityRebound
	}
	if err != nil {
		return nil, errRPCIdentityLookup
	}
	if err := checkZero(zero.GetBlockHeader().GetRawData()); err != nil {
		return nil, err
	}
	if !atBoundSource() {
		return nil, errRPCIdentityRebound
	}
	return zero, nil
}

func (s *Server) hasRPCProfile() bool { return s.cfg != nil && s.cfg.Network != "" }

func (s *Server) rpcUnboundBlockView(candidate *core.Block) (any, error) {
	raw := candidate.GetBlockHeader().GetRawData()
	if raw.GetNumber() == 0 {
		// Retain the G44 rejection of a half-bound profile at height zero.
		if _, err := s.rpcNetworkIdentity(); err != nil {
			return nil, err
		}
	}
	return rpcBlock(candidate), nil
}

type nileHeightConstraint struct {
	id             []byte
	headTime       int64
	requireEarlier bool
}

// Save only what a numeric lookup can compare before asking the backend for
// another block: it may reuse the head's decoded fields for the next result.
func (s *Server) captureHeightConstraint(raw *core.BlockHeaderRaw, number int64) (nileHeightConstraint, error) {
	if raw.GetNumber() < number {
		return nileHeightConstraint{}, nil
	}
	if raw.GetNumber()-number > 1 {
		// A more distant head constrains time, not the target ID or ancestry.
		return nileHeightConstraint{headTime: raw.GetTimestamp(), requireEarlier: true}, nil
	}
	id, err := checkedNileHeaderID(raw)
	if err != nil {
		return nileHeightConstraint{}, err
	}
	if err := s.checkHeaderAnchor(raw, id); err != nil {
		return nileHeightConstraint{}, err
	}
	if raw.GetNumber() == number {
		return nileHeightConstraint{id: id}, nil
	}
	parent := raw.GetParentHash()
	switch len(parent) {
	case 0:
		return nileHeightConstraint{}, errRPCBlockHeadParent
	case block.HashLen:
		return nileHeightConstraint{id: bytes.Clone(parent), headTime: raw.GetTimestamp(), requireEarlier: true}, nil
	default:
		return nileHeightConstraint{}, errRPCBlockHeader
	}
}

func (c nileHeightConstraint) check(id []byte, timestamp int64) error {
	if (c.id != nil && !bytes.Equal(c.id, id)) || (c.requireEarlier && timestamp >= c.headTime) {
		return errRPCBlockHeadConflict
	}
	return nil
}

func (s *Server) nileRPCBlock(b Backend, revision uint64, number int64, wantID []byte, full bool) (any, error) {
	return s.withNileRPCBlock(b, revision, number, wantID, func(candidate *core.Block, id string) (any, error) {
		return nileRPCBlockView(candidate, id, full)
	})
}

// withNileRPCBlock never substitutes the current head for an explicit selector.
// The backend owns chain selection. Numeric requests check same-height or
// direct-parent IDs and the time order below the observed head, not wider ancestry.
// project must detach its result before the independent identity read.
func (s *Server) withNileRPCBlock(b Backend, revision uint64, number int64, wantID []byte, project func(*core.Block, string) (any, error)) (any, error) {
	identity, idErr := s.rpcNetworkIdentity()
	if idErr != nil {
		return nil, idErr
	}
	genesisID := config.NileGenesisID
	if identity != nil && identity.GenesisID != "" {
		genesisID = identity.GenesisID
	}
	if number == 0 && wantID == nil {
		zero, err := s.nileRPCGenesis(b, revision)
		if err != nil {
			return nil, err
		}
		// nileRPCGenesis validated the returned capsule, including its full ID.
		view, viewErr := project(zero, genesisID)
		if _, current := s.backendBinding(); current != revision {
			return nil, errRPCIdentityRebound
		}
		return view, viewErr
	}
	reader, ok := b.(blockBackend)
	if !ok {
		return nil, errRPCBlockUnavailable
	}
	head := b.HeadBlock()
	if wantID != nil {
		if _, current := s.backendBinding(); current != revision {
			return nil, errRPCIdentityRebound
		}
	}
	headRaw := head.GetBlockHeader().GetRawData()
	if headRaw == nil {
		return nil, errRPCBlockUnavailable
	}
	if headRaw.GetNumber() == 0 {
		if err := s.checkBlockZero(headRaw); err != nil {
			return nil, err
		}
	}
	if headRaw.GetNumber() < 0 || headRaw.GetTimestamp() < 0 {
		return nil, errRPCBlockHeader
	}
	if wantID != nil && headRaw.GetNumber() == 1 {
		// Reject a known source conflict before the exact-ID read can
		// reuse the head buffer. This is not a height constraint on the target.
		if err := s.checkIdentityHead(headRaw); err != nil {
			return nil, err
		}
	}
	var constraint nileHeightConstraint
	var headErr error
	if wantID == nil && number > 0 {
		constraint, headErr = s.captureHeightConstraint(headRaw, number)
	}

	var candidate *core.Block
	var err error
	switch {
	case wantID != nil:
		candidate, err = reader.BlockByID(bytes.Clone(wantID))
	case number >= 0:
		candidate, err = reader.BlockByNumber(number)
	default:
		candidate = head
	}
	if err != nil {
		// Backend errors don't distinguish an unretained block from storage failure.
		return nil, errRPCBlockLookup
	}
	raw := candidate.GetBlockHeader().GetRawData()
	id, err := checkedNileHeaderID(raw)
	if err != nil {
		return nil, err
	}
	idHex := hex.EncodeToString(id)
	anchorErr := s.checkHeaderAnchor(raw, id)
	if raw.GetNumber() == 0 && anchorErr != nil {
		return nil, anchorErr
	}
	if (number >= 0 && number != raw.GetNumber()) || (wantID != nil && !bytes.Equal(wantID, id)) {
		return nil, errRPCBlockMismatch
	}
	if anchorErr != nil {
		return nil, anchorErr
	}
	isZero := raw.GetNumber() == 0
	if headErr == nil {
		headErr = constraint.check(id, raw.GetTimestamp())
	}
	// Project only the selected snapshot, before the separate source check.
	// Never pick up transactions from the identity lookup.
	var view any
	var viewErr error
	if headErr == nil {
		view, viewErr = project(candidate, idHex)
	}
	if isZero {
		// A tag or hash that resolves to zero still needs G44's canonical lookup.
		var checkHead func(*core.BlockHeaderRaw) error
		if wantID != nil {
			checkHead = s.checkHashGenesisHead
		}
		if _, err := s.readNileRPCGenesis(b, revision, s.checkBlockZero, checkHead); err != nil {
			return nil, err
		}
	} else {
		// Reject an observed source conflict. An absent zero capsule without
		// a read error is not an ancestry check, nor is it used as block data:
		// a retained nonzero lookup does not require a retained genesis.
		root, err := reader.BlockByNumber(0)
		if err != nil {
			return nil, errRPCIdentityLookup
		}
		if root != nil {
			if err := s.verifyZero(root.GetBlockHeader().GetRawData()); err != nil {
				return nil, err
			}
		}
	}
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	// Keep existing selector, genesis and source failures ahead of this
	// comparison; a conflicting head takes precedence over an absent body.
	if headErr != nil {
		return nil, headErr
	}
	return view, viewErr
}

func (s *Server) handleJSONRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeRPCError(w, nil, -32600, "JSON-RPC requires POST")
		return
	}
	var req rpcRequest
	var valid bool
	if s.cfg != nil && s.cfg.Network == "nile" {
		req, valid = decodeNileRPCEnvelope(r.Body)
	} else {
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
		valid = dec.Decode(&req) == nil
	}
	if !valid || req.Method == "" {
		writeRPCError(w, req.ID, -32600, "invalid JSON-RPC request")
		return
	}
	result, err := s.rpcResult(req.Method, req.Params)
	if err != nil {
		code := -32601
		var identityErr *rpcIdentityError
		if errors.As(err, &identityErr) {
			code = identityErr.code
		} else if strings.HasPrefix(err.Error(), "invalid params:") {
			code = -32602
		}
		writeRPCError(w, req.ID, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "result": result})
}

func (s *Server) rpcResult(method string, params []json.RawMessage) (any, error) {
	b, revision := s.backendBinding()
	switch method {
	case "web3_clientVersion":
		return "go-tron/dev", nil
	case "eth_chainId", "net_version":
		id, err := s.rpcNetworkIdentity()
		if err != nil {
			return nil, err
		}
		if id != nil {
			if _, err := s.nileRPCGenesis(b, revision); err != nil {
				return nil, err
			}
			// For Nile, TRON's net_version uses the same hex value as eth_chainId.
			return id.ChainID, nil
		}
		if method == "net_version" {
			return "728126428", nil
		}
		return "0x2b6653dc", nil // legacy unbound profile
	case "eth_blockNumber":
		if head, checked, err := s.readNileNowHead(b, revision); checked {
			if err != nil {
				return nil, err
			}
			return quantity(head.GetBlockHeader().GetRawData().GetNumber()), nil
		}
		if b == nil || b.HeadBlock() == nil {
			return nil, errors.New("node state is not ready")
		}
		return quantity(b.HeadBlock().GetBlockHeader().GetRawData().GetNumber()), nil
	case "eth_gasPrice":
		identity, err := s.rpcNetworkIdentity()
		if err != nil {
			return nil, err
		}
		if identity == nil {
			return nil, errors.New("method not found: eth_gasPrice")
		}
		if len(params) != 0 {
			return nil, errors.New("invalid params: eth_gasPrice takes no arguments")
		}
		return s.nileRPCEnergyPrice(b, revision, identity)
	case "eth_getCode":
		return s.rpcRuntimeCode(b, revision, params)
	case "eth_call":
		return s.rpcEthCall(b, params)
	case "eth_getLogs":
		return s.rpcEthGetLogs(b, params)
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
		if s.cfg != nil {
			identity, err := s.rpcNetworkIdentity()
			if err != nil {
				return nil, err
			}
			if identity != nil {
				return s.nileRPCBalance(b, revision, addr, params)
			}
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
		return s.rpcBlockByNumber(b, revision, params)
	case "eth_getBlockTransactionCountByNumber", "eth_getBlockTransactionCountByHash":
		return s.rpcBlockTransactionCount(b, revision, method, params)
	case "eth_getTransactionByBlockNumberAndIndex", "eth_getTransactionByBlockHashAndIndex":
		return s.rpcTransactionByBlockIndex(b, revision, method, params)
	case "eth_getBlockByHash":
		strictNile := s.cfg != nil && s.cfg.Network == "nile"
		if len(params) == 0 {
			return nil, errors.New("invalid params: missing block hash")
		}
		var value string
		if err := json.Unmarshal(params[0], &value); err != nil {
			return nil, errors.New("invalid params: block hash must be a string")
		}
		if strictNile {
			// A bare hash or one prefix is allowed; never strip two.
			if strings.HasPrefix(value, "0x") || strings.HasPrefix(value, "0X") {
				value = value[2:]
			}
		} else {
			value = strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
		}
		id, err := hex.DecodeString(value)
		if err != nil || len(id) != block.HashLen {
			return nil, errors.New("invalid params: block hash must be 32-byte hex")
		}
		if s.hasRPCProfile() {
			full, err := nileRPCBlockFull(params, strictNile)
			if err != nil {
				return nil, err
			}
			return s.nileRPCBlock(b, revision, -1, id, full)
		}
		if reader, ok := b.(blockBackend); ok {
			candidate, err := reader.BlockByID(id)
			if err != nil {
				return nil, nil
			}
			return s.rpcUnboundBlockView(candidate)
		}
		return nil, nil
	case "eth_getTransactionByHash", "eth_getTransactionReceipt":
		id, err := rpcTransactionHashParam(params, s.cfg != nil && s.cfg.Network == "nile")
		if err != nil {
			return nil, err
		}
		receipt := method == "eth_getTransactionReceipt"
		if s.cfg != nil {
			identity, err := s.rpcNetworkIdentity()
			if err != nil {
				return nil, err
			}
			if identity != nil {
				if receipt {
					return s.nileRPCTransactionReceipt(b, revision, id)
				}
				return s.nileRPCTransaction(b, revision, id)
			}
		}
		reader, ok := b.(transactionReader)
		if !ok {
			return nil, nil
		}
		if receipt {
			info, err := reader.TransactionInfoByID(id)
			if err != nil {
				return nil, nil
			}
			return rpcTransactionReceipt(info), nil
		}
		tx, containing, err := reader.TransactionByID(id)
		if err != nil {
			return nil, nil
		}
		return rpcTransaction(tx, containing), nil
	case "eth_sendRawTransaction":
		if failure := s.transactionSubmissionError(); failure != nil {
			return nil, failure
		}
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

// Optional local read capability: header, head ID, genesis ID and raw
// ENERGY_FEE are captured together, never from independent backend calls.
type localEnergyPriceReader interface {
	LocalEnergyPriceAtHead() (*core.BlockHeaderRaw, [block.HashLen]byte, [block.HashLen]byte, int64, error)
}

var (
	errRPCEnergyPriceUnavailable = &rpcIdentityError{-32001, "local energy price is unavailable"}
	errRPCEnergyPriceRead        = &rpcIdentityError{-32603, "could not verify local energy price"}
)

func (s *Server) nileRPCEnergyPrice(b Backend, revision uint64, identity *config.Identity) (any, error) {
	reader, ok := b.(localEnergyPriceReader)
	if !ok {
		return nil, errRPCEnergyPriceUnavailable
	}
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	header, headID, genesisID, price, err := reader.LocalEnergyPriceAtHead()
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	if err != nil || price < 0 {
		return nil, errRPCEnergyPriceRead
	}
	if header == nil || genesisID == ([block.HashLen]byte{}) {
		return nil, errRPCEnergyPriceUnavailable
	}
	if hex.EncodeToString(genesisID[:]) != identity.GenesisID {
		return nil, errRPCIdentityMismatch
	}
	id, err := checkedNileHeaderID(header)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(headID[:], id) {
		return nil, errRPCBlockHeader
	}
	if err := checkHeaderAnchor(header, id, identity.GenesisID); err != nil {
		return nil, err
	}
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCIdentityRebound
	}
	return quantity(price), nil
}

var (
	errRPCBalanceUnavailable = &rpcIdentityError{-32001, "selected local account state is unavailable"}
	errRPCBalanceRebound     = &rpcIdentityError{-32001, "node state source changed during balance lookup"}
	errRPCBalanceSelector    = &rpcIdentityError{-32010, "balance state is only available at latest"}
	errRPCBalanceAddress     = &rpcIdentityError{-32011, "local account does not match requested address"}
	errRPCBalanceInvalid     = &rpcIdentityError{-32012, "invalid local account balance"}
	errRPCBalanceRead        = &rpcIdentityError{-32603, "could not read selected local account"}
)

func checkNileBalanceSelector(params []json.RawMessage) error {
	if len(params) == 1 {
		return nil // The existing omitted-selector form means latest.
	}
	if len(params) != 2 {
		return errors.New("invalid params: expected address and optional block selector")
	}
	var tag *string
	if err := json.Unmarshal(params[1], &tag); err != nil || tag == nil {
		return errors.New("invalid params: block selector must be a string")
	}
	switch *tag {
	case "latest":
		return nil
	case "earliest", "pending", "safe", "finalized":
		return errRPCBalanceSelector
	}

	// Distinguish a syntactically valid height from a malformed selector.
	// We do not resolve it or substitute the current balance, even at the tip.
	digits, hexHeight := strings.CutPrefix(*tag, "0x")
	if !hexHeight {
		digits, hexHeight = strings.CutPrefix(*tag, "0X")
	}
	invalid := errors.New("invalid params: invalid block selector")
	if !hexHeight || len(digits) == 0 || (len(digits) > 1 && digits[0] == '0') {
		return invalid
	}
	for i := range len(digits) {
		if d := digits[i]; !(d >= '0' && d <= '9') && !(d >= 'a' && d <= 'f') && !(d >= 'A' && d <= 'F') {
			return invalid
		}
	}
	return errRPCBalanceSelector
}

// Optional, same-view account read. If supported, a missing or failed view
// is not grounds to retry through Account or to trust an absence indication.
type localAccountHeadReader interface {
	LocalAccountAtHead([]byte) (*core.Account, *core.BlockHeaderRaw, [block.HashLen]byte, [block.HashLen]byte, error)
}

func (s *Server) readNileAccount(b Backend, revision uint64, addr []byte) (account *core.Account, readErr, viewErr error) {
	// The original canonical address must survive reuse of the lookup buffer.
	lookup := bytes.Clone(addr)
	reader, ok := b.(localAccountHeadReader)
	if !ok {
		a, err := b.Account(lookup)
		return a, err, nil // Keep the original contract for simple backends.
	}
	if _, current := s.backendBinding(); current != revision {
		return nil, nil, errRPCBalanceRebound
	}
	a, raw, headID, genesisID, err := reader.LocalAccountAtHead(lookup)
	if _, current := s.backendBinding(); current != revision {
		return nil, nil, errRPCBalanceRebound
	}
	if raw == nil && err != nil {
		return nil, nil, errRPCBalanceRead
	}
	if raw == nil || genesisID == ([block.HashLen]byte{}) {
		return nil, nil, errRPCBalanceUnavailable
	}
	if hex.EncodeToString(genesisID[:]) != s.expectedGenesisID() {
		return nil, nil, errRPCIdentityMismatch
	}
	id, failure := checkedNileHeaderID(raw)
	if failure != nil {
		return nil, nil, failure
	}
	if !bytes.Equal(id, headID[:]) {
		return nil, nil, errRPCBlockHeader
	}
	if failure := s.checkHeaderAnchor(raw, id); failure != nil {
		return nil, nil, failure
	}
	// Only now may an account read error be interpreted as an account error,
	// especially ErrNotFound. The caller rechecks the bound source.
	return a, err, nil
}

func (s *Server) nileRPCBalance(b Backend, revision uint64, addr []byte, params []json.RawMessage) (any, error) {
	if err := checkNileBalanceSelector(params); err != nil {
		return nil, err
	}
	if b == nil {
		return nil, errRPCBalanceUnavailable
	}
	a, err, viewErr := s.readNileAccount(b, revision, addr)
	if viewErr != nil {
		return nil, viewErr
	}
	if err != nil {
		return nil, errRPCBalanceRead
	}
	switch checkNileAccount(a, addr) {
	case walletAccountUnavailable:
		return nil, errRPCBalanceUnavailable
	case walletAccountWrongAddr:
		return nil, errRPCBalanceAddress
	case walletAccountBadBalance:
		return nil, errRPCBalanceInvalid
	}
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCBalanceRebound
	}
	return quantity(a.GetBalance()), nil
}

// A negative selector denotes the head; an explicit quantity cannot be negative.
func rpcBlockNumber(params []json.RawMessage, strictNile bool) (int64, error) {
	if len(params) == 0 {
		return -1, nil
	}
	var value string
	if err := json.Unmarshal(params[0], &value); err != nil {
		return 0, errors.New("invalid params: block number must be a string")
	}
	if value == "latest" || value == "pending" {
		return -1, nil
	}
	if strictNile {
		// Like the explicit Nile balance selector, require one prefix and
		// no leading zero. A fixed-base unsigned parse rejects signs and
		// non-hex digits and bounds the height to nonnegative int64.
		digits, prefixed := strings.CutPrefix(value, "0x")
		if !prefixed {
			digits, prefixed = strings.CutPrefix(value, "0X")
		}
		if prefixed && len(digits) != 0 && (len(digits) == 1 || digits[0] != '0') {
			if n, err := strconv.ParseUint(digits, 16, 63); err == nil {
				return int64(n), nil
			}
		}
		return 0, errors.New("invalid params: block number is not a quantity")
	}
	value = strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
	n, err := strconv.ParseInt(value, 16, 64)
	if err != nil || n < 0 {
		return 0, errors.New("invalid params: block number is not a quantity")
	}
	return n, nil
}

func (s *Server) rpcBlockByNumber(b Backend, revision uint64, params []json.RawMessage) (any, error) {
	strictNile := s.cfg != nil && s.cfg.Network == "nile"
	number, paramErr := rpcBlockNumber(params, strictNile)
	if s.hasRPCProfile() {
		if paramErr != nil {
			return nil, paramErr
		}
		full, err := nileRPCBlockFull(params, strictNile)
		if err != nil {
			return nil, err
		}
		return s.nileRPCBlock(b, revision, number, nil, full)
	}
	if paramErr == nil && number == 0 {
		if _, err := s.rpcNetworkIdentity(); err != nil {
			return nil, err
		}
	}
	if b == nil {
		return nil, errors.New("node state is not ready")
	}
	head := b.HeadBlock()
	if head == nil {
		return nil, errors.New("node state is not ready")
	}
	if paramErr != nil {
		return nil, paramErr
	}
	if number < 0 {
		return s.rpcUnboundBlockView(head)
	}
	if reader, ok := b.(blockBackend); ok {
		candidate, err := reader.BlockByNumber(number)
		if err != nil {
			return nil, nil
		}
		return s.rpcUnboundBlockView(candidate)
	}
	return nil, nil
}

func nileRPCBlockFull(params []json.RawMessage, strictNile bool) (bool, error) {
	if len(params) < 2 {
		return false, nil
	}
	var full bool
	switch string(bytes.TrimSpace(params[1])) {
	case "false":
	case "true":
		full = true
	default:
		return false, errors.New("invalid params: full transactions must be a boolean")
	}
	if strictNile && len(params) > 2 {
		return false, errors.New("invalid params: expected at most a block selector and a full transactions flag")
	}
	return full, nil
}

var (
	errRPCBlockTxUnavailable = &rpcIdentityError{-32001, "selected local block transaction body is unavailable"}
	errRPCBlockTxRoot        = &rpcIdentityError{-32015, "invalid or mismatched local block transaction root"}
	errRPCBlockTxDuplicate   = &rpcIdentityError{-32016, "duplicate local block transaction ID"}
)

// The caller has already checked the selected header and derived id from its
// native millisecond encoding. Build either a complete view or no tx objects.
func nileRPCBlockView(candidate *core.Block, id string, full bool) (map[string]any, error) {
	raw := candidate.GetBlockHeader().GetRawData()
	view := rpcBlockFields(raw, id, raw.GetTimestamp()/1000)
	var hashes []string
	var objects []map[string]any
	marshal := proto.MarshalOptions{Deterministic: true}
	err := visitNileRPCBlockBody(candidate, func(index int, tx *core.Transaction, txID []byte) error {
		hash := "0x" + hex.EncodeToString(txID)
		if !full {
			if hashes == nil {
				hashes = make([]string, 0, len(candidate.GetTransactions()))
			}
			hashes = append(hashes, hash)
			return nil
		}
		encoded, err := marshal.Marshal(tx)
		if err != nil {
			return errRPCTxInvalid
		}
		if objects == nil {
			objects = make([]map[string]any, 0, len(candidate.GetTransactions()))
		}
		objects = append(objects, nileRPCTransactionFields(hash, id, raw.GetNumber(), index, encoded))
		return nil
	})
	switch {
	case err == errRPCBlockTxUnavailable && !full:
		// This is a local evidence gap, not a verified empty block.
		view["transactions"] = nil
	case err != nil:
		return nil, err
	case objects != nil:
		view["transactions"] = objects
	case hashes != nil:
		view["transactions"] = hashes
	}
	return view, nil
}

// Validate the complete transaction body even when the projection needs only
// one member. Only the empty root proves that an unpopulated body is empty.
func visitNileRPCBlockBody(candidate *core.Block, visit func(int, *core.Transaction, []byte) error) error {
	txs := candidate.GetTransactions()
	root := candidate.GetBlockHeader().GetRawData().GetTxTrieRoot()
	if len(txs) == 0 {
		switch {
		case bytes.Equal(root, block.ZeroHash()):
			return nil
		case len(root) != 0 && len(root) != block.HashLen:
			return errRPCBlockTxRoot
		default:
			return errRPCBlockTxUnavailable
		}
	}
	computed, failure := checkedNileTxRoot(txs)
	if failure != nil {
		return failure
	}
	if !bytes.Equal(root, computed) {
		return errRPCBlockTxRoot
	}
	seen := make(nileTxIDs, len(txs))
	for index, tx := range txs {
		txID := actuator.TxID(tx)
		if seen.repeated(txID) {
			return errRPCBlockTxDuplicate
		}
		if err := visit(index, tx, txID); err != nil {
			return err
		}
	}
	return nil
}

func rpcBlock(b *core.Block) map[string]any {
	head := b.GetBlockHeader().GetRawData()
	return rpcBlockFields(head, hex.EncodeToString(mustBlockID(b)), head.GetTimestamp())
}

func rpcBlockFields(head *core.BlockHeaderRaw, id string, timestamp int64) map[string]any {
	return map[string]any{
		"number":       quantity(head.GetNumber()),
		"hash":         "0x" + id,
		"parentHash":   "0x" + hex.EncodeToString(head.GetParentHash()),
		"timestamp":    quantity(timestamp),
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

var (
	errRPCTxUnavailable = &rpcIdentityError{-32001, "selected local transaction or block is unavailable"}
	errRPCTxRebound     = &rpcIdentityError{-32001, "node state source changed during transaction lookup"}
	errRPCTxConflict    = &rpcIdentityError{-32013, "local transaction or block conflicts with lookup"}
	errRPCTxInvalid     = &rpcIdentityError{-32014, "invalid local transaction data"}
	errRPCTxRead        = &rpcIdentityError{-32603, "could not read selected local transaction"}
	errRPCTxRootBytes   = &rpcIdentityError{-32001, "original transaction bytes are needed to verify this block root"}
)

// Validate one returned capsule. Neither the lookup nor this check attests to
// finality, ancestry beyond the visible identity checks, or execution outcome.
func (s *Server) nileRPCTransaction(b Backend, revision uint64, wantID []byte) (any, error) {
	reader, ok := b.(transactionReader)
	if !ok {
		return nil, errRPCTxUnavailable
	}
	tx, containing, err := reader.TransactionByID(bytes.Clone(wantID))
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCTxRebound
	}
	if err != nil {
		// Only a definite local absence may produce null. An opaque Manager
		// lookup error also covers unretained history and cannot prove absence.
		if walletAccountIsAbsent(err) {
			if tx != nil || containing != nil {
				return nil, errRPCTxConflict
			}
			return nil, s.checkNileRPCTransactionSource(b, revision, nil)
		}
		if errors.Is(err, db.ErrClosed) {
			return nil, errRPCTxUnavailable
		}
		return nil, errRPCTxRead
	}
	location, failure := s.checkNileTransactionLookup(tx, containing, wantID)
	if failure != nil {
		return nil, failure
	}
	if err := s.checkNileRPCTransactionSource(b, revision, location); err != nil {
		return nil, err
	}
	return nileRPCTransactionFields("0x"+hex.EncodeToString(wantID),
		hex.EncodeToString(location.blockID), location.height, location.index, location.encoded), nil
}

func nileRPCTransactionFields(hash, blockID string, height int64, index int, encoded []byte) map[string]any {
	return map[string]any{
		"hash":             hash,
		"blockHash":        "0x" + blockID,
		"blockNumber":      quantity(height),
		"transactionIndex": quantity(int64(index)),
		"input":            "0x" + hex.EncodeToString(encoded),
	}
}

type nileTransactionLocation struct {
	height      int64
	timestampMS int64
	blockID     []byte
	index       int
	encoded     []byte
}

// Check the transaction and its location against only the returned block.
// Source checks (if any) belong to the calling API.
func (s *Server) checkNileTransactionLookup(tx *core.Transaction, containing *core.Block, wantID []byte) (*nileTransactionLocation, *rpcIdentityError) {
	if tx == nil || containing == nil {
		return nil, errRPCTxUnavailable
	}
	raw := containing.GetBlockHeader().GetRawData()
	blockID, err := checkedNileHeaderID(raw) // Validate and hash the native millisecond header.
	if err != nil {
		return nil, errRPCBlockHeader
	}
	if s.checkHeaderAnchor(raw, blockID) != nil {
		return nil, errRPCIdentityMismatch
	}
	marshal := proto.MarshalOptions{Deterministic: true}
	txBytes, err := marshal.Marshal(tx)
	if err != nil || tx.GetRawData() == nil {
		return nil, errRPCTxInvalid
	}
	if !bytes.Equal(actuator.TxID(tx), wantID) {
		return nil, errRPCTxConflict
	}
	rows := containing.GetTransactions()
	root, failure := checkedNileTxRoot(rows)
	if failure != nil {
		return nil, failure
	}
	if !bytes.Equal(root, raw.GetTxTrieRoot()) {
		return nil, errRPCTxConflict
	}
	index := -1
	seen := make(nileTxIDs, len(rows))
	otherDuplicate := false
	for i, member := range rows {
		memberID := actuator.TxID(member)
		duplicate := seen.repeated(memberID)
		if !bytes.Equal(memberID, wantID) {
			otherDuplicate = otherDuplicate || duplicate
			continue
		}
		// Keep the target-conflict diagnostic even if another pair of
		// duplicate IDs appears earlier in the block.
		if duplicate {
			return nil, errRPCTxConflict
		}
		memberBytes, err := marshal.Marshal(member)
		if err != nil {
			return nil, errRPCTxInvalid
		}
		if !bytes.Equal(memberBytes, txBytes) {
			return nil, errRPCTxConflict
		}
		index = i
	}
	if index < 0 {
		return nil, errRPCTxConflict
	}
	if otherDuplicate {
		return nil, errRPCBlockTxDuplicate
	}
	return &nileTransactionLocation{
		height: raw.GetNumber(), timestampMS: raw.GetTimestamp(), blockID: blockID, index: index, encoded: txBytes,
	}, nil
}

func checkedNileTxRoot(rows []*core.Transaction) ([]byte, *rpcIdentityError) {
	for _, member := range rows {
		if member.GetRawData() == nil {
			return nil, errRPCTxInvalid
		}
		for _, result := range member.GetRet() {
			// CalcTxTrieRoot marshals decoded messages without a stable
			// map order. The reader does not supply the original wire bytes.
			if len(result.GetCancelUnfreezeV2Amount()) > 1 {
				return nil, errRPCTxRootBytes
			}
		}
	}
	if len(rows) == 0 {
		return block.ZeroHash(), nil
	}
	// Marshal can copy malformed unknown bytes without detecting them.
	// Decode each complete transaction once, just as a client would.
	// Hash the same original wire bytes as CalcTxTrieRoot, not the decoded
	// copy: valid unknown fields must still contribute to the commitment.
	leaves := make([][]byte, len(rows))
	var decoded core.Transaction
	for i, member := range rows {
		wire, err := proto.Marshal(member)
		if err != nil || proto.Unmarshal(wire, &decoded) != nil {
			return nil, errRPCTxInvalid
		}
		leaves[i] = crypto.Sha256(wire)
	}
	return merkle.Root(leaves), nil
}

// Do not substitute the tip or search other blocks for the transaction. As
// with the bound block read, reject a contradictory visible genesis, and
// require the canonical zero lookup if the selected block is itself genesis.
// A non-nil location holds detached values validated before the head read.
func (s *Server) checkNileRPCTransactionSource(b Backend, revision uint64, location *nileTransactionLocation) error {
	head := b.HeadBlock().GetBlockHeader().GetRawData()
	if _, current := s.backendBinding(); current != revision {
		return errRPCTxRebound
	}
	if head == nil {
		return errRPCTxUnavailable
	}
	if head.GetNumber() < 0 || head.GetTimestamp() < 0 {
		return errRPCBlockHeader
	}
	if head.GetNumber() == 0 {
		if err := s.verifyZero(head); err != nil {
			return err
		}
	}
	height := int64(-1) // No location on a typed transaction absence.
	if location != nil {
		height = location.height
	}
	if height > head.GetNumber() {
		return errRPCTxConflict
	}
	if height == head.GetNumber() {
		id, err := block.IDFromHeaderRaw(head)
		if err != nil {
			return errRPCBlockHeader
		}
		if !bytes.Equal(id, location.blockID) {
			return errRPCTxConflict
		}
	}
	var adjacentErr error
	// Present heights are nonnegative and already bounded by head, so
	// subtraction is safe even at MaxInt64. Do not infer longer ancestry.
	if location != nil && head.GetNumber()-height == 1 {
		constraint, err := s.captureHeightConstraint(head, height)
		adjacentErr = err
		if adjacentErr == nil {
			adjacentErr = constraint.check(location.blockID, location.timestampMS)
			if adjacentErr == errRPCBlockHeadConflict {
				adjacentErr = errRPCTxConflict
			}
		}
	}
	if reader, ok := b.(blockNumberReader); ok {
		zero, err := reader.BlockByNumber(0)
		if _, current := s.backendBinding(); current != revision {
			return errRPCTxRebound
		}
		if err != nil {
			// A typed missing zero only limits this optional cross-check.
			// Do not use a generic error (or one mixed with a read fault).
			st, typed := err.(interface{ GRPCStatus() *status.Status })
			if zero != nil || (!walletAccountIsAbsent(err) && (!typed || st.GRPCStatus().Code() != codes.NotFound)) {
				return errRPCIdentityLookup
			}
		}
		if zero != nil {
			if err := s.verifyZero(zero.GetBlockHeader().GetRawData()); err != nil {
				return err
			}
			return adjacentErr
		}
	}
	if height == 0 {
		return errRPCIdentityNotReady
	}
	return adjacentErr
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

var (
	errRPCReceiptUnavailable = &rpcIdentityError{-32001, "selected local receipt is unavailable"}
	errRPCReceiptRebound     = &rpcIdentityError{-32001, "node state source changed during receipt lookup"}
	errRPCReceiptWrongID     = &rpcIdentityError{-32006, "local receipt does not match requested transaction"}
	errRPCReceiptNoOutcome   = &rpcIdentityError{-32007, "explicit transaction execution result is unavailable"}
	errRPCReceiptNoLocation  = &rpcIdentityError{-32007, "transaction receipt block location is unavailable"}
	errRPCReceiptUnknown     = &rpcIdentityError{-32008, "transaction receipt outcome is unknown"}
	errRPCReceiptConflict    = &rpcIdentityError{-32009, "transaction and execution outcomes disagree"}
	errRPCReceiptInvalid     = &rpcIdentityError{-32009, "invalid local receipt metadata"}
	errRPCReceiptHeader      = &rpcIdentityError{-32009, "local receipt location disagrees with its containing block header"}
	errRPCReceiptRead        = &rpcIdentityError{-32603, "could not read selected local receipt"}
)

// Optional capability: both values describe one detached lookup, not a
// receipt and a separately read tip. An advertised capability never falls
// back to an info-only read.
type receiptHeaderReader interface {
	TransactionInfoWithHeaderByID([]byte) (*core.TransactionInfo, *core.BlockHeaderRaw, error)
}

type nileReceiptSnapshot struct {
	info       *core.TransactionInfo
	header     *core.BlockHeaderRaw
	withHeader bool
}

func readNileReceiptSnapshot(reader transactionReader, id []byte) (nileReceiptSnapshot, error) {
	// The reader may reuse its input; the selector must remain independent.
	lookup := bytes.Clone(id)
	if r, ok := reader.(receiptHeaderReader); ok {
		info, header, err := r.TransactionInfoWithHeaderByID(lookup)
		return nileReceiptSnapshot{info: info, header: header, withHeader: true}, err
	}
	info, err := reader.TransactionInfoByID(lookup)
	return nileReceiptSnapshot{info: info}, err
}

func (r nileReceiptSnapshot) checkHeader(genesisID string) error {
	if !r.withHeader {
		return nil // Compatible info-only backends cannot attest to the header.
	}
	if r.header == nil {
		return errRPCReceiptNoLocation
	}
	id, err := checkedNileHeaderID(r.header)
	if err != nil {
		return err
	}
	if err := checkHeaderAnchor(r.header, id, genesisID); err != nil {
		return err
	}
	if r.info.GetBlockNumber() != r.header.GetNumber() || r.info.GetBlockTimeStamp() != r.header.GetTimestamp() {
		return errRPCReceiptHeader
	}
	return nil
}

// Manager currently projects the retained transaction's ret into
// TransactionInfo. Only expose evidence of that local outcome, not a complete
// execution receipt, gas/fee statement, or proof of finality.
func (s *Server) nileRPCTransactionReceipt(b Backend, revision uint64, id []byte) (any, error) {
	reader, ok := b.(transactionReader)
	if !ok {
		return nil, errRPCReceiptUnavailable
	}
	snapshot, err := readNileReceiptSnapshot(reader, id)
	if err != nil {
		return nil, errRPCReceiptRead
	}
	info := snapshot.info
	succeeded, failure := checkNileTransactionReceipt(info, id)
	if failure != nil {
		return nil, failure
	}
	if _, current := s.backendBinding(); current != revision {
		return nil, errRPCReceiptRebound
	}
	if err := snapshot.checkHeader(s.expectedGenesisID()); err != nil {
		return nil, err
	}
	outcome := "0x0"
	if succeeded {
		outcome = "0x1"
	}
	return map[string]any{
		"transactionHash": "0x" + hex.EncodeToString(id),
		"blockNumber":     quantity(info.GetBlockNumber()),
		"status":          outcome,
	}, nil
}

// Require the same explicit, coherent local outcome in native and JSON-RPC
// reads. The bool describes execution, not whether the lookup succeeded.
func checkNileTransactionReceipt(info *core.TransactionInfo, id []byte) (bool, *rpcIdentityError) {
	if info == nil {
		return false, errRPCReceiptUnavailable
	}
	if !bytes.Equal(info.GetId(), id) {
		return false, errRPCReceiptWrongID
	}
	rc := info.GetReceipt()
	if rc == nil || rc.GetResult() == core.Transaction_Result_DEFAULT {
		return false, errRPCReceiptNoOutcome
	}
	overall := info.GetResult()
	if overall != core.TransactionInfo_SUCESS && overall != core.TransactionInfo_FAILED {
		return false, errRPCReceiptUnknown
	}
	var succeeded bool
	switch rc.GetResult() {
	case core.Transaction_Result_SUCCESS:
		succeeded = true
	case core.Transaction_Result_REVERT,
		core.Transaction_Result_BAD_JUMP_DESTINATION,
		core.Transaction_Result_OUT_OF_MEMORY,
		core.Transaction_Result_PRECOMPILED_CONTRACT,
		core.Transaction_Result_STACK_TOO_SMALL,
		core.Transaction_Result_STACK_TOO_LARGE,
		core.Transaction_Result_ILLEGAL_OPERATION,
		core.Transaction_Result_STACK_OVERFLOW,
		core.Transaction_Result_OUT_OF_ENERGY,
		core.Transaction_Result_OUT_OF_TIME,
		core.Transaction_Result_JVM_STACK_OVER_FLOW,
		core.Transaction_Result_TRANSFER_FAILED,
		core.Transaction_Result_INVALID_CODE:
		// An explicit failure code, still requiring agreement below.
	default:
		return false, errRPCReceiptUnknown
	}
	// SUCESS is the protobuf zero value. It is a consistency check here,
	// never the evidence for success; only the non-default execution code is.
	if succeeded != (overall == core.TransactionInfo_SUCESS) {
		return false, errRPCReceiptConflict
	}
	height := info.GetBlockNumber()
	if height == 0 {
		// This scalar has no presence bit. Do not report an unproved genesis
		// location (nor infer one from the configured chain).
		return false, errRPCReceiptNoLocation
	}
	if height < 0 || info.GetBlockTimeStamp() < 0 || info.GetFee() < 0 ||
		rc.GetEnergyUsage() < 0 || rc.GetOriginEnergyUsage() < 0 || rc.GetEnergyUsageTotal() < 0 ||
		rc.GetEnergyFee() < 0 || rc.GetEnergyPenaltyTotal() < 0 || rc.GetNetUsage() < 0 || rc.GetNetFee() < 0 {
		return false, errRPCReceiptInvalid
	}
	return succeeded, nil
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

func rawID(id json.RawMessage) json.RawMessage {
	if json.Valid(id) {
		// The ID is opaque to the handler. Do not round integers via float64.
		return id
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
