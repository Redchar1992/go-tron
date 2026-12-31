package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type mainnetTestBackend struct {
	zero   *core.Block
	head   *core.Block
	acct   *core.Account
	genID  [block.HashLen]byte
	headID [block.HashLen]byte
}

func (b *mainnetTestBackend) HeadBlock() *core.Block { return b.head }
func (b *mainnetTestBackend) Account(addr []byte) (*core.Account, error) {
	if bytes.Equal(addr, b.acct.GetAddress()) {
		return b.acct, nil
	}
	return nil, db.ErrNotFound
}
func (b *mainnetTestBackend) BlockByNumber(n int64) (*core.Block, error) {
	if n == 0 {
		return b.zero, nil
	}
	if n == b.head.GetBlockHeader().GetRawData().GetNumber() {
		return b.head, nil
	}
	return nil, nil
}
func (b *mainnetTestBackend) BlockByID(id []byte) (*core.Block, error) {
	if bytes.Equal(id, b.genID[:]) {
		return b.zero, nil
	}
	if bytes.Equal(id, b.headID[:]) {
		return b.head, nil
	}
	return nil, nil
}
func (b *mainnetTestBackend) LocalAccountAtHead(addr []byte) (*core.Account, *core.BlockHeaderRaw, [block.HashLen]byte, [block.HashLen]byte, error) {
	if bytes.Equal(addr, b.acct.GetAddress()) {
		return b.acct, b.head.GetBlockHeader().GetRawData(), b.headID, b.genID, nil
	}
	return nil, b.head.GetBlockHeader().GetRawData(), b.headID, b.genID, db.ErrNotFound
}

func TestMainnetAccountAndChainIDEndpoints(t *testing.T) {
	cfg, err := config.Load("../../configs/mainnet-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	zero, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	genBytes, err := block.ID(zero)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(genBytes) != config.MainnetGenesisID {
		t.Fatalf("genesis ID = %x, want %s", genBytes, config.MainnetGenesisID)
	}
	head := &core.Block{
		BlockHeader: &core.BlockHeader{
			RawData: &core.BlockHeaderRaw{
				Number:     1,
				Timestamp:  1_700_000_003_000,
				ParentHash: genBytes,
			},
		},
	}
	headBytes, err := block.ID(head)
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := hex.DecodeString("418cd01ae73456769189106551baa3c86a809ac3ad")
	b := &mainnetTestBackend{
		zero: zero,
		head: head,
		acct: &core.Account{Address: addr, Balance: 440_924_237},
	}
	copy(b.genID[:], genBytes)
	copy(b.headID[:], headBytes)

	s := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetBackend(b)

	// 1. /wallet/getaccount must accept Mainnet genesis ID and return the account.
	req := httptest.NewRequest(http.MethodPost, "/wallet/getaccount", bytes.NewBufferString(`{"address":"418cd01ae73456769189106551baa3c86a809ac3ad"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/wallet/getaccount status=%d body=%s", rec.Code, rec.Body.String())
	}
	var acctResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &acctResp); err != nil {
		t.Fatal(err)
	}
	if got := acctResp["balance"]; got != float64(440924237) {
		t.Fatalf("/wallet/getaccount balance = %v, want 440924237 (body=%s)", got, rec.Body.String())
	}

	// 2. JSON-RPC eth_chainId, eth_getBalance, and eth_getBlockByNumber(0) must succeed for Mainnet.
	rpcCall := func(method string, params string) map[string]any {
		body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
		r := httptest.NewRequest(http.MethodPost, "/jsonrpc", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		s.handleJSONRPC(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s decode: %v body=%s", method, err, w.Body.String())
		}
		return out
	}
	if got := rpcCall("eth_chainId", "[]")["result"]; got != config.MainnetChainID {
		t.Fatalf("eth_chainId = %v, want %s", got, config.MainnetChainID)
	}
	if got := rpcCall("eth_getBalance", `["0x8cd01ae73456769189106551baa3c86a809ac3ad","latest"]`)["result"]; got != "0x1a47f84d" {
		t.Fatalf("eth_getBalance = %v, want 0x1a47f84d", got)
	}
	if got := rpcCall("eth_getBlockByNumber", `["0x0",false]`)["result"].(map[string]any)["hash"]; got != "0x"+config.MainnetGenesisID {
		t.Fatalf("eth_getBlockByNumber(0) hash = %v, want 0x%s", got, config.MainnetGenesisID)
	}
}
