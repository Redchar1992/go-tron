package differential

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func TestMainnetContractBlockHistoricalInputs(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/contract_block_inputs.json")
	if err != nil {
		t.Fatal(err)
	}
	type identifier struct {
		Number int64
		Hash   string
	}
	var evidence struct {
		RequestedParent identifier
		NativeBalances  map[string]struct {
			Response struct {
				Balance int64
				Block   identifier `json:"block_identifier"`
			}
			TraceHeader replay.BlockFixture
		}
		Deployment struct {
			TxID, RawDataHex, ContractAddress, ReturnSHA256 string
			Number                                          int64
			RuntimeOffset, ReturnBytes                      int
		}
	}
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	if f.ParentHeader == nil || f.PreState == nil || f.ParentHeader.Number != evidence.RequestedParent.Number || f.ParentHeader.BlockID != evidence.RequestedParent.Hash {
		t.Fatal("balance traces were not requested at this target's parent")
	}
	if len(evidence.NativeBalances) != 3 || len(evidence.NativeBalances) != len(f.PreState.Accounts) {
		t.Fatal("expected traces for every selected caller and the callee")
	}
	for addr, acc := range f.PreState.Accounts {
		tr, ok := evidence.NativeBalances[addr]
		if !ok {
			t.Fatalf("no balance trace for %s", addr)
		}
		h, err := tr.TraceHeader.CapturedHeader()
		if err != nil {
			t.Fatal(err)
		}
		id, err := block.IDFromHeaderRaw(h.RawData)
		// getaccountbalance returns the last balance record at or before the requested
		// height, not necessarily a record from that exact block. Do not accept a
		// default/unknown zero as evidence; all records in this capture are positive.
		if err != nil || tr.Response.Block.Number <= 0 || tr.Response.Block.Number > f.ParentHeader.Number || h.RawData.Number != tr.Response.Block.Number ||
			tr.TraceHeader.BlockID != tr.Response.Block.Hash || hex.EncodeToString(id) != tr.Response.Block.Hash || tr.Response.Balance <= 0 || tr.Response.Balance != acc.Balance {
			t.Fatalf("native balance for %s: VM input=%d; trace=%+v", addr, acc.Balance, tr.Response)
		}
	}

	d := evidence.Deployment
	tx, err := (replay.TxFixture{RawDataHex: d.RawDataHex}).BuildTx()
	if err != nil {
		t.Fatal(err)
	}
	id := actuator.TxID(tx)
	if hex.EncodeToString(id) != d.TxID || d.Number <= 0 || d.Number >= f.Block.Number || len(tx.GetRawData().GetContract()) != 1 {
		t.Fatal("invalid historical deployment")
	}
	c := tx.RawData.Contract[0]
	create := new(core.CreateSmartContract)
	if c.GetType() != core.Transaction_Contract_CreateSmartContract {
		t.Fatal("deployment is not CreateSmartContract")
	}
	if err := proto.Unmarshal(c.GetParameter().GetValue(), create); err != nil {
		t.Fatal(err)
	}
	addr := hex.EncodeToString(tvm.CreateContractAddress(create.GetOwnerAddress(), id))
	if addr != d.ContractAddress {
		t.Fatalf("deployment derives %s, want %s", addr, d.ContractAddress)
	}
	code, err := hex.DecodeString(f.PreState.Accounts[addr].Code)
	if err != nil || len(code) == 0 {
		t.Fatalf("missing or invalid callee runtime: %v", err)
	}
	// This 2019 initcode stores its suffix after RETURN;STOP. The constructor
	// returns only the prefix of that suffix; its 256 trailing argument bytes
	// are real stored code and must not be silently dropped from the fixture.
	init := create.GetNewContract().GetBytecode()
	if d.RuntimeOffset < 2 || d.RuntimeOffset > len(init) || !bytes.Equal(init[d.RuntimeOffset-2:d.RuntimeOffset], []byte{0xf3, 0}) ||
		!bytes.Equal(init[d.RuntimeOffset:], code) {
		t.Fatal("runtime differs from the immutable creation transaction")
	}
	if d.ReturnBytes <= 0 || d.ReturnBytes > len(code) || fmt.Sprintf("%x", sha256.Sum256(code[:d.ReturnBytes])) != d.ReturnSHA256 {
		t.Fatal("constructor return prefix differs from historical deployment receipt")
	}
	t.Logf("parent-height native balance traces=%d; deployed runtime=%d bytes; constructor return=%d bytes", len(evidence.NativeBalances), len(code), d.ReturnBytes)
}
