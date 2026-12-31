package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/api"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func TestManagerConstantCallAndFilterLogsViaJSONRPC(t *testing.T) {
	d := db.NewDatabase(db.NewMemKV())
	m := NewManager(d, 0)

	owner := make([]byte, 21)
	owner[0] = 0x41
	owner[20] = 0x11
	witness := make([]byte, 21)
	witness[0] = 0x41
	witness[20] = 0x01

	ownerAddr, _ := address.FromBytes(owner)
	witnessAddr, _ := address.FromBytes(witness)
	genCfg := &genesis.Config{
		Timestamp:  1000,
		ParentHash: hex.EncodeToString(make([]byte, 32)),
		Assets: []genesis.Asset{{
			Name:    "owner",
			Address: ownerAddr.Base58(),
			Balance: 100_000_000_000,
		}},
		Witnesses: []genesis.Witness{{
			Address:   witnessAddr.Base58(),
			VoteCount: 100,
		}},
	}
	if err := m.InitGenesis(genCfg); err != nil {
		t.Fatalf("InitGenesis: %v", err)
	}
	if err := m.state.Properties.PutInt64([]byte("ENERGY_FEE"), 100); err != nil {
		t.Fatalf("put ENERGY_FEE: %v", err)
	}
	if err := m.state.Properties.PutInt64([]byte("NEXT_MAINTENANCE_TIME"), 1<<60); err != nil {
		t.Fatalf("put NEXT_MAINTENANCE_TIME: %v", err)
	}

	// Runtime code:
	//   PUSH1 0x2a, PUSH1 0x00, MSTORE   -> mem[0..31] = 42
	//   PUSH1 0x77, PUSH1 0x20, PUSH1 0x00, LOG1 -> emit LOG1(topic=0x77, data=42)
	//   PUSH1 0x20, PUSH1 0x00, RETURN   -> return 32-byte value 42
	runtimeCode := []byte{
		0x60, 0x2a, 0x60, 0x00, 0x52,
		0x60, 0x77, 0x60, 0x20, 0x60, 0x00, 0xa1,
		0x60, 0x20, 0x60, 0x00, 0xf3,
	}
	initCode := append([]byte{
		0x60, byte(len(runtimeCode)), 0x60, 0x0c, 0x60, 0x00, 0x39,
		0x60, byte(len(runtimeCode)), 0x60, 0x00, 0xf3,
	}, runtimeCode...)

	cscParam, err := anypb.New(&core.CreateSmartContract{
		OwnerAddress: owner,
		NewContract: &core.SmartContract{
			OriginAddress:              owner,
			Bytecode:                   initCode,
			ConsumeUserResourcePercent: 100,
		},
	})
	if err != nil {
		t.Fatalf("anypb create: %v", err)
	}
	createTx := &core.Transaction{
		RawData: &core.TransactionRaw{
			Expiration: 60000,
			FeeLimit:   100_000_000,
			Contract: []*core.Transaction_Contract{{
				Type:      core.Transaction_Contract_CreateSmartContract,
				Parameter: cscParam,
			}},
		},
	}
	contractAddr := tvm.CreateContractAddress(owner, actuator.TxID(createTx))

	genID, _ := block.ID(m.HeadBlock())
	b1 := mkBlock(t, 1, genID, 4000, createTx)
	b1.BlockHeader.RawData.WitnessAddress = witness
	b1.BlockHeader.RawData.Version = 32
	if err := m.PushBlock(b1); err != nil {
		t.Fatalf("PushBlock b1: %v", err)
	}

	tscParam, err := anypb.New(&core.TriggerSmartContract{
		OwnerAddress:    owner,
		ContractAddress: contractAddr,
		Data:            []byte{0xde, 0xad, 0xbe, 0xef},
	})
	if err != nil {
		t.Fatalf("anypb trigger: %v", err)
	}
	triggerTx := &core.Transaction{
		RawData: &core.TransactionRaw{
			Expiration: 60000,
			FeeLimit:   100_000_000,
			Contract: []*core.Transaction_Contract{{
				Type:      core.Transaction_Contract_TriggerSmartContract,
				Parameter: tscParam,
			}},
		},
	}
	b1ID, _ := block.ID(b1)
	b2 := mkBlock(t, 2, b1ID, 7000, triggerTx)
	b2.BlockHeader.RawData.WitnessAddress = witness
	b2.BlockHeader.RawData.Version = 32
	if err := m.PushBlock(b2); err != nil {
		t.Fatalf("PushBlock b2: %v", err)
	}

	code, err := m.state.Contracts.GetCode(contractAddr)
	if err != nil || len(code) == 0 {
		t.Fatalf("deployed code missing at %x: len=%d err=%v", contractAddr, len(code), err)
	}
	t.Logf("contractAddr=%x code=%x", contractAddr, code)
	directOut, directRev, directErr := m.ConstantCall(nil, contractAddr, []byte{0x12}, 0, nil)
	t.Logf("direct ConstantCall out=%x rev=%v err=%v", directOut, directRev, directErr)
	cfg := config.Default()
	srv := api.New(cfg, slog.Default())
	srv.SetBackend(m)

	evmContractHex := "0x" + hex.EncodeToString(contractAddr[1:])
	postRPC := func(method string, params any) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		srv.ServeJSONRPCForTest(rec, req)
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s unmarshal %s: %v", method, rec.Body.String(), err)
		}
		if resp["error"] != nil {
			t.Fatalf("%s returned error: %v", method, resp["error"])
		}
		return resp
	}

	// 1. eth_call with 20-byte EVM address & "data" key returns 32-byte 0x...2a!
	callResp := postRPC("eth_call", []any{
		map[string]any{"to": evmContractHex, "data": "0x12345678"},
		"latest",
	})
	wantRet := "0x" + hex.EncodeToString(append(make([]byte, 31), 0x2a))
	if callResp["result"] != wantRet {
		t.Fatalf("eth_call result=%v want %s", callResp["result"], wantRet)
	}

	// 2. eth_getLogs returns the exact emitted log from block 2!
	topic0 := "0x" + hex.EncodeToString(append(make([]byte, 31), 0x77))
	logsResp := postRPC("eth_getLogs", []any{
		map[string]any{
			"fromBlock": "0x1",
			"toBlock":   "0x2",
			"address":   evmContractHex,
			"topics":    []any{topic0},
		},
	})
	rows, ok := logsResp["result"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("eth_getLogs rows=%#v, want 1 log", logsResp["result"])
	}
	row := rows[0].(map[string]any)
	if row["address"] != evmContractHex || row["blockNumber"] != "0x2" || row["logIndex"] != "0x0" ||
		row["transactionIndex"] != "0x0" || row["data"] != wantRet || row["removed"] != false {
		t.Fatalf("unexpected log row: %#v", row)
	}
	if stored, err := m.state.BlockLogs.Get(2); err != nil || len(stored) != 1 || stored[0].LogIndex != 0 {
		t.Fatalf("unexpected stored block logs: %+v err=%v", stored, err)
	}
	_ = state.StoredLog{}
}

func TestConcurrentConstantCallStakeSessions(t *testing.T) {
	m := newSeededManager(t)
	addr := addr21c(84)
	st := m.state
	if err := st.Properties.PutInt64([]byte("UNFREEZE_DELAY_DAYS"), 14); err != nil {
		t.Fatal(err)
	}
	if err := st.Accounts.Put(&core.Account{Address: addr, Type: core.AccountType_Contract, Balance: 8, UnfrozenV2: []*core.Account_UnFreezeV2{{UnfreezeAmount: 37}}}); err != nil {
		t.Fatal(err)
	}
	// Each simulation must see 37 on the first withdrawal and zero on the next.
	code := []byte{byte(tvm.WITHDRAWEXPIREUNFREEZE), 0x60, 0, 0x52, byte(tvm.WITHDRAWEXPIREUNFREEZE), 0x60, 32, 0x52, 0x60, 64, 0x60, 0, 0xf3}
	if err := st.Contracts.PutCode(addr, code); err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 64)
	want[31] = 37
	depth := m.db.Depth()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 12 {
				out, rev, err := m.ConstantCall(nil, addr, nil, 0, nil)
				if err != nil || rev || !bytes.Equal(out, want) {
					t.Errorf("withdrawals %x reverted=%v err=%v", out, rev, err)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	a, err := st.Accounts.Get(addr)
	if err != nil || a.Balance != 8 || len(a.UnfrozenV2) != 1 || m.db.Depth() != depth {
		t.Fatalf("session leaked: %v err=%v depth=%d", a, err, m.db.Depth())
	}
}
