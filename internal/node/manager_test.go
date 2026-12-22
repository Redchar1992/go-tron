package node

import (
	"bytes"
	"encoding/hex"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/genesis"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// addrA/B/C are raw 21-byte (0x41-prefixed) addresses for the synthetic fork test.
var (
	addrA = append([]byte{0x41}, make([]byte, 20)...)
	addrB = append([]byte{0x41, 0xBB}, make([]byte, 19)...)
	addrC = append([]byte{0x41, 0xCC}, make([]byte, 19)...)
)

func transfer(t *testing.T, from, to []byte, amount int64) *core.Transaction {
	t.Helper()
	p, err := anypb.New(&core.TransferContract{OwnerAddress: from, ToAddress: to, Amount: amount})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type: core.Transaction_Contract_TransferContract, Parameter: p,
		}},
	}}
}

func unsupportedProposalCreate(t *testing.T, owner []byte) *core.Transaction {
	t.Helper()
	p, err := anypb.New(&core.ProposalCreateContract{OwnerAddress: owner})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{
		Contract: []*core.Transaction_Contract{{
			Type: core.Transaction_Contract_ProposalCreateContract, Parameter: p,
		}},
	}}
}

// mkBlock builds a block with a correct txTrieRoot in its header (so validateBlock passes).
func mkBlock(t *testing.T, num int64, parent []byte, ts int64, txs ...*core.Transaction) *core.Block {
	t.Helper()
	root, err := block.CalcTxTrieRoot(txs)
	if err != nil {
		t.Fatal(err)
	}
	return &core.Block{
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
			Number: num, ParentHash: parent, Timestamp: ts, TxTrieRoot: root,
		}},
		Transactions: txs,
	}
}

func bal(t *testing.T, m *Manager, addr []byte) int64 {
	t.Helper()
	a, err := m.State().Accounts.Get(addr)
	if err != nil {
		return -1 // absent
	}
	return a.GetBalance()
}

// newManagerWithA seeds genesis with account A funded to 1000 and returns the genesis id.
func newManagerWithA(t *testing.T) (*Manager, []byte) {
	t.Helper()
	// Use a config that loads A directly via a raw-address asset. genesis.Config takes
	// Base58 addresses, so load state through a small custom genesis instead.
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	// These state-transition tests intentionally isolate transfer/fork semantics. Fee
	// accounting has dedicated coverage in manager_fee_test.go and is disabled here so the
	// tiny synthetic 1,000-sun balance is not consumed by account-creation charges.
	m.DisableFeeAccounting()
	// Hand-seed genesis: load A, then seed khaos with an empty genesis block.
	if err := m.State().Accounts.Put(&core.Account{Address: addrA, Balance: 1000}); err != nil {
		t.Fatal(err)
	}
	gcfg := &genesis.Config{Timestamp: 0, ParentHash: "00", Number: 0}
	gb, err := gcfg.Block()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.khaos.Start(gb); err != nil {
		t.Fatal(err)
	}
	gid, err := block.ID(gb)
	if err != nil {
		t.Fatal(err)
	}
	return m, gid
}

func TestLinearReplayAppliesState(t *testing.T) {
	m, gid := newManagerWithA(t)
	b1 := mkBlock(t, 1, gid, 1000, timedTransfer(t, addrA, addrB, 100))
	if err := m.PushBlock(b1); err != nil {
		t.Fatal(err)
	}
	if bal(t, m, addrA) != 900 || bal(t, m, addrB) != 100 {
		t.Fatalf("A=%d B=%d, want 900,100", bal(t, m, addrA), bal(t, m, addrB))
	}
	if m.Head().Num != 1 {
		t.Fatalf("head num = %d, want 1", m.Head().Num)
	}
}

func TestTransactionLookupReturnsRetainedBlockAndInfo(t *testing.T) {
	m, gid := newManagerWithA(t)
	tx := timedTransfer(t, addrA, addrB, 100)
	tx.RawData.Data = []byte{0x01}
	tx.Ret = []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS}}
	b := mkBlock(t, 1, gid, 1000, tx)
	if err := m.PushBlock(b); err != nil {
		t.Fatal(err)
	}
	id := actuator.TxID(tx)
	got, containing, err := m.TransactionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actuator.TxID(got), id) || containing.GetBlockHeader().GetRawData().GetNumber() != 1 {
		t.Fatalf("transaction lookup = %x in block %d", actuator.TxID(got), containing.GetBlockHeader().GetRawData().GetNumber())
	}
	info, err := m.TransactionInfoByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(info.GetId(), id) || info.GetBlockNumber() != 1 || info.GetReceipt().GetResult() != core.Transaction_Result_SUCCESS {
		t.Fatalf("transaction info = %+v", info)
	}
	got.RawData.Data[0] = 0xff
	original, _, err := m.TransactionByID(id)
	if err != nil || original.GetRawData().GetData()[0] == 0xff {
		t.Fatal("transaction lookup returned a mutable canonical snapshot")
	}
}

func TestManagerReadsDurableParentWhenKhaosHasOnlyHead(t *testing.T) {
	rootConfig := &genesis.Config{Timestamp: 0, ParentHash: "00", Number: 0}
	root, err := rootConfig.Block()
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := block.ID(root)
	if err != nil {
		t.Fatal(err)
	}
	headConfig := &genesis.Config{Timestamp: 1000, ParentHash: hex.EncodeToString(rootID), Number: 1}
	head, err := headConfig.Block()
	if err != nil {
		t.Fatal(err)
	}
	headID, err := block.ID(head)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	m.SetHistoricalBlockReader(func(id []byte) (*core.Block, error) {
		if bytes.Equal(id, rootID) {
			return root, nil
		}
		return nil, db.ErrNotFound
	})
	if err := m.Start(head); err != nil {
		t.Fatal(err)
	}
	got, err := m.BlockByNumber(0)
	if err != nil || !bytes.Equal(mustBlockID(got), rootID) {
		t.Fatalf("durable BlockByNumber = %x/%v, want %x", mustBlockID(got), err, rootID)
	}
	got, err = m.BlockByID(rootID)
	if err != nil || !bytes.Equal(mustBlockID(got), rootID) {
		t.Fatalf("durable BlockByID = %x/%v, want %x", mustBlockID(got), err, rootID)
	}
	chain, err := m.ChainFrom(headID, 2)
	if err != nil || len(chain) != 2 || block.Number(chain[0]) != 0 || block.Number(chain[1]) != 1 {
		t.Fatalf("durable ChainFrom = len=%d err=%v", len(chain), err)
	}
}

func TestStrictManagerRejectsUnsupportedContract(t *testing.T) {
	m, gid := newManagerWithA(t)
	b := mkBlock(t, 1, gid, 1000, timedFixture(unsupportedProposalCreate(t, addrA)))
	if err := m.PushBlock(b); err == nil {
		t.Fatal("strict manager accepted an unsupported contract")
	}
	if m.Head().Num != 0 {
		t.Fatalf("failed block changed head to %d", m.Head().Num)
	}
	if got := m.db.Depth(); got != 0 {
		t.Fatalf("failed block left %d revoking sessions", got)
	}
}

func TestReplayManagerAllowsUnsupportedContract(t *testing.T) {
	m, gid := newManagerWithA(t)
	m.EnableReplayProvisioning()
	b := mkBlock(t, 1, gid, 1000, unsupportedProposalCreate(t, addrA))
	if err := m.PushBlock(b); err != nil {
		t.Fatalf("lenient replay rejected unsupported contract: %v", err)
	}
	if m.Head().Num != 1 {
		t.Fatalf("lenient replay head = %d, want 1", m.Head().Num)
	}
}

// TestSwitchForkRollsBackAndReapplies builds a main branch, then a longer side branch,
// and verifies the Manager revokes main's state and applies the side branch's state.
func TestSwitchForkRollsBackAndReapplies(t *testing.T) {
	m, gid := newManagerWithA(t)

	// main: genesis <- 1a (A->B 100)
	b1a := mkBlock(t, 1, gid, 1001, timedTransfer(t, addrA, addrB, 100))
	if err := m.PushBlock(b1a); err != nil {
		t.Fatal(err)
	}
	id1a, _ := block.ID(b1a)
	if bal(t, m, addrB) != 100 {
		t.Fatal("main branch should have credited B")
	}

	// side: genesis <- 1b (A->C 200), shorter — stored, not applied.
	b1b := mkBlock(t, 1, gid, 2002, timedTransfer(t, addrA, addrC, 200))
	if err := m.PushBlock(b1b); err != nil {
		t.Fatal(err)
	}
	id1b, _ := block.ID(b1b)
	if bal(t, m, addrB) != 100 || bal(t, m, addrC) != -1 {
		t.Fatal("shorter side branch must not change applied state")
	}

	// extend side: genesis <- 1b <- 2b (A->C 50). Now side is longer -> switchFork.
	b2b := mkBlock(t, 2, id1b, 2003, timedTransfer(t, addrA, addrC, 50))
	if err := m.PushBlock(b2b); err != nil {
		t.Fatal(err)
	}
	id2b, _ := block.ID(b2b)

	// Head must be 2b; B's credit from the abandoned main branch must be rolled back;
	// C must hold the side branch's two credits (200 + 50); A debited 250.
	if !bytesEqual(m.Head().ID, id2b) {
		t.Fatalf("head = %x, want 2b %x", m.Head().ID, id2b)
	}
	if bal(t, m, addrB) != -1 {
		t.Fatalf("B = %d, want absent after fork switch", bal(t, m, addrB))
	}
	if bal(t, m, addrC) != 250 {
		t.Fatalf("C = %d, want 250", bal(t, m, addrC))
	}
	if bal(t, m, addrA) != 750 {
		t.Fatalf("A = %d, want 750", bal(t, m, addrA))
	}
	_ = id1a // (kept for clarity of the abandoned branch)
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
