package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// The execution root and the expected bytes come from independent sources:
// the replay span / Nile configuration vs. the two captured block-zero IDs.
func chainIDRoot(t *testing.T, network string) (*core.Block, []byte) {
	t.Helper()
	var root *core.Block
	var err error
	var fixture string
	switch network {
	case "mainnet":
		span, e := replay.Load("../../test/differential/testdata/chain.json")
		if e != nil {
			t.Fatal(e)
		}
		root, err = span.Blocks[0].Build()
		fixture = "mainnet_genesis.json"
	case "nile":
		cfg, e := config.Load("../../configs/nile.example.json")
		if e != nil {
			t.Fatal(e)
		}
		root, err = cfg.Genesis.Block()
		fixture = "nile.json"
	default:
		t.Fatal(network)
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../genesis/testdata/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	var capture struct{ BlockID string }
	if err := json.Unmarshal(raw, &capture); err != nil {
		t.Fatal(err)
	}
	want, err := hex.DecodeString(capture.BlockID)
	if err != nil || len(want) != 32 {
		t.Fatalf("invalid independent genesis ID %q", capture.BlockID)
	}
	id, err := block.ID(root)
	if err != nil || block.Number(root) != 0 || !bytes.Equal(id, want) {
		t.Fatalf("root %x != captured ID %x: %v", id, want, err)
	}
	return root, want
}

func chainIDProgram() []byte {
	// CHAINID; PUSH1 0; MSTORE; PUSH1 32; PUSH1 0; RETURN
	return []byte{0x46, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
}

func seedChainIDContract(t *testing.T, m *Manager, code []byte) {
	t.Helper()
	for _, a := range []*core.Account{
		{Address: addrA, Balance: 1_000_000_000},
		{Address: addrC, Type: core.AccountType_Contract},
	} {
		if err := m.State().Accounts.Put(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.State().Contracts.PutCode(addrC, code); err != nil {
		t.Fatal(err)
	}
}

func putChainIDFlags(t *testing.T, m *Manager, istanbul, evm, optimized int64) {
	t.Helper()
	for k, n := range map[string]int64{
		"ALLOW_TVM_ISTANBUL":                       istanbul,
		"ALLOW_TVM_COMPATIBLE_EVM":                 evm,
		"ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID": optimized,
	} {
		if err := m.State().Properties.PutInt64([]byte(k), n); err != nil {
			t.Fatal(err)
		}
	}
}

func chainIDTrigger(t *testing.T, m *Manager, version int32) *core.Block {
	t.Helper()
	p, err := anypb.New(&core.TriggerSmartContract{OwnerAddress: addrA, ContractAddress: addrC})
	if err != nil {
		t.Fatal(err)
	}
	head := m.Head()
	parentMS := head.Block.GetBlockHeader().GetRawData().GetTimestamp()
	tx := &core.Transaction{RawData: &core.TransactionRaw{
		Timestamp: parentMS, Expiration: parentMS + 60_000, FeeLimit: 10_000_000,
		Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TriggerSmartContract, Parameter: p}},
	}}
	b := mkBlock(t, head.Num+1, head.ID, parentMS+3000, tx)
	b.BlockHeader.RawData.Version = version
	return b
}

func chainIDReceipt(t *testing.T, m *Manager, b *core.Block) *actuator.Receipt {
	t.Helper()
	var got []*actuator.Receipt
	m.SetReceiptSink(func(_ int64, rs []*actuator.Receipt) { got = append(got, rs...) })
	defer m.SetReceiptSink(nil)
	if err := m.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || m.Head().Num != block.Number(b) {
		t.Fatalf("receipts=%d head=%d", len(got), m.Head().Num)
	}
	return got[0]
}

func TestManagerChainIDMatrix(t *testing.T) {
	for _, network := range []string{"mainnet", "nile"} {
		root, full := chainIDRoot(t, network)
		short := make([]byte, 32)
		copy(short[28:], full[28:])
		for _, tc := range []struct {
			name                     string
			version                  int32
			istanbul, evm, optimized int64
			want                     []byte
		}{
			{"both-off", 37, 1, 0, 0, full},
			{"compatible", 37, 1, 1, 0, short},
			{"optimized", 37, 1, 0, 1, short},
			{"both-on", 37, 1, 1, 1, short},
			{"inactive-high-version", 37, 0, 1, 1, nil},
			{"active-low-version", 18, 1, 0, 0, full},
		} {
			t.Run(network+"/"+tc.name, func(t *testing.T) {
				m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
				if err := m.Start(root); err != nil {
					t.Fatal(err)
				}
				seedChainIDContract(t, m, chainIDProgram())
				putChainIDFlags(t, m, tc.istanbul, tc.evm, tc.optimized)
				r := chainIDReceipt(t, m, chainIDTrigger(t, m, tc.version))
				t.Logf("chain=%s case=%s version=%d I/E/O=%d/%d/%d result=%s op=%02x got=%x want=%x",
					network, tc.name, tc.version, tc.istanbul, tc.evm, tc.optimized, r.Result, r.FaultOp, r.Return, tc.want)
				if tc.want == nil {
					if !r.Reverted || r.Result != "ILLEGAL_OPERATION" || r.FaultPC != 0 || r.FaultOp != 0x46 || len(r.Return) != 0 {
						t.Fatal("CHAINID must fault before Istanbul")
					}
				} else if r.Reverted || r.Result != "SUCCESS" || !bytes.Equal(r.Return, tc.want) {
					t.Fatal("CHAINID word mismatch")
				}
			})
		}
	}
}
