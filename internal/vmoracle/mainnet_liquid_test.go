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

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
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

type transferFunding struct {
	owner                             string
	size, wirePrice, energyPrice, cap int64
	multiSignFee                      int64
}

// Reserve the maximum liquid wire charge and, when applicable, one
// multi-signature fee before applying the per-call energy cap. Divide
// before multiplying to reject invalid/overflowing inputs.
func (p transferFunding) beforeVM(sun int64) (balance, units int64, err error) {
	if sun <= 0 || p.wirePrice <= 0 || p.energyPrice <= 0 || p.cap <= 0 || p.size <= 0 || p.size > sun/p.wirePrice {
		return 0, 0, fmt.Errorf("unaffordable transfer bandwidth")
	}
	balance = sun - p.size*p.wirePrice
	if p.multiSignFee < 0 || p.multiSignFee > balance {
		return 0, 0, fmt.Errorf("unaffordable multi-signature fee")
	}
	balance -= p.multiSignFee
	units = min(balance, p.cap) / p.energyPrice
	if units == 0 {
		return 0, 0, fmt.Errorf("no liquid energy after transaction charges")
	}
	return balance, units, nil
}

// Only *executed* energy reduces the balance carried to the next call.
// Do not reserve the entire fee limit or infer a refund from a receipt.
func transferRemainder(balance, energyPrice, budget, used int64) (int64, error) {
	if balance < 0 || energyPrice <= 0 || used <= 0 || used > budget || used > balance/energyPrice {
		return 0, fmt.Errorf("unfunded energy consumption")
	}
	return balance - used*energyPrice, nil
}

func verifiedLiquidTransfers(t *testing.T, f *replay.ContractBlockFixture) map[string]transferFunding {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test/differential/testdata")
	raw, err := os.ReadFile(filepath.Join(dir, "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Source struct {
			LiquidFunding, LiquidSHA256, LiquidHolderEvidence, LiquidHolderSHA256     string
			OrderedFunding, OrderedSHA256, OrderedHolderEvidence, OrderedHolderSHA256 string
			ActiveFunding, ActiveSHA256, ActiveHolderEvidence, ActiveHolderSHA256     string
			DualFunding, DualSHA256, DualHolderEvidence, DualHolderSHA256             string
			SinglesFunding, SinglesSHA256, SinglesHolderEvidence, SinglesHolderSHA256 string
		}
	}
	if err = json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	m := meta.Source
	result := make(map[string]transferFunding)
	// Only the proposal-derived policy is used, not burn amounts, refunds
	// or VM measurements from the bandwidth/receipt comparison.
	signed, err := f.SignedBlock()
	if err != nil {
		t.Fatal(err)
	}
	audit, policy, _, err := f.AuditBandwidth(signed)
	if err != nil || audit == nil || policy.MultiSignFee != 1_000_000 {
		t.Fatalf("missing parent multi-signature policy: %v", err)
	}
	_, history := readContractHistory(t)
	resources := readResourceHistory(t, f)
	for _, g := range []struct {
		name, filename, digest, ledger, ledgerSHA string
		first                                     []int
		count                                     int
	}{
		{"contract_block_liquid", m.LiquidFunding, m.LiquidSHA256, m.LiquidHolderEvidence, m.LiquidHolderSHA256, []int{5, 6}, 2},
		{"contract_block_ordered", m.OrderedFunding, m.OrderedSHA256, m.OrderedHolderEvidence, m.OrderedHolderSHA256, []int{30, 254}, 29},
		{"contract_block_active", m.ActiveFunding, m.ActiveSHA256, m.ActiveHolderEvidence, m.ActiveHolderSHA256, []int{10, 32, 40, 41, 74, 315, 468}, 17},
		{"contract_block_dual", m.DualFunding, m.DualSHA256, m.DualHolderEvidence, m.DualHolderSHA256, []int{55}, 7},
		{"contract_block_singles", m.SinglesFunding, m.SinglesSHA256, m.SinglesHolderEvidence, m.SinglesHolderSHA256,
			[]int{9, 169, 213, 215, 225, 260, 297, 386, 424, 521, 523, 549}, 12},
	} {
		if g.filename != g.name+".json" || g.ledger != g.name+"_holders.json" {
			t.Fatal("missing bound liquid funding companion")
		}
		raw, err = os.ReadFile(filepath.Join(dir, g.filename))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != g.digest {
			t.Fatal("liquid funding digest mismatch", err)
		}
		prev := len(result)
		verifyLiquidGroup(t, dir, g.name+"_holders", g.ledgerSHA, raw, f, history, resources, policy, g.first, result)
		if len(result)-prev != g.count {
			t.Fatalf("%s: wrong coverage %d", g.name, len(result)-prev)
		}
	}
	return result
}

func verifyLiquidGroup(t *testing.T, dir, manifest, digest string, raw []byte, f *replay.ContractBlockFixture, history historyData, resources resourceHistory, policy replay.WirePolicy, first []int, plans map[string]transferFunding) {
	t.Helper()
	var evidence struct {
		IndexControl                            *lifetimeControl
		HeaderEvidenceSHA256, HashHistorySHA256 string
		SchemaVersion                           int
		Parent, Target                          string
		BalanceNodes                            []string
		Headers                                 []replay.BlockFixture
		Cases                                   []liquidCase
		Membership                              membershipEvidence
	}
	if err := json.Unmarshal(raw, &evidence); err != nil || evidence.SchemaVersion != 1 ||
		evidence.Parent != f.ParentHeader.BlockID || evidence.Target != f.Block.BlockID ||
		!slices.Equal(evidence.BalanceNodes, resources.BalanceNodes) || len(evidence.Cases) != len(first) {
		t.Fatal("unbound liquid funding evidence", err)
	}
	// Validate the indexer's known-positive blacklist event against its independent
	// receipt before accepting any sender-specific empty interval.
	if err := verifyAdminInterval(history); err != nil {
		t.Fatal(err)
	}
	checkMembership(t, dir, manifest, digest, f, history, evidence.Cases, evidence.Membership)
	p := f.ParentHeader
	parent := historyID{p.Number, p.BlockID}
	if resources.Trace.Block != (historyID{f.Block.Number, f.Block.BlockID}) || resources.Trace.Timestamp != f.Block.Timestamp {
		t.Fatal("balance/trace anchor mismatch")
	}
	headers := map[historyID]bool{}
	active := manifest == "contract_block_active_holders"
	dual := manifest == "contract_block_dual_holders"
	singles := manifest == "contract_block_singles_holders"
	if active || dual || singles || manifest == "contract_block_ordered_holders" {
		depth := 1129
		if active {
			// Same token, UTC cutoff and page filter as the ordered group's
			// lifetime positive control. Use the whole linked interval for #468.
			depth = int(block.HistoryWindow) + 1
			if evidence.HashHistorySHA256 == "" || evidence.HashHistorySHA256 != f.HashHistorySHA256 || evidence.IndexControl != nil {
				t.Fatal("missing extended ancestry or unexpected account index control")
			}
		} else if dual || singles {
			if evidence.IndexControl != nil || evidence.HashHistorySHA256 != "" {
				t.Fatal("unexpected extra sources for recent senders")
			}
		} else {
			checkLifetimeControl(t, evidence.IndexControl, evidence.Cases[0].Owner, f.Block.Timestamp)
		}
		// Some last-change records predate the short walk. Reuse the
		// authenticated ancestry, not a later block-index lookup.
		if len(evidence.Headers) != 0 || evidence.HeaderEvidenceSHA256 == "" || evidence.HeaderEvidenceSHA256 != f.HeaderEvidenceSHA256 {
			t.Fatal("unbound ordered header archive")
		}
		linked, err := f.HistoryHeaders()
		if err != nil || len(linked) < depth {
			t.Fatal("missing linked header interval", err)
		}
		next := parent
		for i := len(linked) - 1; i >= len(linked)-depth; i-- {
			raw := linked[i].RawData
			id, e := block.IDFromHeaderRaw(raw)
			if e != nil || raw.Number != next.Number || hex.EncodeToString(id) != next.Hash {
				t.Fatal("disconnected debit or guard header", e)
			}
			headers[next] = true
			next = historyID{next.Number - 1, hex.EncodeToString(raw.ParentHash)}
		}
		for _, witness := range evidence.Membership.Precedes {
			if !headers[historyID{witness.Header.Number, witness.Header.BlockID}] {
				t.Fatal("guard outside signed ancestry")
			}
		}
	} else {
		if len(evidence.Headers) == 0 || len(evidence.Headers) > 129 || evidence.HeaderEvidenceSHA256 != "" {
			t.Fatal("incorrect short header walk")
		}
		for i, h := range evidence.Headers {
			historicalHeader(t, h)
			if i != 0 && (h.Number != evidence.Headers[i-1].Number+1 || h.ParentHash != evidence.Headers[i-1].BlockID) {
				t.Fatal("disconnected liquid balance headers")
			}
			headers[historyID{h.Number, h.BlockID}] = true
		}
		last := evidence.Headers[len(evidence.Headers)-1]
		if (historyID{last.Number, last.BlockID}) != parent {
			t.Fatal("wrong final balance header")
		}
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
	for n, c := range evidence.Cases {
		if c.Index != first[n] || c.TxID != f.Block.Transactions[c.Index].TxID {
			t.Fatal("unexpected liquid transfer cohort")
		}
		owner, err := hex.DecodeString(c.Owner)
		if err != nil || len(owner) != 21 {
			t.Fatal("invalid caller address")
		}
		addr, err := address.FromBytes(owner)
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
		if dual && (c.Balances[0].Block != parent || balance != 309_131_092) {
			t.Fatal("wrong dual payer opening balance")
		}
		if balance <= 0 || f.PreState.Accounts[c.Owner].Balance != balance {
			t.Fatal("parent liquid balance is not the one used for execution")
		}
		// Only allow debits from our own already executed calls. Their
		// amounts are deliberately ignored; the VM is charged in full below.
		last := -1
		for i, tf := range f.Block.Transactions {
			tx, err := tf.BuildTx()
			if err != nil {
				t.Fatal(err)
			}
			cs := tx.RawData.Contract
			var op core.TriggerSmartContract
			if len(cs) != 1 || cs[0].GetType() != core.Transaction_Contract_TriggerSmartContract ||
				cs[0].Parameter.UnmarshalTo(&op) != nil || hex.EncodeToString(op.OwnerAddress) != c.Owner {
				continue
			}
			if (last < 0 && i != c.Index) || !slices.Contains(f.Scope.ContractTxIDs, tf.TxID) || plans[tf.TxID].owner != "" ||
				!transferSignaturesMatch(tx, op.OwnerAddress, dual) ||
				hex.EncodeToString(op.ContractAddress) != historicalUSDT || len(op.Data) != 68 || hex.EncodeToString(op.Data[:4]) != "a9059cbb" ||
				op.CallValue != 0 || op.CallTokenValue != 0 || len(tx.RawData.Data) != 0 || tx.RawData.FeeLimit <= 0 {
				t.Fatalf("unverified, missing or duplicate direct transfer at %d", i)
			}
			size, err := bandwidth.BillableSize(tx, true)
			if err != nil || size <= 0 {
				t.Fatal("missing billable size", err)
			}
			plan := transferFunding{owner: c.Owner, size: int64(size), wirePrice: wirePrice, energyPrice: energyPrice, cap: tx.RawData.FeeLimit}
			if len(tx.Signature) > 1 {
				plan.multiSignFee = policy.MultiSignFee
			}
			plans[tf.TxID] = plan
			last = i
		}
		if last < 0 {
			t.Fatal("missing signed transfers")
		}
		prev := -1
		for _, tr := range resources.Trace.Txs {
			i, ok := positions[tr.ID]
			if !ok || i <= prev {
				t.Fatal("foreign or unordered liquid balance trace")
			}
			prev = i
			if i >= last {
				continue
			}
			for _, op := range tr.Operation {
				if op.Address == c.Owner && plans[tr.ID].owner != c.Owner {
					t.Fatalf("%d: unmodeled earlier liquid change at %d", c.Index, i)
				}
			}
		}
	}
}
