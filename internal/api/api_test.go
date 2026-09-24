package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/genesis"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type mockBackend struct {
	head *core.Block
	acct map[string]*core.Account
}

type mockShadowBackend struct {
	mockBackend
	enabled bool
}

type mockTxBackend struct {
	mockBackend
	id []byte
}

func (m *mockTxBackend) PushTransaction(*core.Transaction) ([]byte, error) {
	return append([]byte(nil), m.id...), nil
}

func (m *mockShadowBackend) ShadowEnabled() bool { return m.enabled }
func (m *mockShadowBackend) ShadowReports() ([]consensus.Difference, uint64) {
	return []consensus.Difference{{BlockNumber: 7, BlockIDMatch: true, ParentMatch: true, TxRootMatch: true}}, 0
}

func (m *mockBackend) HeadBlock() *core.Block { return m.head }
func (m *mockBackend) Account(addr []byte) (*core.Account, error) {
	a, ok := m.acct[string(addr)]
	if !ok {
		return nil, io.EOF
	}
	return a, nil
}
func (m *mockBackend) BlockByNumber(number int64) (*core.Block, error) {
	if m.head.GetBlockHeader().GetRawData().GetNumber() != number {
		return nil, io.EOF
	}
	return m.head, nil
}
func (m *mockBackend) BlockByID(id []byte) (*core.Block, error) {
	want, err := block.ID(m.head)
	if err != nil || !bytes.Equal(want, id) {
		return nil, io.EOF
	}
	return m.head, nil
}
func (m *mockBackend) TransactionByID(id []byte) (*core.Transaction, *core.Block, error) {
	for _, tx := range m.head.GetTransactions() {
		if bytes.Equal(actuator.TxID(tx), id) {
			return proto.Clone(tx).(*core.Transaction), proto.Clone(m.head).(*core.Block), nil
		}
	}
	return nil, nil, io.EOF
}
func (m *mockBackend) TransactionInfoByID(id []byte) (*core.TransactionInfo, error) {
	tx, containing, err := m.TransactionByID(id)
	if err != nil {
		return nil, err
	}
	info := &core.TransactionInfo{Id: append([]byte(nil), id...), BlockNumber: containing.GetBlockHeader().GetRawData().GetNumber()}
	for _, result := range tx.GetRet() {
		if result != nil && result.GetContractRet() != core.Transaction_Result_DEFAULT {
			info.Receipt = &core.ResourceReceipt{Result: result.GetContractRet()}
		}
	}
	return info, nil
}

func testServer(t *testing.T) (*Server, *mockBackend, address.Address) {
	t.Helper()
	g := &genesis.Config{Timestamp: 1234, ParentHash: "00", Number: 7}
	head, err := g.Block()
	if err != nil {
		t.Fatal(err)
	}
	addr, err := address.FromBytes(append([]byte{0x41}, make([]byte, 20)...))
	if err != nil {
		t.Fatal(err)
	}
	b := &mockBackend{head: head, acct: map[string]*core.Account{
		string(addr.Bytes()): {Address: addr.Bytes(), Balance: 12345},
	}}
	cfg := config.Default()
	cfg.HTTP.Enable = false
	cfg.JSONRPC.Enable = false
	s := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetBackend(b)
	return s, b, addr
}

func TestWalletReadHandlers(t *testing.T) {
	s, backend, addr := testServer(t)
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/getnowblock", nil))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"block_header"`)) {
		t.Fatalf("getnowblock status/body = %d/%s", r.Code, r.Body.String())
	}

	r = httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet,
		"/wallet/getaccount?address="+addr.Base58(), nil))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"balance":"12345"`)) {
		t.Fatalf("getaccount status/body = %d/%s", r.Code, r.Body.String())
	}
	r = httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/getblockbynum?num=7", nil))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"number":"7"`)) {
		t.Fatalf("getblockbynum status/body = %d/%s", r.Code, r.Body.String())
	}
	id, err := block.ID(backend.HeadBlock())
	if err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/getblockbyid?value=0x"+hex.EncodeToString(id), nil))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"number":"7"`)) {
		t.Fatalf("getblockbyid status/body = %d/%s", r.Code, r.Body.String())
	}
	tx := transferTestTransaction(t)
	tx.Ret = []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS}}
	backend.head.Transactions = []*core.Transaction{tx}
	txID := actuator.TxID(tx)
	r = httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/gettransactionbyid?value=0x"+hex.EncodeToString(txID), nil))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"raw_data"`)) {
		t.Fatalf("gettransactionbyid status/body = %d/%s", r.Code, r.Body.String())
	}
	body, _ := json.Marshal(map[string]string{"value": hex.EncodeToString(txID)})
	r = httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/wallet/gettransactioninfobyid", bytes.NewReader(body)))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"blockNumber":"7"`)) {
		t.Fatalf("gettransactioninfobyid status/body = %d/%s", r.Code, r.Body.String())
	}
}

func transferTestTransaction(t *testing.T) *core.Transaction {
	t.Helper()
	parameter, err := anypb.New(&core.TransferContract{OwnerAddress: []byte{0x41, 1}, ToAddress: []byte{0x41, 2}, Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, Parameter: parameter,
	}}}}
}

func TestJSONRPCReadHandlers(t *testing.T) {
	s, _, addr := testServer(t)
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "eth_getBalance", "params": []string{"0x" + addr.Hex()[2:]},
	})
	r := httptest.NewRecorder()
	s.jsonRPCHandler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"result":"0x3039"`)) {
		t.Fatalf("eth_getBalance status/body = %d/%s", r.Code, r.Body.String())
	}

	body, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "eth_blockNumber"})
	r = httptest.NewRecorder()
	s.jsonRPCHandler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
	if !bytes.Contains(r.Body.Bytes(), []byte(`"result":"0x7"`)) {
		t.Fatalf("eth_blockNumber body = %s", r.Body.String())
	}
}

func TestShadowStatusHandlerIsOptInAndReadOnly(t *testing.T) {
	s, backend, _ := testServer(t)
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/getshadowstatus", nil))
	if r.Code != http.StatusNotFound {
		t.Fatalf("disabled shadow status = %d/%s, want 404", r.Code, r.Body.String())
	}
	shadow := &mockShadowBackend{mockBackend: *backend, enabled: true}
	s.SetBackend(shadow)
	r = httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/getshadowstatus", nil))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"blockNumber":7`)) {
		t.Fatalf("enabled shadow status = %d/%s", r.Code, r.Body.String())
	}
}

func TestBroadcastTransactionHandlers(t *testing.T) {
	s, backend, _ := testServer(t)
	tx, err := anypb.New(&core.TransferContract{OwnerAddress: []byte{0x41, 1}, ToAddress: []byte{0x41, 2}, Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	transaction := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, Parameter: tx,
	}}}}
	mock := &mockTxBackend{mockBackend: *backend, id: bytes.Repeat([]byte{0xab}, 32)}
	s.SetBackend(mock)
	body, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(transaction)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/wallet/broadcasttransaction", bytes.NewReader(body)))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"result":true`)) || !bytes.Contains(r.Body.Bytes(), []byte(`abab`)) {
		t.Fatalf("broadcast status/body = %d/%s", r.Code, r.Body.String())
	}
	raw, err := proto.Marshal(transaction)
	if err != nil {
		t.Fatal(err)
	}
	rpcBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "eth_sendRawTransaction", "params": []string{"0x" + hex.EncodeToString(raw)},
	})
	r = httptest.NewRecorder()
	s.jsonRPCHandler().ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(rpcBody)))
	if r.Code != http.StatusOK || !bytes.Contains(r.Body.Bytes(), []byte(`"0xabab`)) {
		t.Fatalf("JSON-RPC broadcast status/body = %d/%s", r.Code, r.Body.String())
	}
}

func TestServerBindsAndStopsEphemeralEndpoints(t *testing.T) {
	cfg := config.Default()
	cfg.HTTP.Enable, cfg.HTTP.Port = true, 0
	cfg.JSONRPC.Enable, cfg.JSONRPC.Port = true, 0
	cfg.GRPC.Enable, cfg.GRPC.Port = true, 0
	s := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := s.Start(nil); err != nil {
		t.Fatal(err)
	}
	if s.HTTPAddr() == "" || s.JSONRPCAddr() == "" || s.GRPCAddr() == "" {
		t.Fatalf("missing bound addresses: http=%q json=%q grpc=%q", s.HTTPAddr(), s.JSONRPCAddr(), s.GRPCAddr())
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if s.HTTPAddr() != "" || s.JSONRPCAddr() != "" || s.GRPCAddr() != "" {
		t.Fatal("Stop left an endpoint address")
	}
}

func TestGRPCWalletReadAndBroadcast(t *testing.T) {
	s, backend, addr := testServer(t)
	s.cfg.GRPC.Port = 0
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Stop() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := grpc.DialContext(ctx, s.GRPCAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithBlock())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var now core.Block
	if err := conn.Invoke(ctx, "/protocol.Wallet/GetNowBlock", &apiProto.EmptyMessage{}, &now); err != nil {
		t.Fatal(err)
	}
	if got := now.GetBlockHeader().GetRawData().GetNumber(); got != 7 {
		t.Fatalf("GetNowBlock number = %d, want 7", got)
	}

	var byNum core.Block
	if err := conn.Invoke(ctx, "/protocol.Wallet/GetBlockByNum", &apiProto.NumberMessage{Num: 7}, &byNum); err != nil {
		t.Fatal(err)
	}
	if byNum.GetBlockHeader().GetRawData().GetNumber() != 7 {
		t.Fatal("GetBlockByNum returned the wrong block")
	}

	id, err := block.ID(backend.HeadBlock())
	if err != nil {
		t.Fatal(err)
	}
	var byID core.Block
	if err := conn.Invoke(ctx, "/protocol.WalletSolidity/GetBlockById", &apiProto.BytesMessage{Value: id}, &byID); err != nil {
		t.Fatal(err)
	}
	if byID.GetBlockHeader().GetRawData().GetNumber() != 7 {
		t.Fatal("GetBlockById returned the wrong block")
	}

	var account core.Account
	if err := conn.Invoke(ctx, "/protocol.Wallet/GetAccount", &core.Account{Address: addr.Bytes()}, &account); err != nil {
		t.Fatal(err)
	}
	if account.GetBalance() != 12345 {
		t.Fatalf("GetAccount balance = %d, want 12345", account.GetBalance())
	}
	lookup := transferTestTransaction(t)
	lookup.Ret = []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS}}
	backend.head.Transactions = []*core.Transaction{lookup}
	lookupID := actuator.TxID(lookup)
	var lookedUp core.Transaction
	if err := conn.Invoke(ctx, "/protocol.Wallet/GetTransactionById", &apiProto.BytesMessage{Value: lookupID}, &lookedUp); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actuator.TxID(&lookedUp), lookupID) {
		t.Fatalf("GetTransactionById id = %x, want %x", actuator.TxID(&lookedUp), lookupID)
	}
	var transactionInfo core.TransactionInfo
	if err := conn.Invoke(ctx, "/protocol.WalletSolidity/GetTransactionInfoById", &apiProto.BytesMessage{Value: lookupID}, &transactionInfo); err != nil {
		t.Fatal(err)
	}
	if transactionInfo.GetBlockNumber() != 7 || transactionInfo.GetReceipt().GetResult() != core.Transaction_Result_SUCCESS {
		t.Fatalf("GetTransactionInfoById block=%d result=%s", transactionInfo.GetBlockNumber(), transactionInfo.GetReceipt().GetResult())
	}

	tx, err := anypb.New(&core.TransferContract{OwnerAddress: []byte{0x41, 1}, ToAddress: []byte{0x41, 2}, Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	transaction := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, Parameter: tx,
	}}}}
	mock := &mockTxBackend{mockBackend: *backend, id: bytes.Repeat([]byte{0xab}, 32)}
	s.SetBackend(mock)
	var result apiProto.Return
	if err := conn.Invoke(ctx, "/protocol.Wallet/BroadcastTransaction", transaction, &result); err != nil {
		t.Fatal(err)
	}
	if !result.GetResult() || !bytes.Equal(result.GetMessage(), mock.id) {
		t.Fatalf("BroadcastTransaction result = %s/%x", result.GetCode(), result.GetMessage())
	}
}
