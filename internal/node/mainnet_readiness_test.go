package node

import (
	"bytes"
	"context"
	"encoding/hex"
	"log/slog"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func TestMaintenanceProcessesExpiredProposals(t *testing.T) {
	database := db.NewDatabase(db.NewMemKV())
	m := NewManager(database, 0)

	// Seed 27 active witnesses.
	var activeRaw []byte
	wits := make([][]byte, 27)
	for i := 0; i < 27; i++ {
		addr := append([]byte{0x41}, bytes.Repeat([]byte{byte(i + 1)}, 20)...)
		wits[i] = addr
		activeRaw = append(activeRaw, addr...)
		if err := m.state.Witnesses.Put(&core.Witness{Address: addr, VoteCount: int64(1000 - i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Put([]byte(activeScheduleKey), activeRaw); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Properties.PutInt64([]byte("MAINTENANCE_TIME_INTERVAL"), 21_600_000); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Properties.PutInt64([]byte("NEXT_MAINTENANCE_TIME"), 1_000_000); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Properties.PutInt64([]byte("ENERGY_FEE"), 210); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Properties.SaveLatestProposalNum(2); err != nil {
		t.Fatal(err)
	}

	// Proposal 1: 18 active witness approvals (== 27*7/10 = 18) -> MUST BE APPROVED.
	if err := m.state.Proposals.Put(&core.Proposal{
		ProposalId:      1,
		ProposerAddress: wits[0],
		Parameters: map[int64]int64{
			11:  100,             // ENERGY_FEE = 100
			19:  180_000_000_000, // TOTAL_ENERGY_LIMIT & TOTAL_ENERGY_CURRENT_LIMIT
			95:  1,               // ALLOW_TVM_PRAGUE
			96:  1,               // ALLOW_TVM_OSAKA
			102: 1,               // ALLOW_OPTIMIZE_TVM_STORAGE_KEY
		},
		ExpirationTime: 1_000_000,
		Approvals:      wits[:18],
		State:          core.Proposal_PENDING,
	}); err != nil {
		t.Fatal(err)
	}

	// Proposal 2: 17 approvals (< 18) -> MUST BE DISAPPROVED.
	if err := m.state.Proposals.Put(&core.Proposal{
		ProposalId:      2,
		ProposerAddress: wits[1],
		Parameters:      map[int64]int64{11: 999},
		ExpirationTime:  1_000_000,
		Approvals:       wits[:17],
		State:           core.Proposal_PENDING,
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.processProposalsUnsafe(1_000_000); err != nil {
		t.Fatalf("processProposalsUnsafe: %v", err)
	}

	p1, err := m.state.Proposals.Get(1)
	if err != nil || p1.GetState() != core.Proposal_APPROVED {
		t.Fatalf("proposal 1 state = %v, err=%v; want APPROVED", p1.GetState(), err)
	}
	p2, err := m.state.Proposals.Get(2)
	if err != nil || p2.GetState() != core.Proposal_DISAPPROVED {
		t.Fatalf("proposal 2 state = %v, err=%v; want DISAPPROVED", p2.GetState(), err)
	}

	for name, want := range map[string]int64{
		"ENERGY_FEE":                     100,
		"TOTAL_ENERGY_LIMIT":             180_000_000_000,
		"TOTAL_ENERGY_CURRENT_LIMIT":     180_000_000_000,
		"ALLOW_TVM_PRAGUE":               1,
		"ALLOW_TVM_OSAKA":                1,
		"ALLOW_OPTIMIZE_TVM_STORAGE_KEY": 1,
	} {
		got, ok, err := m.state.Properties.GetInt64([]byte(name))
		if err != nil || !ok || got != want {
			t.Fatalf("property %s = %d (ok=%v err=%v), want %d", name, got, ok, err, want)
		}
	}
}

func TestMainnetLiveNodeBootstrapAndPQIsolation(t *testing.T) {
	cfg, err := config.Load("../../configs/mainnet-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Storage.Dir = filepath.Join(t.TempDir(), "mainnet-db")
	cfg.HTTP.Enable = false
	cfg.GRPC.Enable = false
	cfg.JSONRPC.Enable = false

	n := New(cfg, Options{
		Mode:          ModeFullNode,
		P2PDisabled:   true,
		AllowLiveSync: true,
	}, slog.Default())
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start(mainnet): %v", err)
	}
	defer func() { _ = n.Stop() }()

	if !n.manager.nileLedger {
		t.Fatal("mainnet live node must enable real-chain journaled ledger")
	}
	if n.manager.allowNilePQ() {
		t.Fatal("mainnet live node must NEVER enable Nile-only PQ signature channel")
	}
	snap, err := n.manager.NileSyncView().Snapshot()
	if err != nil {
		t.Fatalf("Snapshot(mainnet): %v", err)
	}
	if hex.EncodeToString(snap.GenesisID[:]) != config.MainnetGenesisID {
		t.Fatalf("snapshot genesis = %x, want %s", snap.GenesisID, config.MainnetGenesisID)
	}
	headID, err := block.ID(n.manager.HeadBlock())
	if err != nil || hex.EncodeToString(headID) != config.MainnetGenesisID {
		t.Fatalf("head block ID = %x (err=%v), want %s", headID, err, config.MainnetGenesisID)
	}
}

func TestMainnetTVMCompatibleEVMAndShieldedGates(t *testing.T) {
	// Helper: deploy a contract that STATICCALLs a target precompile address (0x20003 or 0x1000001)
	// and returns two words (call success flag and return-data length).
	buildCaller := func(precompile uint32) []byte {
		var addr20 [20]byte
		addr20[16] = byte(precompile >> 24)
		addr20[17] = byte(precompile >> 16)
		addr20[18] = byte(precompile >> 8)
		addr20[19] = byte(precompile)
		code := []byte{
			0x60, 0x20, // PUSH1 32 (outSize)
			0x60, 0x00, // PUSH1 0 (outOff)
			0x60, 0x00, // PUSH1 0 (inSize)
			0x60, 0x00, // PUSH1 0 (inOff)
			0x73, // PUSH20 addr
		}
		code = append(code, addr20[:]...)
		code = append(code,
			0x62, 0x05, 0x00, 0x00, // PUSH3 327680 (gas)
			0xfa,       // STATICCALL
			0x60, 0x00, // PUSH1 0
			0x52,       // MSTORE
			0x3d,       // RETURNDATASIZE
			0x60, 0x20, // PUSH1 32
			0x52,       // MSTORE
			0x60, 0x40, // PUSH1 64
			0x60, 0x00, // PUSH1 0
			0xf3, // RETURN
		)
		return code
	}

	runCall := func(t *testing.T, compat, shielded int64, target uint32) []byte {
		t.Helper()
		st := state.New(db.NewDatabase(db.NewMemKV()))
		_ = st.Properties.PutInt64([]byte("ENERGY_FEE"), 100)
		_ = st.Properties.PutInt64([]byte("ALLOW_TVM_COMPATIBLE_EVM"), compat)
		_ = st.Properties.PutInt64([]byte("ALLOW_SHIELDED_TRC20_TRANSACTION"), shielded)
		owner := append([]byte{0x41}, bytes.Repeat([]byte{0x55}, 20)...)
		contractAddr := append([]byte{0x41}, bytes.Repeat([]byte{0x66}, 20)...)
		_ = st.Accounts.Put(&core.Account{Address: owner, Balance: 100_000_000_000})
		_ = st.Contracts.PutCode(contractAddr, buildCaller(target))
		_ = st.Contracts.PutMetadata(&core.SmartContract{
			ContractAddress:            contractAddr,
			OriginAddress:              owner,
			ConsumeUserResourcePercent: 100,
		})
		p, _ := anypb.New(&core.TriggerSmartContract{
			OwnerAddress:    owner,
			ContractAddress: contractAddr,
		})
		tx := &core.Transaction{
			RawData: &core.TransactionRaw{
				FeeLimit: 1_000_000_000,
				Contract: []*core.Transaction_Contract{{
					Type:      core.Transaction_Contract_TriggerSmartContract,
					Parameter: p,
				}},
			},
		}
		res, err := actuator.Apply(st, tx, actuator.BlockContext{
			Number:    89_251_417,
			Timestamp: 1_798_429_344_000,
			Version:   tvm.LatestForkVersion,
		})
		if err != nil || len(res.Receipts) != 1 || res.Receipts[0].Reverted {
			t.Fatalf("apply failed: res=%+v err=%v", res, err)
		}
		ret, reverted, err := actuator.ConstantCall(st, actuator.BlockContext{Version: tvm.LatestForkVersion}, owner, contractAddr, nil, 0)
		if err != nil || reverted || !bytes.Equal(ret, res.Receipts[0].Return) {
			t.Fatalf("shielded=%d constant=%x apply=%x reverted=%v err=%v", shielded, ret, res.Receipts[0].Return, reverted, err)
		}
		return ret
	}

	// An empty proof is invalid. The precompile succeeds with a 32-byte
	// false result. Calling an empty account succeeds with no result.
	if ret := runCall(t, 0, 1, 0x1000001); len(ret) != 64 || ret[31] != 1 || ret[63] != 32 {
		t.Fatalf("shielded=1 call 0x1000001 returned %x, want success and 32 bytes", ret)
	}
	// With ALLOW_SHIELDED_TRC20_TRANSACTION == 0, 0x1000001 is an empty EOA (returns 1).
	if ret := runCall(t, 0, 0, 0x1000001); len(ret) != 64 || ret[31] != 1 || ret[63] != 0 {
		t.Fatalf("shielded=0 call 0x1000001 returned %x, want success and empty data", ret)
	}

	// Verify ALLOW_TVM_COMPATIBLE_EVM == 0 disables 0x20003 ethRipemd160 (empty return data -> 0 bytes),
	// whereas ALLOW_TVM_COMPATIBLE_EVM == 1 enables it (returns 32-byte RIPEMD-160 hash).
	buildReturnSizeCaller := func(precompile uint32) []byte {
		var addr20 [20]byte
		addr20[16] = byte(precompile >> 24)
		addr20[17] = byte(precompile >> 16)
		addr20[18] = byte(precompile >> 8)
		addr20[19] = byte(precompile)
		code := []byte{
			0x60, 0x20, 0x60, 0x00, 0x60, 0x00, 0x60, 0x00,
			0x73,
		}
		code = append(code, addr20[:]...)
		code = append(code,
			0x62, 0x05, 0x00, 0x00, // PUSH3 327680
			0xfa,       // STATICCALL
			0x50,       // POP
			0x3d,       // RETURNDATASIZE
			0x60, 0x00, // PUSH1 0
			0x52,       // MSTORE
			0x60, 0x20, // PUSH1 32
			0x60, 0x00, // PUSH1 0
			0xf3, // RETURN
		)
		return code
	}
	runRetSize := func(compat int64) byte {
		st := state.New(db.NewDatabase(db.NewMemKV()))
		_ = st.Properties.PutInt64([]byte("ENERGY_FEE"), 100)
		_ = st.Properties.PutInt64([]byte("ALLOW_TVM_COMPATIBLE_EVM"), compat)
		owner := append([]byte{0x41}, bytes.Repeat([]byte{0x55}, 20)...)
		contractAddr := append([]byte{0x41}, bytes.Repeat([]byte{0x77}, 20)...)
		_ = st.Accounts.Put(&core.Account{Address: owner, Balance: 100_000_000_000})
		_ = st.Contracts.PutCode(contractAddr, buildReturnSizeCaller(0x20003))
		_ = st.Contracts.PutMetadata(&core.SmartContract{
			ContractAddress:            contractAddr,
			OriginAddress:              owner,
			ConsumeUserResourcePercent: 100,
		})
		p, _ := anypb.New(&core.TriggerSmartContract{OwnerAddress: owner, ContractAddress: contractAddr})
		tx := &core.Transaction{RawData: &core.TransactionRaw{
			FeeLimit: 1_000_000_000,
			Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TriggerSmartContract, Parameter: p}},
		}}
		res, err := actuator.Apply(st, tx, actuator.BlockContext{
			Number: 89_251_417, Timestamp: 1_798_429_344_000, Version: tvm.LatestForkVersion,
		})
		if err != nil || len(res.Receipts) != 1 || res.Receipts[0].Reverted {
			t.Fatalf("compat=%d apply failed: res=%+v err=%v", compat, res, err)
		}
		return res.Receipts[0].Return[31]
	}
	if sz := runRetSize(0); sz != 0 {
		t.Fatalf("compat=0 STATICCALL 0x20003 returndatasize = %d, want 0 (disabled on Mainnet)", sz)
	}
	if sz := runRetSize(1); sz != 32 {
		t.Fatalf("compat=1 STATICCALL 0x20003 returndatasize = %d, want 32 (enabled)", sz)
	}
}
