package vmoracle

import (
	"encoding/hex"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// A token address may be passed as a 20-byte EVM address or with the
// single-byte TRON prefix. Never edit signed calldata to force one form.
func TestMainnetContractBlockActiveCallers(t *testing.T) {
	f, _ := readContractHistory(t)
	expected := []int{10, 31, 32, 40, 41, 68, 74, 77, 93, 99, 315, 347, 444, 461, 468, 472, 501}
	seen := make(map[string]int)
	recipients := make(map[string]bool)
	var selected []int
	for _, i := range expected {
		tf := f.Block.Transactions[i]
		tx, err := tf.BuildTx()
		if err != nil {
			t.Fatal(err)
		}
		c := tx.RawData.Contract[0]
		var op core.TriggerSmartContract
		if err := c.Parameter.UnmarshalTo(&op); err != nil {
			t.Fatal(err)
		}
		signed := actuator.TxID(tx)
		if c.GetPermissionId() != 0 || len(tx.Signature) != 1 || hex.EncodeToString(signed) != tf.TxID || !crypto.VerifyTransactionSignature(signed, tx.Signature[0], op.OwnerAddress) {
			t.Errorf("%d: not a direct owner signature", i)
		}
		size, err := bandwidth.BillableSize(tx, true)
		if err != nil || size != 345 || len(op.Data) != 68 || hex.EncodeToString(op.ContractAddress) != historicalUSDT || hex.EncodeToString(op.Data[:4]) != "a9059cbb" || op.CallValue != 0 || op.CallTokenValue != 0 || len(tx.RawData.Data) != 0 {
			t.Fatalf("%d: unexpected transfer shape or billable bytes %d", i, size)
		}
		prefix := "000000000000000000000041"
		if i == 468 || i == 472 {
			prefix = "000000000000000000000000"
		}
		if hex.EncodeToString(op.Data[4:16]) != prefix {
			t.Fatalf("%d: unexpected raw address prefix", i)
		}
		seen[hex.EncodeToString(op.OwnerAddress)]++
		recipients[hex.EncodeToString(op.Data[16:36])] = true
		if slices.Contains(f.Scope.ContractTxIDs, tf.TxID) {
			selected = append(selected, i)
		}
	}
	if len(seen) != 7 || len(recipients) != 17 {
		t.Fatalf("unexpected callers/recipients: %d %d", len(seen), len(recipients))
	}
	t.Logf("%d signed transfers from %d distinct owners to %d recipients: 15 prefixed, 2 unprefixed", len(expected), len(seen), len(recipients))
	if !slices.Equal(expected, selected) {
		t.Fatalf("missing ordered transfers: selected %v", selected)
	}
}
