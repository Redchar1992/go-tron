package vmoracle

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

type membershipEvidence struct {
	RPC     string
	Follows []struct {
		Owner  string
		Tx     replay.TxFixture
		Header replay.BlockFixture
		Info   historyInfo
	}
	Ranges []struct {
		Filter struct {
			FromBlock, ToBlock, Address string
			Topics                      [][]string
		}
		Logs []struct {
			BlockNumber, BlockTimestamp, TransactionHash, Address string
			Topics                                                []string
			Removed                                               *bool
		}
	}
}

// A later successful *signed* transfer exercises the blacklist guard in the deployed
// runtime. No intervening add/remove event => the target did not need to succeed for
// us to reconstruct its sender flag. The native receipt is corroborated by the day's
// independent eth_getLogs ledger (not the target transaction's return or logs).
func checkMembership(t *testing.T, dir, manifestSHA string, f *replay.ContractBlockFixture, h historyData, cases []liquidCase, m membershipEvidence) {
	t.Helper()
	const manifest = "contract_block_liquid_holders"
	raw, err := os.ReadFile(filepath.Join(dir, manifest+".json"))
	var meta struct{ CSVSHA256 string }
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != manifestSHA || json.Unmarshal(raw, &meta) != nil {
		t.Fatal("unbound liquid holder ledger", err)
	}
	file, err := os.Open(filepath.Join(dir, manifest+".csv.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	raw, err = io.ReadAll(io.LimitReader(z, 1<<20))
	if err != nil || len(raw) >= 1<<20 || fmt.Sprintf("%x", sha256.Sum256(raw)) != meta.CSVSHA256 {
		t.Fatal("unbound liquid Transfer rows")
	}
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) < 2 || len(rows[0]) != 9 {
		t.Fatal("malformed independent log ledger", err)
	}

	if m.RPC != "https://api.trongrid.io/jsonrpc" || len(m.Follows) != len(cases) {
		t.Fatal("missing independent sender guard interval")
	}
	want := map[string]bool{}
	for _, c := range cases {
		want[c.Owner] = true
	}
	last := f.Block.Number
	for _, w := range m.Follows {
		if !want[w.Owner] {
			t.Fatal("duplicate/untracked follow-up")
		}
		delete(want, w.Owner)
		historicalHeader(t, w.Header)
		r := w.Info
		tx, err := w.Tx.BuildTx()
		if err != nil || len(tx.GetRawData().GetContract()) != 1 || len(tx.Signature) != 1 || hex.EncodeToString(actuator.TxID(tx)) != w.Tx.TxID ||
			r.ID != w.Tx.TxID || r.BlockNumber <= f.Block.Number || r.BlockNumber > f.Block.Number+30000 ||
			r.BlockNumber != w.Header.Number || r.BlockTimeStamp != w.Header.Timestamp || r.Receipt.Result != "SUCCESS" || len(r.Log) != 1 {
			t.Fatal("unbound independent signed transaction", err)
		}
		c := tx.RawData.Contract[0]
		var op core.TriggerSmartContract
		if c.GetType() != core.Transaction_Contract_TriggerSmartContract || c.Parameter.UnmarshalTo(&op) != nil || !crypto.VerifyTransactionSignature(actuator.TxID(tx), tx.Signature[0], op.OwnerAddress) ||
			hex.EncodeToString(op.OwnerAddress) != w.Owner || hex.EncodeToString(op.ContractAddress) != historicalUSDT || op.CallValue != 0 || op.CallTokenValue != 0 || len(op.Data) != 68 || hex.EncodeToString(op.Data[:4]) != "a9059cbb" {
			t.Fatal("later transaction does not exercise the same sender guard")
		}
		from, to, amount := w.Owner[2:], hex.EncodeToString(op.Data[16:36]), new(big.Int).SetBytes(op.Data[36:])
		if r.Log[0].Address != historicalUSDT[2:] || !slices.Equal(r.Log[0].Topics, []string{eventTopic("Transfer(address,address,uint256)"), fmt.Sprintf("%064s", from), fmt.Sprintf("%064s", to)}) || r.Log[0].Data != hex.EncodeToString(op.Data[36:]) {
			t.Fatal("later receipt does not confirm signed transfer")
		}
		matches := 0
		for _, row := range rows[1:] {
			if row[5] == r.ID && row[0] == fmt.Sprint(r.BlockNumber) && row[1] == fmt.Sprint(r.BlockTimeStamp/1000) && row[2] == w.Header.BlockID &&
				row[6] == from && row[7] == to && row[8] == amount.String() {
				matches++
			}
		}
		if matches != 1 {
			t.Fatal("future receipt not corroborated by independent holder ledger")
		}
		last = max(last, r.BlockNumber)
	}
	if len(want) != 0 || len(m.Ranges) < 2 {
		t.Fatal("missing guard interval or positive control")
	}
	topics := []string{"0x" + eventTopic("AddedBlackList(address)"), "0x" + eventTopic("RemovedBlackList(address)")}
	next := f.Block.Number
	for i, r := range m.Ranges {
		start, end := next, min(next+1499, last)
		if i == 0 {
			start, end = h.ControlReceipt.BlockNumber, h.ControlReceipt.BlockNumber
		}
		if end < start || r.Filter.Address != "0x"+historicalUSDT[2:] || r.Filter.FromBlock != fmt.Sprintf("0x%x", start) || r.Filter.ToBlock != fmt.Sprintf("0x%x", end) ||
			len(r.Filter.Topics) != 1 || !slices.Equal(r.Filter.Topics[0], topics) || r.Logs == nil {
			t.Fatal("incomplete/changed membership filter")
		}
		if i != 0 {
			if len(r.Logs) != 0 {
				t.Fatal("intervening blacklist transition; guard not established")
			}
			next = end + 1
			continue
		}
		positive, _ := address.FromBase58(blacklistPositive)
		hits := 0
		for _, entry := range r.Logs {
			if entry.Address != r.Filter.Address || entry.BlockNumber != r.Filter.FromBlock || entry.Removed == nil || *entry.Removed || len(entry.Topics) != 2 || !slices.Contains(topics, entry.Topics[0]) {
				t.Fatal("unexpected positive-control log")
			}
			if entry.TransactionHash == "0x"+h.ControlReceipt.ID && entry.BlockTimestamp == fmt.Sprintf("0x%x", h.ControlReceipt.BlockTimeStamp/1000) && slices.Equal(entry.Topics, []string{topics[0], "0x" + abiAddress(positive)}) {
				hits++
			}
		}
		if hits != 1 {
			t.Fatal("same membership query does not reproduce the known historical positive")
		}
	}
	if next != last+1 {
		t.Fatal("membership history stops before independent transfer")
	}
}
