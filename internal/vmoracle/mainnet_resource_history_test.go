package vmoracle

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"google.golang.org/protobuf/proto"
)

const historicalOrigin = "41517591d35d313bf6a5e33098284502b045e2bc08"
const historicalUSDT = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
const originList = "https://api.trongrid.io/v1/accounts/THPvaUhoh2Qn2y9THCZML3H815hhFhn5YC/transactions"

type originPage struct {
	Query    string
	PageSize *int
	Next     *string
	Rows     []struct {
		Tx               replay.TxFixture
		Block, Timestamp int64
	}
}
type resourceCase struct {
	Index       int
	TxID, Owner string
	Query       struct {
		Account struct{ Address string } `json:"account_identifier"`
		Block   historyID                `json:"block_identifier"`
	}
	Balances []struct {
		Balance *int64
		Block   historyID `json:"block_identifier"`
	}
}
type resourceHistory struct {
	SchemaVersion          int
	BlockID, ParentBlockID string
	BalanceNodes           []string
	Anchors                map[string]replay.BlockFixture
	Cases                  []resourceCase
	OriginPages            []originPage
	Trace                  struct {
		Block     historyID `json:"block_identifier"`
		Timestamp int64
		Txs       []struct {
			ID           string `json:"transaction_identifier"`
			Type, Status string
			Operation    []struct {
				Address string
				Amount  *int64
				Index   *int `json:"operation_identifier"`
			}
		} `json:"transaction_balance_trace"`
	}
}

func (h resourceHistory) originTxCount() (count int) {
	for _, p := range h.OriginPages {
		count += len(p.Rows)
	}
	return count
}

func readResourceHistory(t *testing.T, f *replay.ContractBlockFixture) resourceHistory {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test", "differential", "testdata")
	b, e := os.ReadFile(filepath.Join(dir, "contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	var meta struct {
		Source struct{ ResourceEvidence, ResourceSHA256 string }
	}
	if e = json.Unmarshal(b, &meta); e != nil || meta.Source.ResourceEvidence != "contract_block_resources.json.gz" {
		t.Fatal("no pinned resource input")
	}
	file, e := os.Open(filepath.Join(dir, meta.Source.ResourceEvidence))
	if e != nil {
		t.Fatal(e)
	}
	defer file.Close()
	z, e := gzip.NewReader(file)
	if e != nil {
		t.Fatal(e)
	}
	defer z.Close()
	raw, e := io.ReadAll(io.LimitReader(z, 4<<20))
	if e != nil || len(raw) >= 4<<20 || fmt.Sprintf("%x", sha256.Sum256(raw)) != meta.Source.ResourceSHA256 {
		t.Fatal("incorrect resource evidence digest")
	}
	var h resourceHistory
	if e = json.Unmarshal(raw, &h); e != nil || h.SchemaVersion != 1 || h.BlockID != f.Block.BlockID || h.ParentBlockID != f.ParentHeader.BlockID ||
		!slices.Equal(h.BalanceNodes, []string{"http://13.228.119.63:8090/wallet", "http://18.139.193.235:8090/wallet"}) {
		t.Fatal("unbound historical funding evidence", e)
	}
	return h
}

// Only the immutable native contract origin may submit UpdateSetting/UpdateEnergyLimit.
// Token ownership transfers are unrelated. Verify all signed outgoing rows, not just
// a filtered empty page. No claim about the completeness of consensus state from an index.
func reconstructPolicy(pages []originPage, h historyData) (replay.PreContract, error) {
	var out replay.PreContract
	addr, _ := hex.DecodeString(historicalOrigin)
	seen := map[string]bool{}
	controls := map[string]bool{}
	birth, own := h.Cases["deploy"], h.Cases["ownership"]
	begin, end := birth.Block.Timestamp, h.Through.Timestamp
	stamp, height := begin, birth.Block.Number
	lastCursor := ""
	cursors := map[string]bool{}
	if len(pages) == 0 {
		return out, fmt.Errorf("no origin pages")
	}
	for i, p := range pages {
		u, err := url.Parse(p.Query)
		if err != nil {
			return out, err
		}
		want := url.Values{"only_from": {"true"}, "only_confirmed": {"true"}, "min_timestamp": {fmt.Sprint(begin)}, "max_timestamp": {fmt.Sprint(end)}, "order_by": {"block_timestamp,asc"}, "limit": {"200"}}
		if lastCursor != "" {
			want.Set("fingerprint", lastCursor)
		}
		if u.Scheme+"://"+u.Host+u.Path != originList || u.Fragment != "" || u.User != nil || !reflect.DeepEqual(u.Query(), want) || p.PageSize == nil || *p.PageSize != len(p.Rows) || len(p.Rows) > 200 || len(p.Rows) == 0 || p.Next == nil || (*p.Next == "") != (i == len(pages)-1) || cursors[*p.Next] {
			return out, fmt.Errorf("truncated or differently scoped origin page %d", i)
		}
		lastCursor = *p.Next
		cursors[lastCursor] = true
		for _, r := range p.Rows {
			tx, err := r.Tx.BuildTx()
			if err != nil {
				return out, err
			}
			id := actuator.TxID(tx)
			if seen[r.Tx.TxID] || hex.EncodeToString(id) != r.Tx.TxID || r.Timestamp < stamp || r.Timestamp > end || r.Block < height || r.Block > h.Through.Number || len(tx.Signature) != 1 || !crypto.VerifyTransactionSignature(id, tx.Signature[0], addr) || len(tx.RawData.Contract) != 1 {
				return out, fmt.Errorf("unbound origin activity at %d, %s", r.Block, r.Tx.TxID)
			}
			seen[r.Tx.TxID] = true
			stamp = r.Timestamp
			height = r.Block
			c := tx.RawData.Contract[0]
			m, err := c.Parameter.UnmarshalNew()
			if err != nil {
				return out, err
			}
			rm := m.ProtoReflect()
			field := rm.Descriptor().Fields().ByName("owner_address")
			if string(rm.Descriptor().Name()) != c.Type.String() || field == nil || !bytes.Equal(rm.Get(field).Bytes(), addr) {
				return out, fmt.Errorf("not a signed origin operation")
			}
			for _, known := range []historyCase{birth, own} {
				if r.Tx.TxID != known.TxID {
					continue
				}
				source, err := known.Block.Transactions[known.Index].BuildTx()
				if err != nil || r.Block != known.Block.Number || r.Timestamp != known.Block.Timestamp || !proto.Equal(tx.RawData, source.RawData) || !bytes.Equal(tx.Signature[0], source.Signature[0]) {
					return out, fmt.Errorf("indexer disagrees with independently committed transaction")
				}
				controls[known.TxID] = true
			}
			if r.Tx.TxID == birth.TxID {
				d, ok := m.(*core.CreateSmartContract)
				if !ok || !bytes.Equal(d.GetNewContract().GetOriginAddress(), addr) {
					return out, fmt.Errorf("not original deployment")
				}
				out = replay.PreContract{OriginAddress: historicalOrigin, ConsumeUserResourcePercent: d.NewContract.ConsumeUserResourcePercent, OriginEnergyLimit: d.NewContract.OriginEnergyLimit}
			}
			switch change := m.(type) {
			case *core.UpdateSettingContract:
				if hex.EncodeToString(change.ContractAddress) == historicalUSDT {
					return out, fmt.Errorf("unmodeled native setting update: %s", r.Tx.TxID)
				}
			case *core.UpdateEnergyLimitContract:
				if hex.EncodeToString(change.ContractAddress) == historicalUSDT {
					return out, fmt.Errorf("unmodeled native limit update: %s", r.Tx.TxID)
				}
			}
		}
	}
	if len(controls) != 2 {
		return out, fmt.Errorf("missing independent deployment/ownership controls")
	}
	return out, nil
}

func bindFaultFunding(t *testing.T, f *replay.ContractBlockFixture, h resourceHistory) map[string]int64 {
	t.Helper()
	b, e := f.Block.Build()
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Block.Check(b); e != nil {
		t.Fatal(e)
	}
	p := f.ParentHeader
	historicalHeader(t, *p)
	if h.Trace.Block != (historyID{f.Block.Number, f.Block.BlockID}) || h.Trace.Timestamp != f.Block.Timestamp || len(h.Trace.Txs) != 186 || len(h.Cases) != 7 {
		t.Fatal("missing target native trace or cohort")
	}
	byID := map[string]int{}
	for i, x := range f.Block.Transactions {
		byID[x.TxID] = i
	}
	take := map[string]int{}
	balance := map[string]int64{}
	for _, c := range h.Cases {
		i, ok := byID[c.TxID]
		if !ok || c.Index != i || len(b.Transactions[i].GetRet()) != 1 || b.Transactions[i].Ret[0].GetContractRet().String() != "OUT_OF_ENERGY" {
			t.Fatal("wrong signed failure case")
		}
		tx := b.Transactions[i]
		var call core.TriggerSmartContract
		if len(tx.RawData.Contract) != 1 || tx.RawData.Contract[0].Parameter.UnmarshalTo(&call) != nil || hex.EncodeToString(call.OwnerAddress) != c.Owner || hex.EncodeToString(call.ContractAddress) != historicalUSDT || len(call.Data) != 68 || hex.EncodeToString(call.Data[:4]) != "a9059cbb" || call.CallValue != 0 || len(tx.Signature) != 1 || !crypto.VerifyTransactionSignature(actuator.TxID(tx), tx.Signature[0], call.OwnerAddress) {
			t.Fatal("not a signed direct transfer")
		}
		if _, exists := take[c.Owner]; exists || c.Query.Account.Address != c.Owner || c.Query.Block != (historyID{p.Number, p.BlockID}) || len(c.Balances) != 2 || c.Balances[0].Balance == nil || !reflect.DeepEqual(c.Balances[0], c.Balances[1]) {
			t.Fatal("missing independent explicitly bound parent balances")
		}
		r := c.Balances[0]
		anchor, ok := h.Anchors[r.Block.Hash]
		if !ok || anchor.Number > p.Number || r.Block != (historyID{anchor.Number, anchor.BlockID}) {
			t.Fatal("wrong native balance anchor")
		}
		historicalHeader(t, anchor)
		take[c.Owner] = i
		balance[c.Owner] = *r.Balance
	}
	prev := -1
	for _, r := range h.Trace.Txs {
		i, ok := byID[r.ID]
		if !ok || i <= prev || r.Status != "SUCCESS" || r.Type != b.Transactions[i].RawData.Contract[0].Type.String() {
			t.Fatal("foreign or unordered native trace")
		}
		prev = i
		for j, op := range r.Operation {
			if op.Index == nil || *op.Index != j || op.Amount == nil {
				t.Fatal("ambiguous native balance operation")
			}
			if pos, tracked := take[op.Address]; tracked {
				if i < pos {
					balance[op.Address] += *op.Amount
				}
				if i == pos {
					t.Fatal("unexpected TRX debit within fault case: determine pre-VM order first")
				}
			}
		}
	}
	return balance
}
