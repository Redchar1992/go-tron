package vmoracle

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/big"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// This is a DIFFERENT successful signed transfer, three blocks before the
// holdouts. Bind its receipt, then inspect every intervening receipt for an
// admin write. This also tests the token's active blacklist guard; a target
// return or a universally empty indexer cannot manufacture a zero parent flag.
func checkPrecedingTransfer(t *testing.T, f *replay.ContractBlockFixture, h historyData, code string) {
	t.Helper()
	const id = "c52e8afc8590bc06c9b84f23411a835889e6d2fb85ca4fbbc40ea77fb53e1b63"
	token, _ := address.FromBase58(tether58)
	sender, _ := address.FromBase58(sender58)
	observed, rows := false, 0
	if len(h.Prior) != 3 {
		t.Fatal("missing complete predecessor interval")
	}
	adminTopics := map[string]bool{}
	for _, sig := range []string{"OwnershipTransferred(address,address)", "Params(uint256,uint256)", "Deprecate(address)", "Pause()", "Unpause()"} {
		adminTopics[eventTopic(sig)] = true
	}
	add, remove := eventTopic("AddedBlackList(address)"), eventTopic("RemovedBlackList(address)")
	checkLogs := func(id string, logs []replay.ReceiptLog) {
		for _, log := range logs {
			if log.Address != hex.EncodeToString(token.Hash()) || len(log.Topics) == 0 {
				continue
			}
			topic := log.Topics[0]
			if adminTopics[topic] || (topic == add || topic == remove) && (len(log.Topics) != 2 || log.Topics[1] == abiAddress(sender)) {
				t.Fatalf("unmodeled intervening token change %s", id)
			}
		}
	}
	for j, p := range h.Prior {
		b, err := p.Block.Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Block.Check(b); err != nil {
			t.Fatal(err)
		}
		if p.Block.Number != f.Block.Number-3+int64(j) || len(b.Transactions) != len(p.Infos) ||
			j > 0 && h.Prior[j-1].Block.BlockID != p.Block.ParentHash || j == 2 && p.Block.BlockID != f.Block.ParentHash {
			t.Fatal("missing contiguous historical receipts")
		}
		for i, tx := range b.Transactions {
			rows++
			r := p.Infos[i]
			if r.BlockNumber != p.Block.Number || r.BlockTimeStamp != p.Block.Timestamp || r.ID != p.Block.Transactions[i].TxID || r.ID != hex.EncodeToString(actuator.TxID(tx)) {
				t.Fatalf("wrong receipt at %d:%d", p.Block.Number, i)
			}
			vm := false
			for _, c := range tx.GetRawData().GetContract() {
				vm = vm || c.GetType() == core.Transaction_Contract_CreateSmartContract || c.GetType() == core.Transaction_Contract_TriggerSmartContract
			}
			if vm != (r.Receipt.Result != "") || vm && (len(tx.Ret) != 1 || tx.Ret[0].GetContractRet().String() != r.Receipt.Result) {
				t.Fatalf("receipt/committed result changed at %d:%d", p.Block.Number, i)
			}
			if r.ID == id {
				if observed || j != 0 || i != 137 || r.Receipt.Result != "SUCCESS" || len(r.Log) != 1 || len(tx.RawData.Contract) != 1 {
					t.Fatal("not the independent predecessor")
				}
				var c core.TriggerSmartContract
				if tx.RawData.Contract[0].Parameter.UnmarshalTo(&c) != nil || !bytes.Equal(c.GetOwnerAddress(), sender.Bytes()) || !bytes.Equal(c.GetContractAddress(), token.Bytes()) || c.CallValue != 0 || len(c.Data) != 68 || hex.EncodeToString(c.Data[:4]) != "a9059cbb" {
					t.Fatal("not a signed direct transfer by the tracked sender")
				}
				l := r.Log[0]
				recv, err := address.FromHash(c.Data[16:36])
				if err != nil || l.Address != hex.EncodeToString(token.Hash()) || !slices.Equal(l.Topics, []string{eventTopic("Transfer(address,address,uint256)"), abiAddress(sender), abiAddress(recv)}) || l.Data != hex.EncodeToString(c.Data[36:]) {
					t.Fatal("predecessor receipt disagrees with signed calldata")
				}
				skey := func(a address.Address) string {
					var k [64]byte
					copy(k[12:32], a.Hash())
					return hex.EncodeToString(crypto.Keccak256(k[:]))
				}
				balance := new(big.Int).Add(new(big.Int).SetBytes(c.Data[36:]), big.NewInt(1))
				for _, flag := range []int64{0, 1} {
					s := map[string]string{skey(sender): fmt.Sprintf("%064x", balance), blacklistSlot(sender): word256(flag)}
					w := World{Version: p.Block.Version, Block: Block{Number: p.Block.Number, Timestamp: p.Block.Timestamp, Witness: p.Block.WitnessAddress}, DynamicProps: DynamicProps{EnergyFee: 100}, Accounts: map[string]Account{sender.Hex(): {Balance: tx.RawData.FeeLimit}, token.Hex(): {Code: code, Storage: s}}}
					got, err := Execute(w, Tx{Type: "TriggerSmartContract", Owner: sender.Hex(), Contract: token.Hex(), Data: hex.EncodeToString(c.Data), FeeLimit: tx.RawData.FeeLimit, TxID: id})
					if err != nil || flag == 0 && (got.Result != "SUCCESS" || len(got.Logs) != 1) || flag == 1 && (got.Result != "REVERT" || len(got.Logs) != 0 || storageSlotCount(got.StorageWrites) != 0) {
						t.Fatalf("predecessor blacklist control %d: %s, %v", flag, got.Result, err)
					}
				}
				observed = true
			}
			if observed {
				checkLogs(r.ID, r.Log)
			}
		}
	}
	if !observed {
		t.Fatal("missing predecessor transaction")
	}
	current, _, err := f.ResolvedReceipts()
	if err != nil {
		t.Fatal(err)
	}
	for id, r := range current {
		checkLogs(id, r.Logs)
	}
	t.Logf("bound %d receipts across three preceding blocks; no intervening admin/sender blacklist update through the target", rows)
}
