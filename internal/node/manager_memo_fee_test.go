package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func putMemoTestProperty(t *testing.T, p *state.PropertyStore, key string, n int64) {
	t.Helper()
	if err := p.PutInt64([]byte(key), n); err != nil {
		t.Fatal(err)
	}
}

func memoFeeControl(t *testing.T, balance, rate int64) (*Manager, []byte) {
	t.Helper()
	m, parent := feeManager(t, balance)
	if err := m.state.Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		key string
		n   int64
	}{
		{"MEMO_FEE", rate}, {"ALLOW_TRANSACTION_FEE_POOL", 0}, {"ALLOW_BLACKHOLE_OPTIMIZATION", 1},
		{burnStock, 20}, {ordinaryNetStock, 40}, {createNetStock, 60}, {"FREE_NET_LIMIT", 600},
	} {
		putMemoTestProperty(t, m.state.Properties, x.key, x.n)
	}
	return m, parent
}

func memoFeeStocks(t *testing.T, m *Manager) [3]int64 {
	t.Helper()
	var stocks [3]int64
	for i, key := range []string{burnStock, ordinaryNetStock, createNetStock} {
		v, err := m.state.Properties.RequireInt64(key)
		if err != nil {
			t.Fatal(err)
		}
		stocks[i] = v
	}
	return stocks
}

func TestManagerMemoFeeBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, data       string
		balance, rate    int64
		wantA, wantB     int64
		wantFee          int64
		wantBlockFailure bool
	}{
		{"no memo", "", 100, 17, 0, 100, 0, false},
		{"explicit zero rate", "m", 100, 0, 0, 100, 0, false},
		{"one sun short", "m", 116, 17, 116, 0, 0, true},
		{"exact balance", "m", 117, 17, 0, 100, 17, false},
		{"one sun extra", "m", 118, 17, 1, 100, 17, false},
		{"two bytes same surcharge", "mm", 118, 17, 1, 100, 17, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := memoFeeControl(t, tc.balance, tc.rate)
			publicBefore, err := m.state.Properties.PublicBandwidth()
			if err != nil {
				t.Fatal(err)
			}
			tx := timedTransfer(t, addrA, addrB, 100)
			tx.RawData.Data = []byte(tc.data)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = rs })
			pushErr := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			a, b, stocks := bal(t, m, addrA), bal(t, m, addrB), memoFeeStocks(t, m)
			var row CheckpointTransaction
			if len(fees) == 1 {
				row, err = checkpointTransaction(0, fees[0], nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("parent A=%d; data=%q rate=%d transfer=100; head=%d A=%d B=%d stocks=%v receipts=%d owner=%s memoFee=%d netFee=%d totalFee=%d err=%v",
				tc.balance, tc.data, tc.rate, m.Head().Num, a, b, stocks, len(fees), row.Owner,
				row.MemoFee, row.NetFee, row.TotalFee, pushErr)
			if tc.wantBlockFailure {
				if !errors.Is(pushErr, actuator.ErrInsufficientBalance) || m.Head().Num != 0 || !bytes.Equal(m.Head().ID, parent) ||
					len(fees) != 0 || stocks != [3]int64{20, 40, 60} || a != tc.wantA || b != tc.wantB {
					t.Fatalf("should reject and restore whole block; error=%v", pushErr)
				}
				publicAfter, err := m.state.Properties.PublicBandwidth()
				payer, payerErr := m.state.Accounts.Get(addrA)
				if err != nil || publicAfter != publicBefore || payerErr != nil || payer.GetFreeNetUsage() != 0 {
					t.Fatalf("rejected block changed bandwidth state: public=%+v, err=%v payerErr=%v", publicAfter, err, payerErr)
				}
				return
			}
			if pushErr != nil || m.Head().Num != 1 || len(fees) != 1 ||
				a != tc.wantA || b != tc.wantB || stocks != [3]int64{20 + tc.wantFee, 40, 60} ||
				row.Owner != hex.EncodeToString(addrA) || row.State != "NATIVE" || row.MemoFee != tc.wantFee ||
				row.TotalFee != tc.wantFee || row.NetFee != 0 {
				t.Fatalf("want A=%d B=%d memo=total=%d and only the matching burn increment", tc.wantA, tc.wantB, tc.wantFee)
			}
		})
	}
}

func memoTransfer(t *testing.T, amount int64) *core.Transaction {
	t.Helper()
	tx := timedTransfer(t, addrA, addrB, amount)
	tx.RawData.Data = []byte("m")
	return tx
}

type memoStateView struct {
	head, payer, recipient string
	depth                  int
	stocks                 [3]int64
	public                 bandwidth.PublicPool
}

func memoView(t *testing.T, m *Manager) memoStateView {
	t.Helper()
	a, err := m.state.Accounts.Get(addrA)
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.state.Accounts.Get(addrB)
	if err != nil {
		t.Fatal(err)
	}
	public, err := m.state.Properties.PublicBandwidth()
	if err != nil {
		t.Fatal(err)
	}
	return memoStateView{string(m.Head().ID), string(enc(t, a)), string(enc(t, b)), m.db.Depth(), memoFeeStocks(t, m), public}
}

func TestManagerMemoFeeRejectedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*testing.T, *Manager, *core.Transaction)
	}{
		{"negative rate", "negative MEMO_FEE", func(t *testing.T, m *Manager, _ *core.Transaction) {
			putMemoTestProperty(t, m.state.Properties, "MEMO_FEE", -1)
		}},
		{"malformed rate", `property "MEMO_FEE": want 8 bytes`, func(t *testing.T, m *Manager, _ *core.Transaction) {
			if err := m.db.Put([]byte("p/MEMO_FEE"), []byte{17}); err != nil {
				t.Fatal(err)
			}
		}},
		{"fee pool", "unsupported memo fee disposition", func(t *testing.T, m *Manager, _ *core.Transaction) {
			putMemoTestProperty(t, m.state.Properties, "ALLOW_TRANSACTION_FEE_POOL", 1)
		}},
		{"legacy blackhole", "unsupported memo fee disposition", func(t *testing.T, m *Manager, _ *core.Transaction) {
			putMemoTestProperty(t, m.state.Properties, "ALLOW_BLACKHOLE_OPTIMIZATION", 0)
		}},
		{"sum overflow", "invalid memo fee sum", func(t *testing.T, m *Manager, _ *core.Transaction) {
			putMemoTestProperty(t, m.state.Properties, "FREE_NET_LIMIT", 0)
			putMemoTestProperty(t, m.state.Properties, "MEMO_FEE", math.MaxInt64)
		}},
		{"burn overflow", "invalid fee posting BURN_TRX_AMOUNT", func(t *testing.T, m *Manager, _ *core.Transaction) {
			putMemoTestProperty(t, m.state.Properties, burnStock, math.MaxInt64-16)
		}},
		{"not enough to pay memo itself", "balance 16 < memo fee 17", func(t *testing.T, m *Manager, _ *core.Transaction) {
			if err := m.state.Accounts.Put(&core.Account{Address: addrA, Balance: 16}); err != nil {
				t.Fatal(err)
			}
		}},
		{"multiple contracts", "memo fee requires exactly one contract", func(_ *testing.T, _ *Manager, tx *core.Transaction) {
			tx.RawData.Contract = append(tx.RawData.Contract, tx.RawData.Contract[0])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := memoFeeControl(t, 10_000, 17)
			tx := memoTransfer(t, 100)
			tc.change(t, m, tx)
			before := memoView(t, m)
			feeDeliveries := 0
			m.SetFeeReceiptSink(func(_ int64, _ []bandwidth.Receipt) { feeDeliveries++ })
			preErr := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if preErr == nil || !strings.Contains(preErr.Error(), tc.want) || memoView(t, m) != before {
				t.Fatalf("pre-execution: %v, want %q and unchanged parent", preErr, tc.want)
			}
			blockErr := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			if blockErr == nil || !strings.Contains(blockErr.Error(), tc.want) || memoView(t, m) != before || feeDeliveries != 0 {
				t.Fatalf("block: %v, want %q, unchanged parent and no fee receipts", blockErr, tc.want)
			}
			t.Logf("pre=%v block=%v; parent and receipts unchanged", preErr, blockErr)
		})
	}
}

func TestManagerMemoFeeUnconfiguredLocalState(t *testing.T) {
	m, parent := memoFeeControl(t, 100, 17)
	if err := m.db.Delete([]byte("p/MEMO_FEE")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.state.Properties.MemoFee(true); err == nil || !strings.Contains(err.Error(), "missing MEMO_FEE") {
		t.Fatalf("strict must not borrow the local default: %v", err)
	}
	var fees []bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = rs })
	if err := m.PushBlock(mkBlock(t, 1, parent, 1000, memoTransfer(t, 100))); err != nil ||
		len(fees) != 1 || fees[0].MemoFee != 0 || fees[0].Fee != 0 ||
		bal(t, m, addrA) != 0 || memoFeeStocks(t, m) != [3]int64{20, 40, 60} {
		t.Fatalf("unconfigured local state should retain the genesis default: %v %+v", err, fees)
	}
}

func TestManagerMemoFeePreExecuteAndLaterRollback(t *testing.T) {
	m, parent := memoFeeControl(t, 200, 17)
	before := memoView(t, m)
	var fees []bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = rs })
	first := memoTransfer(t, 100)
	for range 2 {
		if err := m.preExecuteTransaction(first, actuator.BlockContext{Number: 1, Timestamp: 1000}); err != nil ||
			memoView(t, m) != before || len(fees) != 0 {
			t.Fatalf("dry run did not restore the parent: %v", err)
		}
	}
	err := m.PushBlock(mkBlock(t, 1, parent, 1000, first, memoTransfer(t, 67)))
	if !errors.Is(err, actuator.ErrInsufficientBalance) || !strings.Contains(err.Error(), "block 1 tx 1") ||
		memoView(t, m) != before || len(fees) != 0 {
		t.Fatalf("second transfer should be one sun short and revoke the first: %v", err)
	}
	t.Logf("later reject: %v; head at parent, A=200 B=0 stocks=%v receipts=0", err, memoFeeStocks(t, m))

	good := mkBlock(t, 1, parent, 1000, first, memoTransfer(t, 66))
	if err := m.PushBlock(good); err != nil {
		t.Fatal(err)
	}
	clean, _ := memoFeeControl(t, 200, 17)
	var freshFees []bandwidth.Receipt
	clean.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { freshFees = rs })
	if err := clean.PushBlock(good); err != nil {
		t.Fatal(err)
	}
	if memoView(t, m) != memoView(t, clean) || len(fees) != 2 || len(freshFees) != 2 ||
		bal(t, m, addrA) != 0 || bal(t, m, addrB) != 166 || memoFeeStocks(t, m) != [3]int64{54, 40, 60} {
		t.Fatal("corrected block must apply once, matching the fresh parent execution")
	}
	for i, fee := range fees {
		if fee.MemoFee != 17 || fee.Fee != 17 || fee.NetFee != 0 || !bytes.Equal(fee.TxID, freshFees[i].TxID) ||
			fee.MemoFee != freshFees[i].MemoFee {
			t.Fatalf("corrected memo receipt %d: %+v", i, fee)
		}
	}
	t.Log("corrected block and clean replay: head=1 A=0 B=166 stocks=[54 40 60] memo fees=[17 17]")
}

func TestManagerMemoFeePaidBandwidthAndVMOutcome(t *testing.T) {
	for _, hasMemo := range []bool{false, true} {
		name := "call data is not memo"
		if hasMemo {
			name = "memo limits VM budget but fault is included"
		}
		t.Run(name, func(t *testing.T) {
			m, parent := memoFeeControl(t, 0, 17)
			st := m.state
			for key, v := range map[string]int64{
				"ALLOW_CREATION_OF_CONTRACTS": 1, "FREE_NET_LIMIT": 0, "TRANSACTION_FEE": 2, "ENERGY_FEE": 100,
			} {
				putMemoTestProperty(t, st.Properties, key, v)
			}
			target := signoffAddr(99)
			if err := st.Accounts.Put(&core.Account{Address: target, Type: core.AccountType_Contract}); err != nil {
				t.Fatal(err)
			}
			// Two PUSH1 operations cost six energy; neither mutates chain storage.
			if err := st.Contracts.PutCode(target, []byte{0x60, 0x01, 0x60, 0x02, 0x00}); err != nil {
				t.Fatal(err)
			}
			p, err := anypb.New(&core.TriggerSmartContract{
				OwnerAddress: addrA, ContractAddress: target, Data: []byte{0x42, 0x42},
			})
			if err != nil {
				t.Fatal(err)
			}
			tx := &core.Transaction{RawData: &core.TransactionRaw{Expiration: shortFixtureExpirationMS, FeeLimit: 10_000_000,
				Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TriggerSmartContract, Parameter: p}}}}
			memo, energy, wantA := int64(0), int64(600), int64(0)
			wantResult, wantState, wantPayer := "SUCCESS", "COMMIT", ""
			if hasMemo {
				tx.RawData.Data = []byte{0} // nonempty, including a zero byte
				memo, energy, wantA = 17, 500, 83
				wantResult, wantState, wantPayer = "OUT_OF_ENERGY", "FAULT", hex.EncodeToString(addrA)
			}
			net := 2 * int64(proto.Size(tx)+64)
			if err := st.Accounts.Put(&core.Account{Address: addrA, Balance: net + 600}); err != nil {
				t.Fatal(err)
			}
			var fees []bandwidth.Receipt
			var vm []*actuator.Receipt
			m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = rs })
			m.SetReceiptSink(func(_ int64, rs []*actuator.Receipt) { vm = rs })
			b := mkBlock(t, 1, parent, 3000, tx)
			b.BlockHeader.RawData.Version = 35
			if err := m.PushBlock(b); err != nil || len(fees) != 1 || len(vm) != 1 {
				t.Fatalf("expected included tx and both receipts, got %v (%d/%d)", err, len(fees), len(vm))
			}
			row, err := checkpointTransaction(0, fees[0], vm[0])
			wantTotal := net + memo + energy
			stocks := memoFeeStocks(t, m)
			if err != nil || row.NetFee != net || row.NetUsage != 0 || row.MemoFee != memo || row.MemoPayer != wantPayer ||
				row.EnergyFee != energy || row.TotalFee != wantTotal || row.Result != wantResult || row.State != wantState ||
				vm[0].EnergyLimit != energy/100 || m.Head().Num != 1 || bal(t, m, addrA) != wantA ||
				stocks != [3]int64{20 + wantTotal, 40 + net, 60} {
				t.Fatalf("VM receipt=%+v limit=%d A=%d stocks=%v error=%v", row, vm[0].EnergyLimit, bal(t, m, addrA), stocks, err)
			}
			t.Logf("A initial=%d final=%d result=%s memoPayer=%s net=%d memo=%d energy=%d total=%d stocks=%v",
				net+600, wantA, row.Result, row.MemoPayer, row.NetFee, row.MemoFee, row.EnergyFee, row.TotalFee, stocks)
		})
	}
}
