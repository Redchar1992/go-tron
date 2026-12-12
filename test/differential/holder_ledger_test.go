package differential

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
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

type ledgerRange struct{ FromBlock, ToBlock, FromCount, ToCount int64 }
type ledgerAnchor struct {
	Number, Timestamp int64
	BlockID           string
}
type indexedTransfer struct {
	TxID, Sender, Recipient, Amount string
	Timestamp                       int64
}
type holderHistory struct {
	Query     string
	PageSize  *int
	HasNext   *bool
	Transfers []indexedTransfer
}

type holderStatement struct {
	Address, Hex, Opening, Closing, Source, Parent string
	FirstDay, BeforeTarget                         *holderHistory
}

func (p *holderHistory) closed(holder, token string, through int64) bool {
	url := fmt.Sprintf("https://api.trongrid.io/v1/accounts/%s/transactions/trc20?only_confirmed=true&contract_address=%s&min_timestamp=0&max_timestamp=%d&order_by=block_timestamp%%2Casc&limit=5", holder, token, through)
	return p != nil && p.Query == url && p.HasNext != nil && !*p.HasNext && p.PageSize != nil && *p.PageSize == len(p.Transfers) &&
		len(p.Transfers) > 0 && len(p.Transfers) < 5
}

// A second closed response stops before the target. Match the complete
// ordered prefix, not merely the net amount at the end of the day.
func (s holderStatement) matchesPrefix(token string, targetMS int64) bool {
	if s.FirstDay == nil || !s.BeforeTarget.closed(s.Address, token, targetMS-1) {
		return false
	}
	var prior []indexedTransfer
	for _, tr := range s.FirstDay.Transfers {
		if tr.Timestamp < targetMS {
			prior = append(prior, tr)
		}
	}
	return slices.Equal(s.BeforeTarget.Transfers, prior)
}

type ledgerEventCheck struct {
	Name, Source string
	Count        *int
	HasNext      *bool
	TxIDs        []string
}

type holderLedger struct {
	NonTransferChecks             []ledgerEventCheck
	SchemaVersion, Rows           int
	RPC, Token, Topic0, CSVSHA256 string
	DayStart                      int64
	Anchors                       []ledgerAnchor
	Holders                       []holderStatement
	Ranges                        []ledgerRange
	IncomingRanges                []ledgerRange
	WindowEvidence, WindowSHA256  string
}

func uintAmount(t *testing.T, s string) *big.Int {
	t.Helper()
	v, ok := new(big.Int).SetString(s, 10)
	if !ok || v.Sign() < 0 || v.BitLen() > 256 || v.String() != s {
		t.Fatalf("invalid decimal uint256 %q", s)
	}
	return v
}

func holderSlot(a address.Address) string {
	var key [64]byte // mapping(address => uint256) at slot zero
	copy(key[12:32], a.Hash())
	return hex.EncodeToString(crypto.Keccak256(key[:]))
}

type holderTransfer struct {
	txIndex                int
	txID, from, to, amount string
}

// The second source is the full block's TransactionInfo, not the log projection.
// Use the ordinal across ALL logs, not the index within one transaction.
func confirmedTransfers(t *testing.T, f *replay.ContractBlockFixture, receipts map[string]replay.Receipt, token address.Address, topic string, holders map[string]string) map[int64]holderTransfer {
	t.Helper()
	out := map[int64]holderTransfer{}
	var pos int64
	for i, tf := range f.Block.Transactions {
		for _, l := range receipts[tf.TxID].Logs {
			at := pos
			pos++
			if l.Address != hex.EncodeToString(token.Hash()) || len(l.Topics) == 0 || l.Topics[0] != topic {
				continue
			}
			if len(l.Topics) != 3 || len(l.Topics[1]) != 64 || len(l.Topics[2]) != 64 {
				t.Fatal("malformed Transfer topics")
			}
			from, to := l.Topics[1][24:], l.Topics[2][24:]
			if holders[from] == "" && holders[to] == "" {
				continue
			}
			amount, ok := new(big.Int).SetString(l.Data, 16)
			if !ok || len(l.Data) != 64 {
				t.Fatal("malformed Transfer amount")
			}
			tx, err := tf.BuildTx()
			if err != nil {
				t.Fatal(err)
			}
			es := tx.GetRawData().GetContract()
			var call core.TriggerSmartContract
			if len(es) != 1 || es[0].GetType() != core.Transaction_Contract_TriggerSmartContract || es[0].GetParameter().UnmarshalTo(&call) != nil {
				t.Fatal("not a direct token call")
			}
			data := call.GetData()
			if !bytes.Equal(call.GetContractAddress(), token.Bytes()) || hex.EncodeToString(call.GetOwnerAddress()) != "41"+from || call.GetCallValue() != 0 ||
				len(data) != 68 || hex.EncodeToString(data[:4]) != "a9059cbb" || !bytes.Equal(data[4:15], make([]byte, 11)) || (data[15] != 0 && data[15] != address.Prefix) || hex.EncodeToString(data[16:36]) != to || hex.EncodeToString(data[36:]) != l.Data {
				t.Fatalf("signed transaction %d disagrees with Transfer", i)
			}
			out[at] = holderTransfer{i, tf.TxID, from, to, amount.String()}
		}
	}
	return out
}

// Each cohort includes every target Transfer touching any of its holders, including
// indirect calls. The two daily closes and per-call writes never come from a VM run.
var orderedTransfers = []int{30, 254, 270, 272, 295, 316, 317, 354, 355, 356, 357, 359, 361, 377, 380, 381, 382, 387, 388, 389, 396, 398, 401, 402, 403, 404, 407, 409, 410}

var activeTransfers = []int{10, 31, 32, 40, 41, 68, 74, 77, 93, 99, 315, 347, 444, 461, 468, 472, 501}

var dualTransfers = []int{55, 114, 156, 232, 400, 499, 555}

func TestMainnetContractBlockHolderLedger(t *testing.T) {
	t.Run("conditional shared recipient", func(t *testing.T) { checkHolderLedger(t, "contract_block_sweeps_holders", sweepIndices) })
	t.Run("independent single payers", func(t *testing.T) { checkHolderLedger(t, "contract_block_singles_holders", singleTransfers) })
	t.Run("two signatures", func(t *testing.T) { checkHolderLedger(t, "contract_block_dual_holders", dualTransfers) })
	t.Run("high activity", func(t *testing.T) { checkHolderLedger(t, "contract_block_active_holders", activeTransfers) })
	t.Run("ordered liquid callers", func(t *testing.T) { checkHolderLedger(t, "contract_block_ordered_holders", orderedTransfers) })
	t.Run("shared sender", func(t *testing.T) { checkHolderLedger(t, "contract_block_holders", []int{1, 54, 97}) })
	t.Run("liquid callers", func(t *testing.T) { checkHolderLedger(t, "contract_block_liquid_holders", []int{5, 6}) })
}

func checkHolderLedger(t *testing.T, basename string, wantIndices []int) {
	t.Helper()
	const day = 86400
	f, err := replay.LoadContractBlock("testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/" + basename + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var m holderLedger
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	topic := hex.EncodeToString(crypto.Keccak256([]byte("Transfer(address,address,uint256)")))
	holderCount, firstDayCount := 4, 0
	if basename == "contract_block_ordered_holders" {
		holderCount, firstDayCount = 27, 6
	}
	sweeps := basename == "contract_block_sweeps_holders"
	if sweeps {
		holderCount = 63
		if len(m.Ranges) != 30 || len(m.IncomingRanges) != 0 || m.WindowEvidence != "contract_block_sweeps_window.json.gz" || len(m.WindowSHA256) != 64 {
			t.Fatal("incomplete sweep window")
		}
	}
	dual := basename == "contract_block_dual_holders"
	singles := basename == "contract_block_singles_holders"
	if dual || singles {
		holderCount = 8
		if singles {
			holderCount, firstDayCount = 24, 1
		}
		window := strings.TrimSuffix(basename, "_holders") + "_window.json.gz"
		if len(m.Ranges) != 6 || len(m.IncomingRanges) != 0 || m.WindowEvidence != window || len(m.WindowSHA256) != 64 {
			t.Fatalf("incomplete ledger coverage for %s", basename)
		}
	}
	active := basename == "contract_block_active_holders"
	if active {
		holderCount, firstDayCount = 24, 4
		if len(m.Ranges) != 20 || len(m.IncomingRanges) != 7 || m.WindowEvidence != "contract_block_active_window.json.gz" || len(m.WindowSHA256) != 64 {
			t.Fatal("incomplete independent high-activity coverage")
		}
	}
	if m.SchemaVersion != 1 || f.PreState == nil || f.ParentHeader == nil || len(m.Anchors) != 4 || len(m.Holders) != holderCount || len(m.Ranges) == 0 || m.Topic0 != topic || m.RPC != "https://api.trongrid.io/jsonrpc" {
		t.Fatal("missing ledger metadata")
	}
	first, p, h, last := m.Anchors[0], m.Anchors[1], m.Anchors[2], m.Anchors[3]
	if m.DayStart != f.Block.Timestamp/(1000*day)*day || first.Timestamp >= m.DayStart || last.Timestamp < m.DayStart+day || first.Number >= p.Number || last.Number <= h.Number ||
		p.Number != f.Block.Number-1 || p.BlockID != f.Block.ParentHash || p.Timestamp*1000 != f.ParentHeader.Timestamp ||
		h.Number != f.Block.Number || h.BlockID != f.Block.BlockID || h.Timestamp*1000 != f.Block.Timestamp {
		t.Fatal("wrong UTC day or fork anchors")
	}
	token, err := address.FromBase58(m.Token)
	if err != nil {
		t.Fatal(err)
	}
	// A closed lifetime page must contain exactly the holder's whole
	// Transfer multiset. Do not default an absent previous close to zero.
	parents := map[string]string{}
	initial := map[string]map[indexedTransfer]int{}
	slots := map[string]string{}
	bal := map[string]*big.Int{}
	for _, s := range m.Holders {
		a, err := address.FromBase58(s.Address)
		wantSource := fmt.Sprintf("https://apilist.tronscanapi.com/api/account/holderToken/asset/changeBalance?accountAddress=%s&tokenAddress=%s&endTime=%d", s.Address, m.Token, (m.DayStart+day)*1000-1)
		if err != nil || a.Hex() != s.Hex || s.Source != wantSource {
			t.Fatalf("invalid holder statement %s", s.Address)
		}
		key := hex.EncodeToString(a.Hash())
		if slots[key] != "" {
			t.Fatal("duplicate ledger holder")
		}
		if (singles && s.FirstDay != nil) != (s.BeforeTarget != nil) {
			t.Fatal("unexpected or missing pre-target history")
		}
		if p := s.FirstDay; p != nil {
			if s.Opening != "0" || !p.closed(s.Address, m.Token, (m.DayStart+day)*1000-1) || (singles && !s.matchesPrefix(m.Token, f.Block.Timestamp)) {
				t.Fatal("unproven first-day opening")
			}
			initial[key] = map[indexedTransfer]int{}
			prev := m.DayStart * 1000
			for _, v := range p.Transfers {
				if v.Timestamp < prev || v.Timestamp >= (m.DayStart+day)*1000 || v.Timestamp%1000 != 0 || (v.Sender != s.Hex && v.Recipient != s.Hex) {
					t.Fatal("invalid first-day transfer")
				}
				prev = v.Timestamp
				initial[key][v]++
			}
		}
		slots[key], bal[key] = holderSlot(a), uintAmount(t, s.Opening)
		if sweeps {
			parents[key] = fmt.Sprintf("%064x", uintAmount(t, s.Parent))
		} else if s.Parent != "" {
			t.Fatal("unexpected parent override")
		}
	}
	if len(initial) != firstDayCount {
		t.Fatalf("incorrect first-day proof count: %d", len(initial))
	}
	next := first.Number
	for _, r := range m.Ranges {
		if r.FromBlock != next || r.ToBlock < r.FromBlock || r.ToBlock-r.FromBlock >= 5000 || r.FromCount < 0 || r.ToCount < 0 ||
			sweeps && (r.ToBlock != min(last.Number, next+999) || r.FromCount >= 10000 || r.ToCount >= 10000) ||
			active && (r.ToBlock != min(last.Number, next+1499) || r.FromCount >= 10000) ||
			(dual || singles) && (r.ToBlock != min(last.Number, next+4999) || r.FromCount >= 10000 || r.ToCount >= 10000) {
			t.Fatal("incomplete ledger range")
		}
		next = r.ToBlock + 1
	}
	if next != last.Number+1 {
		t.Fatal("truncated ledger window")
	}
	receipts, cov, err := f.ResolvedReceipts()
	if err != nil || cov == nil || cov.Transactions != len(f.Block.Transactions) {
		t.Fatalf("no complete receipt archive: %v", err)
	}
	// Confirm four potentially balance-changing/migration events were absent
	// during the full UTC day. An empty API across all queries proves nothing:
	// the positive control must match two actual Transfer receipts in this block.
	events := []string{"Transfer", "DestroyedBlackFunds", "Issue", "Redeem", "Deprecate"}
	if len(m.NonTransferChecks) != len(events) {
		t.Fatal("missing non-transfer balance checks")
	}
	for i, c := range m.NonTransferChecks {
		start, end, limit := m.DayStart*1000, (m.DayStart+day)*1000-1, 200
		if i == 0 {
			start, end, limit = f.Block.Timestamp, f.Block.Timestamp, 2
		}
		wantURL := fmt.Sprintf("https://api.trongrid.io/v1/contracts/%s/events?only_confirmed=true&event_name=%s&min_block_timestamp=%d&max_block_timestamp=%d&limit=%d&order_by=block_timestamp%%2Casc", m.Token, events[i], start, end, limit)
		if c.Name != events[i] || c.Source != wantURL || c.Count == nil || c.HasNext == nil || c.TxIDs == nil || *c.Count != len(c.TxIDs) {
			t.Fatalf("missing named event evidence %s", events[i])
		}
		if i != 0 {
			if *c.Count != 0 || *c.HasNext {
				t.Fatalf("unmodeled %s or incomplete result page", c.Name)
			}
			continue
		}
		if !slices.Equal(c.TxIDs, []string{f.Block.Transactions[1].TxID, f.Block.Transactions[3].TxID}) {
			t.Fatal("positive historical event control missing")
		}
		for _, id := range c.TxIDs {
			logs := receipts[id].Logs
			if len(logs) != 1 || logs[0].Address != hex.EncodeToString(token.Hash()) || len(logs[0].Topics) != 3 || logs[0].Topics[0] != topic {
				t.Fatal("positive control not confirmed in receipt archive")
			}
		}
	}
	touches := confirmedTransfers(t, f, receipts, token, topic, slots)
	file, err := os.Open("testdata/" + basename + ".csv.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	digest := sha256.New()
	rows := csv.NewReader(io.TeeReader(z, digest))
	head, err := rows.Read()
	if err != nil || strings.Join(head, ",") != "height,timestampSeconds,blockID,transactionIndex,logIndex,txID,from,to,rawAmount" {
		t.Fatal("wrong capture schema")
	}
	numeric := func(s string) int64 {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			t.Fatalf("invalid ordinal: %q", s)
		}
		return n
	}
	hexLen := func(s string, n int) bool {
		b, e := hex.DecodeString(s)
		return e == nil && len(b) == n && hex.EncodeToString(b) == s
	}
	count, part := 0, 0
	var prevH, prevTS, prevTx, prevPos int64
	var prevBlock string
	rangeCounts := make([][2]int64, len(m.Ranges))
	var indices []int
	var overlap []windowEvent
	for {
		row, err := rows.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		count++
		n, ts, bid, ti, li := numeric(row[0]), numeric(row[1]), row[2], numeric(row[3]), numeric(row[4])
		from, to := row[6], row[7]
		amount := uintAmount(t, row[8])
		if !hexLen(bid, 32) || !strings.HasPrefix(bid, fmt.Sprintf("%016x", n)) || !hexLen(row[5], 32) || !hexLen(from, 20) || !hexLen(to, 20) ||
			n < first.Number || n > last.Number || ts < first.Timestamp || ts > last.Timestamp || n < prevH || (n == prevH && (li <= prevPos || ti < prevTx || ts != prevTS || bid != prevBlock)) || (n > prevH && ts <= prevTS) {
			t.Fatalf("wrong block/time/order at row %d", count)
		}
		prevH, prevTS, prevBlock, prevTx, prevPos = n, ts, bid, ti, li
		for n > m.Ranges[part].ToBlock {
			part++
		}
		if slots[from] != "" {
			rangeCounts[part][0]++
		}
		if slots[to] != "" {
			rangeCounts[part][1]++
		}
		if slots[from] == "" && slots[to] == "" {
			t.Fatal("unrelated Transfer in holder ledger")
		}
		if (active || dual || singles || sweeps) && activeWindowStart <= n && n <= activeWindowEnd {
			overlap = append(overlap, windowEvent{n, ts, bid, ti, row[5], from, to, row[8]})
		}
		if ts < m.DayStart+day {
			for _, a := range []string{from, to} {
				if outstanding := initial[a]; outstanding != nil {
					event := indexedTransfer{row[5], "41" + from, "41" + to, row[8], ts * 1000}
					if outstanding[event] <= 0 {
						t.Fatal("earlier or unindexed first-day transfer")
					}
					outstanding[event]--
					if outstanding[event] == 0 {
						delete(outstanding, event)
					}
				}
				if from == to {
					break
				}
			}
		}
		if ts < m.DayStart || ts >= m.DayStart+day {
			continue
		}
		if n == h.Number && len(indices) == 0 {
			for key, slot := range slots {
				got, known := f.PreState.Accounts[token.Hex()].Storage[slot]
				if sweeps {
					if known {
						t.Fatal("conditional input in ordinary prestate")
					}
					got, known = parents[key]
				}
				if !known || got != fmt.Sprintf("%064x", bal[key]) {
					t.Fatalf("parent balance %s: got %q, want %d", key, got, bal[key])
				}
			}
		}
		if v := bal[from]; v != nil {
			v.Sub(v, amount)
		}
		if v := bal[to]; v != nil {
			v.Add(v, amount)
		}
		for _, v := range bal {
			if v.Sign() < 0 || v.BitLen() > 256 {
				t.Fatal("uint256 ledger out of range")
			}
		}
		if n == h.Number {
			want, ok := touches[li]
			if !ok || bid != h.BlockID || ts != h.Timestamp || want != (holderTransfer{int(ti), row[5], from, to, row[8]}) || bal[from] == nil || bal[to] == nil {
				t.Fatalf("unmatched confirmed log %d", li)
			}
			delete(touches, li)
			writes := receipts[want.txID].StorageWrites
			if len(writes) != 1 || len(writes[token.Hex()]) != 2 || writes[token.Hex()][slots[from]] != fmt.Sprintf("%064x", bal[from]) || writes[token.Hex()][slots[to]] != fmt.Sprintf("%064x", bal[to]) {
				t.Fatalf("transfer %d: expected sender/recipient writes absent or incorrect", ti)
			}
			if slices.Contains(f.Scope.ContractTxIDs, want.txID) == sweeps {
				t.Fatalf("wrong ordinary scope for holder transfer %d", ti)
			}
			indices = append(indices, int(ti))
		}
	}
	for i, r := range m.Ranges {
		if rangeCounts[i] != [2]int64{r.FromCount, r.ToCount} {
			t.Fatalf("log coverage mismatch at %d", r.FromBlock)
		}
	}
	if active {
		// Check the independent inbound query counts before deduplication.
		// Each closed 4,500-block window covers up to three outbound windows.
		for i, r := range m.IncomingRanges {
			lo := first.Number + int64(i)*4500
			var hits int64
			for _, pair := range rangeCounts[i*3 : min(i*3+3, len(rangeCounts))] {
				hits += pair[1]
			}
			if r.FromBlock != lo || r.ToBlock != min(last.Number, lo+4499) || r.ToCount >= 10000 || r.ToCount != hits {
				t.Fatal("unbound incoming window", i)
			}
		}
		checkActiveWindow(t, f, &m, overlap, 7175)
	} else if dual {
		checkActiveWindow(t, f, &m, overlap, 29)
	} else if singles {
		checkActiveWindow(t, f, &m, overlap, 550)
	} else if sweeps {
		checkActiveWindow(t, f, &m, overlap, 9508)
	}
	for _, missing := range initial {
		if len(missing) != 0 {
			t.Fatal("indexed first-day transfer absent from complete log window")
		}
	}
	if len(touches) != 0 || !slices.Equal(indices, wantIndices) || count != m.Rows || fmt.Sprintf("%x", digest.Sum(nil)) != m.CSVSHA256 {
		t.Fatal("missing, modified or unexpected holder activity")
	}
	for _, s := range m.Holders {
		if bal[s.Hex[2:]].Cmp(uintAmount(t, s.Closing)) != 0 {
			t.Fatalf("did not reconcile independent close for %s", s.Address)
		}
	}
	t.Logf("%d confirmed log positions; %d parent balances and UTC closes reconcile (%d first-day histories); signed transactions %v and %d ordered balance writes", count, len(m.Holders), len(initial), indices, 2*len(indices))
}
