package api

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/types/known/anypb"
)

func walletRequest(t *testing.T, s *Server, path, body string, code int, fields ...string) {
	t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(w, r)
	if w.Code != code || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	for _, field := range fields {
		if !strings.Contains(w.Body.String(), field) {
			t.Errorf("%s: missing %s in %s", path, field, w.Body.String())
		}
	}
}

type jsonBackend struct {
	*mockBackend
	info    *core.TransactionInfo
	witness *core.Witness
}

func (b *jsonBackend) ListWitnesses() ([]*core.Witness, error) {
	return []*core.Witness{b.witness}, nil
}
func (b *jsonBackend) TransactionInfoByID([]byte) (*core.TransactionInfo, error) { return b.info, nil }

func TestWalletJSON(t *testing.T) {
	s, m, a := testServer(t)
	var to address.Address
	to[0], to[20] = 0x41, 1
	acct := m.acct[string(a.Bytes())]
	acct.Balance = 9007199254740993
	acct.AccountName = []byte("alice")
	acct.AssetIssued_ID = []byte("100")
	acct.AssetV2 = map[string]int64{"200": 3, "100": 2}
	acct.FreeAssetNetUsageV2 = map[string]int64{"100": 6}
	acct.LatestAssetOperationTimeV2 = map[string]int64{"100": 7}
	acct.OwnerPermission = &core.Permission{Operations: []byte{0xab, 0xcd}, Keys: []*core.Key{{Address: to.Bytes(), Weight: 3}}}
	walletRequest(t, s, "/wallet/getaccount?address="+a.Hex(), "", 200,
		`"balance":9007199254740993`, `"address":"`+a.Hex()+`"`, `"operations":"abcd"`, `"address":"`+to.Hex()+`"`,
		`"account_name":"616c696365"`, `"asset_issued_ID":"100"`, `"assetV2":[{"key":"100","value":2},{"key":"200","value":3}]`,
		`"free_asset_net_usageV2":[{"key":"100","value":6}]`, `"latest_asset_operation_timeV2":[{"key":"100","value":7}]`)
	walletRequest(t, s, "/wallet/getaccount?visible=true&int64_as_string=true&address="+a.Base58(), "", 200,
		`"balance":"9007199254740993"`, `"address":"`+a.Base58()+`"`, `"address":"`+to.Base58()+`"`, `"account_name":"alice"`, `"value":"6"`, `"operations":"abcd"`)
	walletRequest(t, s, "/wallet/getaccount", `{"address":"`+a.Base58()+`","visible":true}`, 200, `"address":"`+a.Base58()+`"`)
	p, err := anypb.New(&core.TransferContract{OwnerAddress: a.Bytes(), ToAddress: to.Bytes(), Amount: 77})
	if err != nil {
		t.Fatal(err)
	}
	tx := transferTestTransaction(t)
	tx.RawData.Contract[0].Parameter = p
	tx.RawData.Contract[0].PermissionId = 2
	tx.Signature = [][]byte{{0xab, 0xfe}}
	raw := hex.EncodeToString(marshal53(t, tx.RawData))
	id := hex.EncodeToString(target53(t, tx))
	m.head.Transactions = []*core.Transaction{tx}
	h := m.head.BlockHeader
	h.RawData.WitnessAddress = a.Bytes()
	h.RawData.TxTrieRoot = root53(t, m.head.Transactions)
	h.WitnessSignature = []byte{0xdc, 0xba}
	bid, err := block.ID(m.head)
	if err != nil {
		t.Fatal(err)
	}
	b := &jsonBackend{mockBackend: m, witness: &core.Witness{Address: a.Bytes(), VoteCount: 4, PubKey: []byte{0xab}},
		info: &core.TransactionInfo{Id: target53(t, tx), ContractAddress: a.Bytes(), ContractResult: [][]byte{{0xfe}, {}}, Log: []*core.TransactionInfo_Log{{Address: to.Hash(), Topics: [][]byte{{0xff}}, Data: []byte{0xab}}}}}
	s.SetBackend(b)
	for _, path := range []string{"getnowblock", "getblockbynum?num=7", "getblockbyid?value=" + hex.EncodeToString(bid)} {
		walletRequest(t, s, "/wallet/"+path, "", 200, fmt.Sprintf(`"blockID":"%x"`, bid), fmt.Sprintf(`"txTrieRoot":"%x"`, h.RawData.TxTrieRoot),
			`"parentHash":"00"`, `"witness_signature":"dcba"`, `"witness_address":"`+a.Hex()+`"`, `"txID":"`+id+`"`, `"raw_data_hex":"`+raw+`"`, `"signature":["abfe"]`,
			`"type":"TransferContract"`, `"type_url":"type.googleapis.com/protocol.TransferContract"`, `"Permission_id":2`, `"value":{"amount":77`, `"to_address":"`+to.Hex()+`"`)
	}
	walletRequest(t, s, "/wallet/getblockbynum", `{"num":7,"visible":true}`, 200, `"witness_address":"`+a.Base58()+`"`, `"owner_address":"`+a.Base58()+`"`)
	walletRequest(t, s, "/wallet/gettransactionbyid", `{"value":"`+id+`","visible":true}`, 200, `"txID":"`+id+`"`, `"raw_data_hex":"`+raw+`"`, `"to_address":"`+to.Base58()+`"`)
	walletRequest(t, s, "/wallet/gettransactioninfobyid?value="+id, "", 200, `"id":"`+id+`"`, `"contractResult":["fe",""]`, `"contract_address":"`+a.Hex()+`"`, `"address":"`+to.Hex()[2:]+`"`, `"topics":["ff"]`, `"data":"ab"`)
	walletRequest(t, s, "/wallet/gettransactioninfobyid?visible=true&value="+id, "", 200, `"contract_address":"`+a.Base58()+`"`, `"address":"`+to.Base58()+`"`, `"topics":["ff"]`)
	walletRequest(t, s, "/wallet/getnowblock?visible=true", "{}", 200, `"witness_address":"`+a.Base58()+`"`)
	walletRequest(t, s, "/wallet/listwitnesses", "", 200, `"address":"`+a.Hex()+`"`, `"voteCount":4`, `"pubKey":"ab"`)
	for path, field := range map[string]string{"/wallet/getnowblock": "witness_address", "/wallet/listwitnesses": "address"} {
		want := func(value string) string { return fmt.Sprintf(`"%s":"%s"`, field, value) }
		walletRequest(t, s, path+"?visible=true", "", 200, want(a.Base58()))
		walletRequest(t, s, path, `{"visible":true}`, 200, want(a.Hex()))
		for query, value := range map[string]string{"": a.Base58(), "?visible=false": a.Hex()} {
			r := httptest.NewRequest("POST", path+query, strings.NewReader("visible=true"))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
			w := httptest.NewRecorder()
			s.httpHandler().ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Body.String(), want(value)) {
				t.Errorf("POST %s%s: %d %s", path, query, w.Code, w.Body.String())
			}
		}
	}

	// Use the strict profile's POST parser as well as the legacy transport.
	s.cfg, _ = nile44(t)
	m.head = newTxBlock53(t, []*core.Transaction{tx})
	walletRequest(t, s, "/wallet/gettransactionbyid", `{"value":"`+id+`","visible":true}`, 200, `"to_address":"`+to.Base58()+`"`, `"txID":"`+id+`"`)
}
