package vmoracle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

type liquidCase struct {
	resourceCase
	Blacklist struct {
		Holder, Query string
		Response      struct {
			Total *int
			Data  []json.RawMessage
		}
	}
}

// Return a budget each signed caller could afford even with no available stake,
// no contribution from the deployer, and the entire wire charge paid in TRX.
// No target energy receipt, balance debit for the target tx, or VM output is an input.
func verifiedLiquidBudgets(t *testing.T, f *replay.ContractBlockFixture) map[string]int64 {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test/differential/testdata")
	raw, err := os.ReadFile(filepath.Join(dir, "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Source struct{ LiquidFunding, LiquidSHA256, LiquidHolderEvidence, LiquidHolderSHA256 string }
	}
	if err = json.Unmarshal(raw, &meta); err != nil || meta.Source.LiquidFunding != "contract_block_liquid.json" || meta.Source.LiquidHolderEvidence != "contract_block_liquid_holders.json" {
		t.Fatal("missing bound liquid funding companion")
	}
	raw, err = os.ReadFile(filepath.Join(dir, meta.Source.LiquidFunding))
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != meta.Source.LiquidSHA256 {
		t.Fatal("liquid funding digest mismatch", err)
	}
	var evidence struct {
		SchemaVersion  int
		Parent, Target string
		BalanceNodes   []string
		Headers        []replay.BlockFixture
		Cases          []liquidCase
		Membership     membershipEvidence
	}
	_, history := readContractHistory(t)
	resources := readResourceHistory(t, f)
	if err = json.Unmarshal(raw, &evidence); err != nil || evidence.SchemaVersion != 1 ||
		evidence.Parent != f.ParentHeader.BlockID || evidence.Target != f.Block.BlockID ||
		!slices.Equal(evidence.BalanceNodes, resources.BalanceNodes) || len(evidence.Cases) != 2 ||
		len(evidence.Headers) == 0 || len(evidence.Headers) > 129 {
		t.Fatal("unbound liquid funding evidence", err)
	}
	// Validate the indexer's known-positive blacklist event against its independent
	// receipt before accepting any sender-specific empty interval.
	if err := verifyAdminInterval(history); err != nil {
		t.Fatal(err)
	}
	checkMembership(t, dir, meta.Source.LiquidHolderSHA256, f, history, evidence.Cases, evidence.Membership)
	headers := map[historyID]bool{}
	for i, h := range evidence.Headers {
		historicalHeader(t, h)
		if i != 0 && (h.Number != evidence.Headers[i-1].Number+1 || h.ParentHash != evidence.Headers[i-1].BlockID) {
			t.Fatal("disconnected liquid balance headers")
		}
		headers[historyID{h.Number, h.BlockID}] = true
	}
	p := f.ParentHeader
	parent := historyID{p.Number, p.BlockID}
	last := evidence.Headers[len(evidence.Headers)-1]
	if (historyID{last.Number, last.BlockID}) != parent || resources.Trace.Block != (historyID{f.Block.Number, f.Block.BlockID}) || resources.Trace.Timestamp != f.Block.Timestamp {
		t.Fatal("balance/trace anchor mismatch")
	}
	energyPrice, err := replay.PriceAt(history.Prices[0].Energy, f.Block.Timestamp)
	wirePrice, wireErr := replay.PriceAt(history.Prices[0].Bandwidth, f.Block.Timestamp)
	if err != nil || wireErr != nil || energyPrice != 100 || wirePrice != 1000 {
		t.Fatal("unbound or unexpected prices")
	}
	positions := map[string]int{}
	for i, tf := range f.Block.Transactions {
		positions[tf.TxID] = i
	}
	budgets := map[string]int64{}
	for n, c := range evidence.Cases {
		if c.Index != []int{5, 6}[n] || c.TxID != f.Block.Transactions[c.Index].TxID || !slices.Contains(f.Scope.ContractTxIDs, c.TxID) {
			t.Fatal("unexpected liquid transfer cohort")
		}
		tx, err := f.Block.Transactions[c.Index].BuildTx()
		if err != nil {
			t.Fatal(err)
		}
		cs := tx.RawData.Contract
		var op core.TriggerSmartContract
		if len(cs) != 1 || cs[0].GetType() != core.Transaction_Contract_TriggerSmartContract || cs[0].GetPermissionId() != 0 ||
			cs[0].Parameter.UnmarshalTo(&op) != nil || len(tx.Signature) != 1 || !crypto.VerifyTransactionSignature(actuator.TxID(tx), tx.Signature[0], op.OwnerAddress) ||
			hex.EncodeToString(op.OwnerAddress) != c.Owner || hex.EncodeToString(op.ContractAddress) != historicalUSDT ||
			len(op.Data) != 68 || hex.EncodeToString(op.Data[:4]) != "a9059cbb" || op.CallValue != 0 || op.CallTokenValue != 0 || len(tx.RawData.Data) != 0 {
			t.Fatalf("%d: not a signed, memo-free, zero-value transfer", c.Index)
		}
		addr, err := address.FromBytes(op.OwnerAddress)
		if err != nil {
			t.Fatal(err)
		}
		wantURL := "https://apilist.tronscanapi.com/api/stableCoin/blackList?tokenAddress=" + tether58 + "&blackAddress=" + addr.Base58() + "&sort=2&direction=1&start=0&limit=20"
		b := c.Blacklist
		word, supplied := f.PreState.Accounts[historicalUSDT].Storage[blacklistSlot(addr)]
		if b.Holder != addr.Base58() || b.Query != wantURL || b.Response.Total == nil || *b.Response.Total != 0 ||
			b.Response.Data == nil || len(b.Response.Data) != 0 || !supplied || word != word256(0) {
			t.Fatalf("%d: unknown blacklist membership", c.Index)
		}
		if c.Query.Account.Address != c.Owner || c.Query.Block != parent || len(c.Balances) != 2 ||
			!reflect.DeepEqual(c.Balances[0], c.Balances[1]) || c.Balances[0].Balance == nil || !headers[c.Balances[0].Block] {
			t.Fatalf("%d: missing or unanchored balance response", c.Index)
		}
		balance := *c.Balances[0].Balance
		if balance <= 0 || f.PreState.Accounts[c.Owner].Balance != balance {
			t.Fatal("parent liquid balance is not the one used for execution")
		}
		prev := -1
		for _, tr := range resources.Trace.Txs {
			i, ok := positions[tr.ID]
			if !ok || i <= prev {
				t.Fatal("foreign or unordered liquid balance trace")
			}
			prev = i
			if i >= c.Index {
				continue
			} // never consume the target fee, even as a bound
			for _, op := range tr.Operation {
				if op.Address == c.Owner {
					t.Fatalf("%d: earlier liquid change; reconstruct before admitting caller", c.Index)
				}
			}
		}
		size, err := bandwidth.BillableSize(tx, true)
		if err != nil || size <= 0 || balance <= int64(size)*wirePrice || tx.RawData.FeeLimit <= 0 {
			t.Fatalf("%d: no independently funded VM budget", c.Index)
		}
		budgets[c.TxID] = min(balance-int64(size)*wirePrice, tx.RawData.FeeLimit) / energyPrice
		t.Logf("holdout #%d: parent %d SUN, worst-case wire %d SUN, liquid-only budget %d", c.Index, balance, int64(size)*wirePrice, budgets[c.TxID])
	}
	return budgets
}
