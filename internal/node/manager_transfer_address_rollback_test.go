package node

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestTransferPostStateRevokesBlock(t *testing.T) {
	m, parent := feeManager(t, 1_000_000_000)
	// Model a damaged imported sender row. The transfer code will write
	// to the embedded address instead of debiting the signed owner.
	corrupt := &core.Account{Address: addrC, Balance: 500_000_000}
	if err := m.db.Put(append([]byte("a/"), addrB...), enc(t, corrupt)); err != nil {
		t.Fatal(err)
	}
	first := timedTransfer(t, addrA, addrC, 20_000_000)
	second := timedTransfer(t, addrB, addrA, 100_000_000)
	b := mkBlock(t, 1, parent, 1000, first, second)
	before := trcState(t, m)
	journaled := false
	m.SetBlockJournalSink(func([]byte, []*core.Block) error { journaled = true; return nil })
	err := m.PushBlock(b)
	if !errors.Is(err, actuator.ErrTransferPostState) || !strings.Contains(err.Error(), "tx 1") {
		t.Fatalf("expected second transfer post-state error: %v", err)
	}
	if journaled || !reflect.DeepEqual(trcState(t, m), before) || !bytes.Equal(m.Head().ID, parent) ||
		m.db.Depth() != 0 || m.khaos.Contains(localBlockID(t, b)) {
		t.Fatal("post-state failure left a partial block")
	}
}

func TestManagerTransferAddressRollback(t *testing.T) {
	for _, mode := range []string{"trx", "name", "id"} {
		for _, role := range []string{"to", "owner"} {
			t.Run(mode+"/"+role, func(t *testing.T) {
				id := mode == "id"
				m, parent := sponsoredTRC10(t, id)
				tx := func(owner, to []byte, n int64) *core.Transaction {
					x := timedFixture(addressTransfer(t, mode, owner, to, n))
					x.RawData.Data = []byte("m")
					return x
				}
				first, fixed := tx(addrA, addrC, 40), tx(addrA, addrC, 30)
				owner, to := addrA, addrC
				var reason string
				if role == "owner" {
					owner, reason = addressControl(owner, "long")
				} else {
					to, reason = addressControl(to, "prefix")
				}
				second := tx(owner, to, 30)
				before := trcState(t, m)
				var fees []bandwidth.Receipt
				deliveries := 0
				m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...); deliveries++ })
				bad := mkBlock(t, 1, parent, 6000, first, second)
				badID, err := block.ID(bad)
				if err != nil {
					t.Fatal(err)
				}
				err = m.PushBlock(bad)
				if err == nil || !strings.Contains(err.Error(), "block 1 tx 1 fee plan") || !strings.Contains(err.Error(), addressReason(second, role, reason)) ||
					!reflect.DeepEqual(before, trcState(t, m)) || deliveries != 0 || !bytes.Equal(m.Head().ID, parent) || m.db.Depth() != 0 || m.khaos.Contains(badID) {
					t.Fatalf("second tx did not revoke block: %v", err)
				}
				t.Logf("revoked=%s/%s head=%d receipts=%d stocks=%v %s firstError=%v", mode, role, m.Head().Num, len(fees), memoFeeStocks(t, m), trcRows(t, m), err)
				good := mkBlock(t, 1, parent, 6000, first, fixed)
				if err := m.PushBlock(good); err != nil {
					t.Fatal(err)
				}
				after := trcState(t, m)
				fresh, _ := sponsoredTRC10(t, id)
				if err := fresh.PushBlock(good); err != nil || !reflect.DeepEqual(after, trcState(t, fresh)) {
					t.Fatalf("fresh differs: %v", err)
				}
				if err := m.PushBlock(good); err != nil || !reflect.DeepEqual(after, trcState(t, m)) || deliveries != 1 || len(fees) != 2 || m.Head().Num != 1 || m.db.Depth() != 1 {
					t.Fatalf("duplicate recovery: %v %+v", err, fees)
				}
				var sun, units, free, net int64
				payer := addrB
				if mode == "trx" {
					payer, sun = addrA, 70
				} else {
					units = 70
				}
				for i, x := range []*core.Transaction{first, fixed} {
					n, r := int64(len(enc(t, x))+64), fees[i]
					if !bytes.Equal(r.TxID, actuator.TxID(x)) || !bytes.Equal(r.NetPayer, payer) || !bytes.Equal(r.Owner, addrA) ||
						r.Fee != 17 || r.MemoFee != 17 || r.NetFee != 0 || r.NetUsage+r.FreeNetUsage != n || r.AccountCreationFee != 0 ||
						(mode == "trx" && r.NetUsage != 0) || (mode != "trx" && r.FreeNetUsage != 0) {
						t.Fatalf("wrong fee lane: %+v", r)
					}
					free += r.FreeNetUsage
					net += r.NetUsage
				}
				checkTrcBooks(t, m, addrA, trcBalance(id, 100-units))
				checkTrcBooks(t, m, addrC, trcBalance(id, 7+units))
				a, ea := m.state.Accounts.Get(addrA)
				b, eb := m.state.Accounts.Get(addrB)
				issue, ei := m.state.AssetIssues.Get([]byte(trcID), true)
				if ea != nil || eb != nil || ei != nil || a.Balance != 2_000_000-34-sun || bal(t, m, addrC) != sun || a.FreeNetUsage != free ||
					a.FreeAssetNetUsageV2[trcID] != net || b.NetUsage != net || issue.PublicFreeAssetNetUsage != net ||
					activationView(t, m).public.Usage != free || memoFeeStocks(t, m) != [3]int64{54, 40, 60} {
					t.Fatalf("fee/resource recovery mismatch: %v %v %v / %v %v %v", a, b, issue, ea, eb, ei)
				}
				t.Logf("restored=%s/%s head=%d receipts=%d deliveries=%d free=%d net=%d stocks=%v %s", mode, role, m.Head().Num, len(fees), deliveries, free, net, memoFeeStocks(t, m), trcRows(t, m))
			})
		}
	}
}

func TestManagerTransferAddressWithoutFees(t *testing.T) {
	for _, mode := range []string{"trx", "name", "id"} {
		for _, lane := range []string{"no_fees", "provision"} {
			t.Run(mode+"/"+lane, func(t *testing.T) {
				m, parent := feeManager(t, 1)
				m.DisableFeeAccounting()
				if lane == "provision" {
					m.EnableReplayProvisioning()
				}
				tx := timedFixture(addressTransfer(t, mode, addrA, addrC[:20], 40))
				before := trcState(t, m)
				want := "invalid to address: want 21 bytes, got 20"
				if lane == "provision" {
					// Directly observe the would-be automatic TRX top-up,
					// independent of the enclosing block's rollback.
					if err := m.provisionReplay(tx); err == nil || !strings.Contains(err.Error(), want) || !reflect.DeepEqual(before, trcState(t, m)) {
						t.Fatalf("diagnostic provisioning touched an invalid transfer: %v", err)
					}
				}
				pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
				push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
				if pre == nil || push == nil || !strings.Contains(pre.Error(), want) || !strings.Contains(push.Error(), want) ||
					!reflect.DeepEqual(before, trcState(t, m)) || m.db.Depth() != 0 || m.Head().Num != 0 {
					t.Fatalf("fee-disabled transfer: pre=%v push=%v", pre, push)
				}
			})
		}
	}
}
