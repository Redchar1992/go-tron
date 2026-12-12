package vmoracle

import (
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

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

// The account-history endpoint must expose events older than this UTC
// day with the same filter and indicate continuation for a full page.
type lifetimeControl struct {
	Query    string
	PageSize int
	HasNext  bool
	First    struct {
		TxID      string `json:"transaction_id"`
		Timestamp int64  `json:"block_timestamp"`
		Token     struct {
			Address  string
			Decimals int
		} `json:"token_info"`
		From, To, Value, Type string
	}
	Info   historyInfo
	Header replay.BlockFixture
}

func checkLifetimeControl(t *testing.T, c *lifetimeControl, owner string, timestamp int64) {
	t.Helper()
	if c == nil {
		t.Fatal("missing positive index control")
	}
	day := timestamp / 86400000 * 86400000
	first, receipt := c.First, c.Info
	from, e := address.FromBase58(first.From)
	to, err := address.FromBase58(first.To)
	query := fmt.Sprintf("https://api.trongrid.io/v1/accounts/%s/transactions/trc20?only_confirmed=true&contract_address=%s&min_timestamp=0&max_timestamp=%d&order_by=block_timestamp%%2Casc&limit=5", first.To, tether58, day+86400000-1)
	amount, ok := new(big.Int).SetString(first.Value, 10)
	if e != nil || err != nil || to.Hex() != owner || !ok || amount.Sign() <= 0 || amount.BitLen() > 256 || first.Type != "Transfer" ||
		c.Query != query || c.PageSize != 5 || !c.HasNext || first.Timestamp >= day || first.Token.Address != tether58 || first.Token.Decimals != 6 ||
		first.TxID != "25881e4c610474978a4379a2ff50af520d2c50f0daa7c7feabf56cf75a4da712" ||
		receipt.ID != first.TxID || receipt.BlockNumber != c.Header.Number || receipt.BlockTimeStamp != first.Timestamp || c.Header.Timestamp != first.Timestamp ||
		receipt.Receipt.Result != "SUCCESS" || len(receipt.Log) != 1 {
		t.Fatal("invalid historical account index control")
	}
	historicalHeader(t, c.Header)
	event := receipt.Log[0]
	if event.Address != historicalUSDT[2:] || !slices.Equal(event.Topics, []string{eventTopic("Transfer(address,address,uint256)"), abiAddress(from), abiAddress(to)}) || event.Data != fmt.Sprintf("%064x", amount) {
		t.Fatal("historical account index and independent transfer log disagree")
	}
}

type guardTransfer struct {
	Owner  string
	Tx     replay.TxFixture
	Header replay.BlockFixture
	Info   historyInfo
}

type membershipEvidence struct {
	RPC               string
	Follows, Precedes []guardTransfer
	Ranges            []struct {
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

// An independent successful *signed* transfer exercises the blacklist guard in the deployed
// runtime. No intervening add/remove event => the target did not need to succeed for
// us to reconstruct its sender flag. The native receipt is corroborated by the day's
// independent eth_getLogs ledger (not the target transaction's return or logs).
func checkMembership(t *testing.T, dir, manifest, manifestSHA string, f *replay.ContractBlockFixture, h historyData, cases []liquidCase, m membershipEvidence) {
	t.Helper()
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
	active := manifest == "contract_block_active_holders"
	dual := manifest == "contract_block_dual_holders"
	singles := manifest == "contract_block_singles_holders"
	preceding := dual || active || singles || manifest == "contract_block_ordered_holders"
	transfers := m.Follows
	if preceding {
		transfers = m.Precedes
	}
	if m.RPC != "https://api.trongrid.io/jsonrpc" || len(transfers) != len(cases) || len(m.Follows)+len(m.Precedes) != len(cases) {
		t.Fatal("missing independent sender guard interval")
	}
	// Stream the busy-day CSV, hashing all rows but retaining only the
	// independent guard transactions. Refuse truncated input and extra hits.
	limit := int64(16 << 20)
	if active {
		limit = 64 << 20
	}
	input := &io.LimitedReader{R: z, N: limit}
	digest := sha256.New()
	reader := csv.NewReader(io.TeeReader(input, digest))
	reader.FieldsPerRecord = 9
	reader.ReuseRecord = true
	header, err := reader.Read()
	if err != nil || !slices.Equal(header, []string{"height", "timestampSeconds", "blockID", "transactionIndex", "logIndex", "txID", "from", "to", "rawAmount"}) {
		t.Fatal("malformed independent log ledger", err)
	}
	matches := make(map[string][]string)
	for _, w := range transfers {
		matches[w.Tx.TxID] = nil
	}
	for {
		row, e := reader.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal("unreadable independent log", e)
		}
		if prior, need := matches[row[5]]; need {
			if prior != nil {
				t.Fatal("duplicate independent transfer")
			}
			matches[row[5]] = slices.Clone(row)
		}
	}
	if input.N == 0 || hex.EncodeToString(digest.Sum(nil)) != meta.CSVSHA256 {
		t.Fatal("unbound or oversized liquid Transfer rows")
	}
	want := map[string]bool{}
	for _, c := range cases {
		want[c.Owner] = true
	}
	first, last := f.Block.Number, f.Block.Number
	for _, w := range transfers {
		if !want[w.Owner] {
			t.Fatal("duplicate/untracked follow-up")
		}
		delete(want, w.Owner)
		historicalHeader(t, w.Header)
		r := w.Info
		tx, err := w.Tx.BuildTx()
		if err != nil || len(tx.GetRawData().GetContract()) != 1 || hex.EncodeToString(actuator.TxID(tx)) != w.Tx.TxID ||
			r.ID != w.Tx.TxID || r.BlockNumber == f.Block.Number || (r.BlockNumber < f.Block.Number) != preceding ||
			r.BlockNumber != w.Header.Number || r.BlockTimeStamp != w.Header.Timestamp || r.Receipt.Result != "SUCCESS" || len(r.Log) != 1 {
			t.Fatal("unbound independent signed transaction", err)
		}
		c := tx.RawData.Contract[0]
		var op core.TriggerSmartContract
		if c.GetType() != core.Transaction_Contract_TriggerSmartContract || c.Parameter.UnmarshalTo(&op) != nil || !transferSignaturesMatch(tx, op.OwnerAddress, dual) ||
			hex.EncodeToString(op.OwnerAddress) != w.Owner || hex.EncodeToString(op.ContractAddress) != historicalUSDT || op.CallValue != 0 || op.CallTokenValue != 0 || len(op.Data) != 68 || hex.EncodeToString(op.Data[:4]) != "a9059cbb" {
			t.Fatal("independent transaction does not exercise the same sender guard")
		}
		if dual {
			prior := parentDualTransfer(t, f, h)
			if w.Header.BlockID != f.Block.ParentHash || !proto.Equal(tx, prior) {
				t.Fatal("independent two-signature transfer differs from parent body")
			}
		}
		from, to, amount := w.Owner[2:], hex.EncodeToString(op.Data[16:36]), new(big.Int).SetBytes(op.Data[36:])
		if r.Log[0].Address != historicalUSDT[2:] || !slices.Equal(r.Log[0].Topics, []string{eventTopic("Transfer(address,address,uint256)"), fmt.Sprintf("%064s", from), fmt.Sprintf("%064s", to)}) || r.Log[0].Data != hex.EncodeToString(op.Data[36:]) {
			t.Fatal("independent receipt does not confirm signed transfer")
		}
		row := matches[r.ID]
		if row == nil || row[0] != fmt.Sprint(r.BlockNumber) || row[1] != fmt.Sprint(r.BlockTimeStamp/1000) ||
			row[2] != w.Header.BlockID || row[6] != from || row[7] != to || row[8] != amount.String() {
			t.Fatal("independent receipt not corroborated by independent holder ledger")
		}
		first = min(first, r.BlockNumber)
		last = max(last, r.BlockNumber)
	}
	if active || dual || singles {
		// The earlier ordered cohort already bounds the entire interval.
		// Its first block must be at least as old as every new guard transfer.
		const lower = 86494958
		if first < lower {
			t.Fatal("caller precedes covered blacklist interval")
		}
		first = lower
	}
	if len(want) != 0 || len(m.Ranges) < 2 || last-first > 30000 {
		t.Fatal("missing guard interval or positive control")
	}
	topics := []string{"0x" + eventTopic("AddedBlackList(address)"), "0x" + eventTopic("RemovedBlackList(address)")}
	next := first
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
