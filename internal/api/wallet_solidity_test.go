package api

import (
	"encoding/hex"
	"log/slog"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type solidHTTPBackend struct {
	*solidBackend95
	anchor    WalletResourceHead
	account   *core.Account
	tx        *SolidTransaction
	onAccount func()
}

func (b *solidHTTPBackend) ReadVerifiedNileSolidAccount([]byte) (*core.Account, WalletResourceHead, error) {
	if b.onAccount != nil {
		b.onAccount()
	}
	return b.account, b.anchor, b.err
}
func (b *solidHTTPBackend) ReadVerifiedNileSolidAccountResource([]byte) (*apiProto.AccountResourceMessage, WalletResourceHead, error) {
	if b.account == nil {
		return nil, b.anchor, b.err
	}
	return &apiProto.AccountResourceMessage{FreeNetLimit: 4900}, b.anchor, b.err
}
func (b *solidHTTPBackend) ReadVerifiedNileSolidChainParameters() (*core.ChainParameters, WalletResourceHead, error) {
	return &core.ChainParameters{ChainParameter: []*core.ChainParameters_ChainParameter{{Key: "getTransactionFee", Value: 17}}}, b.anchor, b.err
}
func (b *solidHTTPBackend) ReadVerifiedNileSolidTransaction([]byte, bool) (*SolidTransaction, WalletResourceHead, error) {
	return b.tx, b.anchor, b.err
}

func TestWalletSolidityHTTP(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	live := &blockV2Backend86{block: rpc44Head(999)}
	s.SetBackend(live)
	solid := childBlock60(t)
	p := proof95(t, solid, solid)
	id := hex.EncodeToString(p.solidID[:])
	tx := target53(t, solid.Transactions[1])
	tid := hex.EncodeToString(tx)
	a, _ := address.FromBytes(nile45Bytes(t, balance49Native))
	const prefix = "/walletsolidity/"
	paths := []string{"getnowblock", "getblockbynum?num=1", "getblockbyid?value=" + id, "getaccount?address=" + a.Hex(), "getaccountresource?address=" + a.Hex(), "getchainparameters", "gettransactionbyid?value=" + tid, "gettransactioninfobyid?value=" + tid}
	for _, path := range paths {
		walletRequest(t, s, prefix+path, "", 503)
	}
	b := &solidHTTPBackend{
		solidBackend95: &solidBackend95{blockV2Backend86: live, proof: p},
		anchor:         WalletResourceHead{Header: p.solid, ID: p.solidID, GenesisID: p.genesis},
		account:        &core.Account{Address: a.Bytes(), Balance: 600},
		tx:             &SolidTransaction{Block: solid, BlockID: p.targetID, Info: &core.TransactionInfo{Id: tx, BlockNumber: 1, BlockTimeStamp: p.solid.Timestamp, Result: core.TransactionInfo_FAILED, Receipt: &core.ResourceReceipt{Result: core.Transaction_Result_REVERT}}},
	}
	s.SetBackend(b)
	for _, path := range paths[:3] {
		walletRequest(t, s, prefix+path, "", 200, `"blockID":"`+id+`"`, `"number":1`, `"txID":"`+tid+`"`)
	}
	walletRequest(t, s, prefix+"getblockbynum", `{"num":2}`, 400)
	wrong := p.solidID
	wrong[31] ^= 1
	walletRequest(t, s, prefix+"getblockbyid?value="+hex.EncodeToString(wrong[:]), "", 502)
	solidReads95(t, b.solidBackend95, -1, 1, 1, 2, 1)
	walletRequest(t, s, prefix+"getaccount", `{"visible":true,"address":"`+a.Base58()+`"}`, 200, `"balance":600`, `"address":"`+a.Base58()+`"`)
	walletRequest(t, s, prefix+paths[4], "", 200, `"freeNetLimit":4900`)
	walletRequest(t, s, prefix+paths[5]+"?int64_as_string=true", "", 200, `"value":"17"`)
	walletRequest(t, s, prefix+paths[6], "", 200, `"txID":"`+tid+`"`)
	walletRequest(t, s, prefix+paths[7], "", 200, `"id":"`+tid+`"`, `"result":"REVERT"`)
	b.tx.Info.BlockNumber++
	walletRequest(t, s, prefix+paths[7], "", 502)
	b.tx.BlockID[31] ^= 1
	walletRequest(t, s, prefix+paths[6], "", 502)
	b.account.Address[20] ^= 1
	walletRequest(t, s, prefix+paths[3], "", 502)
	b.account = nil
	b.tx = nil
	walletRequest(t, s, prefix+paths[3], "", 404)
	walletRequest(t, s, prefix+paths[4], "", 200, "{}")
	for _, path := range paths[6:] {
		walletRequest(t, s, prefix+path, "", 404)
		b.err = ErrSolidTxIndexIncomplete
		walletRequest(t, s, prefix+path, "", 503)
		b.err = nil
	}
	b.anchor.GenesisID[31] ^= 1
	for _, path := range paths[3:] {
		walletRequest(t, s, prefix+path, "", 502)
	}
	b.anchor.GenesisID = p.genesis
	b.onAccount = func() { s.SetBackend(live) }
	walletRequest(t, s, prefix+paths[3], "", 503)
	if len(live.reads) != 0 {
		t.Fatalf("ordinary head used for solid query: %v", live.reads)
	}
}
