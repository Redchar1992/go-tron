package differential

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// This is an independent indexer-based reconstruction for ONE holder, not a
// general TRC20 state oracle. Opening and closing are UTC end-of-day balances.
func TestMainnetContractBlockReceiverHistory(t *testing.T) {
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/contract_block_receiver.json")
	if err != nil {
		t.Fatal(err)
	}
	var h struct {
		Holder, Token    string
		Opening, Closing struct{ DayStart, Balance int64 }
		Events           []struct {
			Block, Timestamp, Amount int64
			TxID, From, To           string
		}
	}
	if err := json.Unmarshal(data, &h); err != nil {
		t.Fatal(err)
	}
	holder, err := address.FromBase58(h.Holder)
	if err != nil {
		t.Fatal(err)
	}
	token, err := address.FromBase58(h.Token)
	if err != nil {
		t.Fatal(err)
	}
	const day = 86_400_000
	const id = "8e3efb2ba844658ce649b57b5775463c579043da3b935e40b68833298d7e23f3"
	if !slices.Contains(f.Scope.ContractTxIDs, id) || h.Closing.DayStart != (f.Block.Timestamp/day)*day || h.Opening.DayStart != h.Closing.DayStart-day {
		t.Fatal("history is not anchored to the scoped transaction's UTC day")
	}
	r := f.Receipts[id]
	if r.ContractAddress != token.Hex() || len(r.Logs) != 1 || len(r.Logs[0].Topics) != 3 {
		t.Fatal("not the expected token/event")
	}
	log := r.Logs[0]
	transferTopic := hex.EncodeToString(crypto.Keccak256([]byte("Transfer(address,address,uint256)")))
	if log.Topics[0] != transferTopic || log.Address != hex.EncodeToString(token.Hash()) || log.Topics[2] != fmt.Sprintf("%064x", holder.Hash()) {
		t.Fatal("captured receipt is not a Transfer to this holder")
	}

	pre, end := h.Opening.Balance, h.Opening.Balance
	var amount int64
	var targetCount int
	for _, e := range h.Events {
		if e.Timestamp < h.Closing.DayStart || e.Timestamp >= h.Closing.DayStart+day || e.Amount < 0 || (e.From != h.Holder && e.To != h.Holder) {
			t.Fatalf("out-of-window or unrelated event: %+v", e)
		}
		var delta int64
		if e.From == h.Holder {
			delta -= e.Amount
		}
		if e.To == h.Holder {
			delta += e.Amount
		}
		end += delta
		if e.Block < f.Block.Number {
			pre += delta
		}
		if e.Block == f.Block.Number || e.TxID == id {
			// For this fixture the target is the ONLY same-block touch. Without
			// transaction/log ordering a second touch would make this ambiguous.
			from, err := address.FromBase58(e.From)
			if err != nil || e.Block != f.Block.Number || e.Timestamp != f.Block.Timestamp || e.TxID != id || e.To != h.Holder ||
				fmt.Sprintf("%064x", from.Hash()) != log.Topics[1] || fmt.Sprintf("%064x", e.Amount) != log.Data {
				t.Fatalf("ambiguous or mismatching target event: %+v", e)
			}
			targetCount++
			amount = delta
		}
	}
	if targetCount != 1 || end != h.Closing.Balance {
		t.Fatalf("incomplete ledger: target events=%d; closing=%d, want %d", targetCount, end, h.Closing.Balance)
	}

	// USDT balances is a mapping(address => uint256) at slot zero: use the
	// padded ABI address (not the 21-byte TRON account) and uint256(0).
	key := make([]byte, 64)
	copy(key[12:32], holder.Hash())
	slot := hex.EncodeToString(crypto.Keccak256(key))
	if f.PreState == nil {
		t.Fatal("missing prestate")
	}
	if got := f.PreState.Accounts[token.Hex()].Storage[slot]; got != fmt.Sprintf("%064x", pre) {
		t.Fatalf("historical recipient pre-balance: slot %s got %q, want %d", slot, got, pre)
	}
	if got := r.StorageWrites[token.Hex()][slot]; got != fmt.Sprintf("%064x", pre+amount) {
		t.Fatalf("historical recipient post-balance: slot %s got %q, want %d", slot, got, pre+amount)
	}
	t.Logf("recipient raw USDT: before=%d after=%d; %d events reconcile to UTC close=%d", pre, pre+amount, len(h.Events), end)
}
