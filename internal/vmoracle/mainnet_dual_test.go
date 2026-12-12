package vmoracle

import (
	"bytes"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"google.golang.org/protobuf/proto"
)

// The expected pair is independently visible in the parent, not the account
// address. This is not a statement about a permission threshold at that height.
func TestMainnetContractBlockTwoSignatureSequence(t *testing.T) {
	f, _ := readContractHistory(t)
	b, err := f.SignedBlock()
	if err != nil {
		t.Fatal(err)
	}
	expected := []int{55, 114, 156, 232, 400, 499, 555}
	var indices, selected []int
	receivers := map[string]bool{}
	owner, err := actuator.TransactionOwner(b.Transactions[55])
	if err != nil {
		t.Fatal(err)
	}
	for i, tx := range b.Transactions {
		if len(tx.Signature) < 2 {
			continue
		}
		indices = append(indices, i)
		var call core.TriggerSmartContract
		c := tx.RawData.Contract[0]
		if err := c.Parameter.UnmarshalTo(&call); err != nil || !transferSignaturesMatch(tx, owner, true) || !bytes.Equal(call.OwnerAddress, owner) ||
			hex.EncodeToString(call.ContractAddress) != historicalUSDT || len(call.Data) != 68 || hex.EncodeToString(call.Data[:16]) != "a9059cbb000000000000000000000000" ||
			call.CallValue != 0 || call.CallTokenValue != 0 || len(tx.RawData.Data) != 0 || tx.RawData.FeeLimit != 150_000_000 {
			t.Fatalf("unexpected dual-signature transfer shape at %d", i)
		}
		receivers[string(call.Data[16:36])] = true
		n, e := bandwidth.BillableSize(tx, true)
		if e != nil || n != 412 || proto.Size(tx.RawData) != 211 {
			t.Fatalf("transfer %d: billable %d, %v", i, n, e)
		}
		if slices.Contains(f.Scope.ContractTxIDs, f.Block.Transactions[i].TxID) {
			selected = append(selected, i)
		}
	}
	if !slices.Equal(indices, expected) || len(receivers) != 7 {
		t.Fatalf("unexpected original cohort: %v", indices)
	}
	if !slices.Equal(selected, expected) {
		t.Fatalf("two-signature sequence missing from Manager: %v", selected)
	}
}

// These are *observations*, not keys to import as a permission. Require
// the same two original signers on the earlier parent transfer and the
// target sequence. Do not relax direct-owner checks for any other group.
func transferSignaturesMatch(tx *core.Transaction, owner []byte, dual bool) bool {
	if len(tx.GetRawData().GetContract()) != 1 || tx.RawData.Contract[0].GetPermissionId() != 0 {
		return false
	}
	id := actuator.TxID(tx)
	if !dual {
		return len(tx.Signature) == 1 && crypto.VerifyTransactionSignature(id, tx.Signature[0], owner)
	}
	pair := [...]string{"4151b2976ff451703c9b09a1a03effd70381ce247d", "41912ed9d811e6a7382ba1d6a9025003e1bc9dc08a"}
	if len(tx.Signature) != len(pair) {
		return false
	}
	for i, sig := range tx.Signature {
		key, err := crypto.RecoverTransactionAddress(id, sig)
		if err != nil || len(sig) != 65 || bytes.Equal(key, owner) || hex.EncodeToString(key) != pair[i] {
			return false
		}
	}
	return true
}

// The independent preceding transfer is included in the signed parent
// body. An address-index response or a matching txID alone does not bind
// the two signatures (the txID hashes only raw_data).
func parentDualTransfer(t *testing.T, f *replay.ContractBlockFixture, h historyData) *core.Transaction {
	t.Helper()
	if len(h.Prior) != 3 || f.ParentHeader == nil {
		t.Fatal("no signed predecessor")
	}
	p := h.Prior[len(h.Prior)-1]
	b, err := p.Block.Build()
	if err != nil || p.Block.Check(b) != nil || p.Block.BlockID != f.ParentHeader.BlockID || len(b.Transactions) != 559 || len(p.Infos) != 559 {
		t.Fatalf("unbound preceding transfer block: %v", err)
	}
	const n = 556
	prev := b.Transactions[n]
	id := hex.EncodeToString(actuator.TxID(prev))
	owner, err := actuator.TransactionOwner(prev)
	if err != nil || id != p.Infos[n].ID || p.Infos[n].Receipt.Result != "SUCCESS" || !transferSignaturesMatch(prev, owner, true) {
		t.Fatalf("wrong parent two-signature transfer %d: %v", n, err)
	}
	return prev
}

func TestMainnetContractBlockTwoSignatureEvidence(t *testing.T) {
	f, h := readContractHistory(t)
	prior := parentDualTransfer(t, f, h)
	owner, err := actuator.TransactionOwner(prior)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.Block.Transactions[55].BuildTx()
	if err != nil || !transferSignaturesMatch(tx, owner, true) || transferSignaturesMatch(tx, owner, false) {
		t.Fatal("crossed signer cohorts", err)
	}
	for name, mutate := range map[string]func(*core.Transaction){
		"none":              func(x *core.Transaction) { x.Signature = nil },
		"missing":           func(x *core.Transaction) { x.Signature = x.Signature[:1] },
		"identical":         func(x *core.Transaction) { x.Signature[1] = x.Signature[0] },
		"order":             func(x *core.Transaction) { x.Signature[0], x.Signature[1] = x.Signature[1], x.Signature[0] },
		"wrong transaction": func(x *core.Transaction) { x.Signature[0] = prior.Signature[0] },
		"excess":            func(x *core.Transaction) { x.Signature = append(x.Signature, prior.Signature[0]) },
		"short":             func(x *core.Transaction) { x.Signature[0] = x.Signature[0][:64] },
		"trailing":          func(x *core.Transaction) { x.Signature[0] = append(x.Signature[0], 1) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := proto.CloneOf(tx)
			mutate(changed)
			if !bytes.Equal(actuator.TxID(changed), actuator.TxID(tx)) || transferSignaturesMatch(changed, owner, true) {
				t.Fatal("a txID match was enough to replace observed signatures")
			}
		})
	}
}

// This assertion is after both executions. No held-out amount feeds a
// future balance, and a reset or unused-fee-limit debit cannot pass.
func checkDualDebits(t *testing.T, rows []measuredTransfer) {
	t.Helper()
	const opening int64 = 309_131_092
	const perCall int64 = 412_000 + 1_000_000 + 64_285*100
	balance := opening
	var seen int
	for _, row := range rows {
		if row.MultiSignFee == 0 {
			continue
		}
		if row.MultiSignFee != 1_000_000 || row.LiquidBefore == nil || *row.LiquidBefore != balance ||
			row.LiquidBudget == nil || *row.LiquidBudget != 1_500_000 ||
			row.LiquidAfter == nil || *row.LiquidAfter != balance-perCall {
			t.Fatalf("unexpected two-signature carry at %s (before %d)", row.TxID, balance)
		}
		seen++
		balance -= perCall
	}
	if seen != 7 || balance != 254_247_592 {
		t.Fatalf("incomplete two-signature carry: %d, %d SUN", seen, balance)
	}
	t.Logf("seven dual transfers: %d -> %d SUN after full wire, multi-signature fee and executed energy (controlled, not actual payer split)", opening, balance)
}
