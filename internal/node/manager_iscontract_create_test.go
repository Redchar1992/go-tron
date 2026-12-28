package node

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func isContractCreateAddr(tx *core.Transaction, suffix []byte) []byte {
	// Known repository derivations: tx ID followed by owner or creation nonce.
	hash := crypto.Keccak256(actuator.TxID(tx), suffix)
	return append([]byte{0x41}, hash[12:]...)
}

func checkISContractCreatedRows(t *testing.T, m *Manager, before []db.KVPair, addr, wantCode []byte) {
	t.Helper()
	meta, err := m.state.Contracts.GetMetadata(addr)
	if err != nil || !bytes.Equal(meta.GetContractAddress(), addr) {
		t.Fatalf("missing or mismatched committed contract record: %v", err)
	}
	code, err := m.state.Contracts.GetCode(addr)
	if err != nil || !bytes.Equal(code, wantCode) {
		t.Fatalf("committed code %x want %x: %v", code, wantCode, err)
	}
	filtered := make([]db.KVPair, 0, len(before))
	added := 0
	for _, row := range isContractRows(t, m) {
		switch string(row.Key) {
		case "m/" + string(addr), "c/" + string(addr):
			added++
		default:
			filtered = append(filtered, row)
		}
	}
	t.Logf("created=%x code=%x contractRowsAdded=%d", addr, code, added)
	if added != 2 || !reflect.DeepEqual(before, filtered) {
		t.Fatal("unexpected constructor write set")
	}
}

func TestManagerIsContractCreate(t *testing.T) {
	t.Run("top", func(t *testing.T) {
		m := isContractManager(t, db.NewMemKV(), []byte{0})
		putMemoTestProperty(t, m.state.Properties, solidity059Proposal, 1)
		putMemoTestProperty(t, m.state.Properties, "ALLOW_TVM_COMPATIBLE_EVM", 0)
		code := []byte{0x30, 0xd4, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3}
		tx := activationContract(t, core.Transaction_Contract_CreateSmartContract, &core.CreateSmartContract{
			OwnerAddress: addrA, NewContract: &core.SmartContract{OriginAddress: addrA,
				ConsumeUserResourcePercent: 100, Bytecode: code},
		})
		parent := m.Head()
		ms := parent.Block.BlockHeader.RawData.Timestamp
		tx.RawData.Timestamp, tx.RawData.Expiration, tx.RawData.FeeLimit = ms, ms+60_000, 10_000_000
		b := mkBlock(t, parent.Num+1, parent.ID, ms+3000, tx)
		b.BlockHeader.RawData.Version = 37
		before := isContractRows(t, m)
		want := priceWord(1)
		// ADDRESS + ISCONTRACT + three pushes + adjusted MSTORE + code deposit.
		blobRun(t, m, b, "SUCCESS", -1, 0, want, 2+20+9+4+32*200)
		checkISContractCreatedRows(t, m, before, isContractCreateAddr(tx, addrA), want)
	})
	t.Run("nested-empty-runtime", func(t *testing.T) {
		// Constructor observes its own provisional record, then returns no code.
		// The parent still observes the successful creation via its returned address.
		code := append(isContractCreatePrefix(), 0xd4, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3)
		m := isContractManager(t, db.NewMemKV(), code)
		putMemoTestProperty(t, m.state.Properties, solidity059Proposal, 1)
		putMemoTestProperty(t, m.state.Properties, "ALLOW_TVM_COMPATIBLE_EVM", 0)
		b := chainIDTrigger(t, m, 37)
		before := isContractRows(t, m)
		// Prefix 19 + CREATE 32000 + constructor 36 + parent query/return 30.
		blobRun(t, m, b, "SUCCESS", -1, 0, priceWord(1), 19+32_000+36+30)
		checkISContractCreatedRows(t, m, before, isContractCreateAddr(b.Transactions[0], make([]byte, 8)), nil)
	})
}

func isContractCreatePrefix() []byte {
	// PUSH8 (ADDRESS; ISCONTRACT; PUSH1 6; JUMPI; INVALID; JUMPDEST; STOP),
	// right-aligned in memory. Only a visible provisional capsule skips INVALID.
	return []byte{0x67, 0x30, 0xd4, 0x60, 6, 0x57, 0xfe, 0x5b, 0,
		0x60, 0, 0x52, 0x60, 8, 0x60, 24, 0x60, 0, 0xf0}
}

func TestManagerIsContractChildRollback(t *testing.T) {
	// The CALL child successfully CREATEs, observes and returns the address
	// and flag via REVERT. The parent sees failure status and re-queries that
	// exact address after rollback. A cached positive or leaked record fails.
	child := append(isContractCreatePrefix(), 0x80, 0x60, 0, 0x52, 0xd4, 0x60, 32, 0x52,
		0x60, 64, 0x60, 0, 0xfd)
	code := priceCall(0xf1)
	code[1] = 64
	code[len(code)-9], code[len(code)-8] = 0x90, 0 // forward 36864
	code = append(code[:len(code)-6], 0x60, 64, 0x52, 0x60, 0, 0x51, 0xd4, 0x60, 96, 0x52,
		0x60, 128, 0x60, 0, 0xf3)
	m := isContractManager(t, db.NewMemKV(), code)
	selfBalanceSeed(t, m, addrB, 500)
	if err := m.state.Contracts.PutCode(addrB, child); err != nil {
		t.Fatal(err)
	}
	putMemoTestProperty(t, m.state.Properties, solidity059Proposal, 1)
	putMemoTestProperty(t, m.state.Properties, "ALLOW_TVM_COMPATIBLE_EVM", 0)
	b := chainIDTrigger(t, m, 37)
	// The outer CALL consumes nonce 1 before the child derives its CREATE address.
	addr := isContractCreateAddr(b.Transactions[0], binary.BigEndian.AppendUint64(nil, 1))
	want := make([]byte, 128)
	copy(want[11:32], addr)
	want[63] = 1
	defer unchangedISContractRows(t, m)()
	// CALL setup 67, child 32055+40 before REVERT, parent 44.
	blobRun(t, m, b, "SUCCESS", -1, 0, want, 67+32_055+40+44)
	if _, err := m.state.Accounts.Get(addr); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("want observed absent account after revert: %v", err)
	}
	t.Logf("reverted contract=%x rowsAbsent=true", addr)
}
