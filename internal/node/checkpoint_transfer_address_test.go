package node

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Exercise the endpoint step separately from signed block admission. There
// is no recipient point for C: looking up the transfer first would poison
// the snapshot or incorrectly demand new parent data for bad input.
func TestCheckpointTransferAddressPrecedence(t *testing.T) {
	path, anchor := nativeRecipientReadSet(t, nil)
	for _, mode := range []string{"trx", "id", "name"} {
		for _, role := range []string{"owner", "to"} {
			for _, variant := range []string{"empty", "short", "long", "prefix"} {
				t.Run(mode+"/"+role+"/"+variant, func(t *testing.T) {
					m, src := openMemoFeeState(t, path, anchor)
					owner, to := addrA, addrC
					var reason string
					if role == "owner" {
						owner, reason = addressControl(owner, variant)
					} else {
						to, reason = addressControl(to, variant)
					}
					tx := addressTransfer(t, mode, owner, to, 40)
					tx.RawData.Data = []byte("m") // MEMO_FEE is not in this parent either.
					want := addressReason(tx, role, reason)
					pos := -1
					m.checkpointTx = &pos
					start := src.Reads()
					b := mkBlock(t, 2, make([]byte, 32), 6000, transfer(t, addrA, addrC, 1), tx)
					check := m.checkCheckpointTransferAddresses(b)
					if check == nil || !strings.Contains(check.Error(), "block 2 tx 1") || !strings.Contains(check.Error(), want) || pos != 1 || src.Reads() != start {
						t.Fatalf("checkpoint input check: position %d: %v", pos, check)
					}
					ledger, err := openFeeLedger(m.state.Properties, true)
					if err != nil {
						t.Fatal(err)
					}
					n, keys := src.Reads(), maps.Clone(src.read)
					receipt, feeErr := m.applyTransactionFee(tx, ledger)
					_, direct := actuator.Apply(m.state, tx, actuator.BlockContext{Number: 2, Timestamp: 6000})
					if receipt != nil || src.Reads() != n || len(src.writes) != 0 {
						t.Fatal("invalid bytes caused a lookup or fee")
					}
					pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 2, Timestamp: 6000})
					for _, e := range []error{pre, feeErr, direct} {
						if e == nil || !strings.Contains(e.Error(), want) {
							t.Fatalf("want %q; got %v", want, e)
						}
					}
					if src.Fault() != nil || !maps.Equal(keys, src.read) || m.db.Depth() != 1 ||
						!strings.Contains(feeErr.Error(), "fee plan: contract 0") || !strings.Contains(direct.Error(), "validate:") {
						t.Fatalf("unexpected dependency: %v %v; %v / %v", src.read, src.Fault(), feeErr, direct)
					}
					t.Logf("strictInvalid=%s/%s/%s position=%d transactionReads=0 receipt=false fault=false fee=%v direct=%v", mode, role, variant, pos, feeErr, direct)
				})
			}
		}
	}
	t.Run("valid still needs recipient", func(t *testing.T) {
		m, src := openMemoFeeState(t, path, anchor)
		tx := transfer(t, addrA, addrC, 40)
		b := mkBlock(t, 2, make([]byte, 32), 6000, tx)
		if err := m.checkCheckpointTransferAddresses(b); err != nil {
			t.Fatal(err)
		}
		ledger, err := openFeeLedger(m.state.Properties, true)
		if err != nil {
			t.Fatal(err)
		}
		fee, err := m.applyTransactionFee(tx, ledger)
		if fee != nil || err == nil || !strings.Contains(err.Error(), "unknown checkpoint point account:") || src.Fault() == nil {
			t.Fatalf("valid missing recipient was treated as absent: %v %v", fee, err)
		}
		t.Logf("valid unknown recipient: %v", err)
	})
	t.Run("explicit creation is not a transfer", func(t *testing.T) {
		m, src := openMemoFeeState(t, path, anchor)
		for _, ownerBad := range []bool{true, false} {
			c := &core.AccountCreateContract{OwnerAddress: addrA, AccountAddress: addrC}
			want := "invalid account-create address"
			if ownerBad {
				c.OwnerAddress = addrA[:20]
				want = "invalid account-create owner address"
			} else {
				c.AccountAddress = append([]byte{0x42}, addrC[1:]...)
			}
			tx := activationContract(t, core.Transaction_Contract_AccountCreateContract, c)
			before := src.Reads()
			target, err := actuator.NativeTransferTarget(tx)
			if target != nil || err != nil {
				t.Fatalf("creation hijacked: %x %v", target, err)
			}
			_, err = actuator.Apply(m.state, tx, actuator.BlockContext{})
			if err == nil || !strings.Contains(err.Error(), want) || src.Fault() != nil || src.Reads() != before {
				t.Fatalf("explicit creation: %v", err)
			}
		}
	})
}

// Both-invalid must fail on owner first. Once well-formed, self transfers
// must still hit their original contract-specific rule, not an address error.
func TestTransferAddressOrder(t *testing.T) {
	for _, mode := range []string{"trx", "id", "name"} {
		t.Run(mode, func(t *testing.T) {
			m, _ := trcManager(t, mode == "id", trcBalance(mode == "id", 100), trcBooks{}, true, true)
			tx := addressTransfer(t, mode, addrA[:20], nil, 0)
			_, err := actuator.Apply(m.state, tx, actuator.BlockContext{})
			if err == nil || !strings.Contains(err.Error(), "invalid owner address: want 21 bytes, got 20") {
				t.Fatalf("owner priority: %v", err)
			}
			tx = addressTransfer(t, mode, addrA, addrA, 40)
			target, err := actuator.NativeTransferTarget(tx)
			if err != nil || !bytes.Equal(target, addrA) {
				t.Fatalf("valid encoding: %v", err)
			}
			_, err = actuator.Apply(m.state, tx, actuator.BlockContext{})
			if err == nil || !strings.Contains(err.Error(), "to self") {
				t.Fatalf("self transfer: %v", err)
			}
		})
	}
}
