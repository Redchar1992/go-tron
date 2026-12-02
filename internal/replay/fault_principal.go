package replay

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/Redchar1992/go-tron/internal/address"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

type principalView struct {
	Source, Address, Kind string
	Before, After, Target BlockFixture
	Created, LastEnergyMS int64
	Principal             map[string]*int64
}
type principalHistory struct {
	SchemaVersion, Index               int
	Parent, Target, Owner, TxID, Query string
	PageSize                           int
	HasNext                            *bool
	Rows                               []indexedSignedTx
	Views                              []principalView
	BalanceQuery                       struct {
		Account struct{ Address string } `json:"account_identifier"`
		Block   wireID                   `json:"block_identifier"`
	}
	Balances []struct {
		Balance *int64
		Block   wireID `json:"block_identifier"`
	}
	BalanceSources []string
	BalanceAnchor  BlockFixture
}

// ZeroBudgetBound is an index/Wallet-backed bound at this signed call, NOT an
// archive of the caller or its recovery window, nor a receipt measurement.
type ZeroBudgetBound struct {
	Index        int    `json:"index"`
	TxID         string `json:"txID"`
	Owner        string `json:"caller"`
	Liquid       int64  `json:"liquidSun"`
	Price        int64  `json:"sunPerEnergy"`
	CallerStake  int64  `json:"availableCallerStakeEnergy"`
	Limit        int64  `json:"vmEnergyLimit"`
	SignedRows   int    `json:"confirmedSignedOwnerRows"`
	LastEnergyMS int64  `json:"retainedLastEnergyMS"`
}

func (h *principalHistory) checkViews(f *ContractBlockFixture, enabled int64) (int64, error) {
	sources := []string{"http://13.228.119.63:8091/walletsolidity", "http://18.139.193.235:8091/walletsolidity"}
	var through int64
	if len(h.Views) != len(sources) {
		return 0, fmt.Errorf("need two later solid account views")
	}
	for i, v := range h.Views {
		if v.Target.Version != 37 || v.Before.Version < 37 || v.After.Version < 37 || v.Before.Version > 39 || v.After.Version > 39 ||
			v.Source != sources[i] || v.Address != h.Owner || v.Kind != "Normal" || v.Target.BlockID != h.Target ||
			v.Before.Number <= f.Block.Number || v.Before.Timestamp <= f.Block.Timestamp || v.After.Number < v.Before.Number ||
			v.After.Timestamp < v.Before.Timestamp || (v.After.Number == v.Before.Number && v.After.BlockID != v.Before.BlockID) {
			return 0, fmt.Errorf("invalid later principal view %d", i)
		}
		for _, header := range []BlockFixture{v.Target, v.Before, v.After} {
			if e := checkEvidenceHeader(header); e != nil {
				return 0, e
			}
		}
		// A re-created account would have a new birth; a CREATE2 conversion clears
		// delegations but leaves a Contract, not a continuously existing Normal account.
		if v.Created%resource.BlockProducedIntervalMs != 0 || v.Created <= enabled || v.Created >= f.ParentHeader.Timestamp || v.Created != h.Views[0].Created ||
			v.LastEnergyMS < v.Created || v.LastEnergyMS >= f.ParentHeader.Timestamp ||
			v.LastEnergyMS%resource.BlockProducedIntervalMs != 0 || v.LastEnergyMS != h.Views[0].LastEnergyMS {
			return 0, fmt.Errorf("identity or retained recall clock does not bound the target")
		}
		fields := []string{"selfV1", "incomingV1", "selfV2", "incomingV2", "outgoingV1", "outgoingV2"}
		if len(v.Principal) != len(fields) {
			return 0, fmt.Errorf("incomplete principal vector")
		}
		for _, k := range fields {
			if p := v.Principal[k]; p == nil || *p != 0 {
				return 0, fmt.Errorf("no zero principal bound for %s", k)
			}
		}
		through = max(through, v.After.Timestamp)
	}
	return through, nil
}

func (h *principalHistory) checkHistory(f *ContractBlockFixture, who address.Address, through int64) error {
	want := fmt.Sprintf("https://api.trongrid.io/v1/accounts/%s/transactions?only_from=true&only_confirmed=true&min_timestamp=%d&max_timestamp=%d&order_by=block_timestamp%%2Casc&limit=200", who.Base58(), f.Block.Timestamp, through)
	if h.Query != want || h.HasNext == nil || *h.HasNext || h.PageSize != len(h.Rows) || h.PageSize <= 0 || h.PageSize >= 200 {
		return fmt.Errorf("no closed signed history over both observations")
	}
	seen := make(map[string]bool)
	n, ms := f.Block.Number, f.Block.Timestamp
	for i, r := range h.Rows {
		if len(r.Tx.Ret) != 0 || seen[r.Tx.TxID] || r.Number < n || r.Timestamp < ms || r.Timestamp > through ||
			r.Number > max(h.Views[0].After.Number, h.Views[1].After.Number) ||
			(r.Number == n && r.Timestamp != ms) || (r.Number > n && r.Timestamp == ms) ||
			(i == 0 && (r.Number != f.Block.Number || r.Tx.TxID != h.TxID || r.Tx.RawDataHex != f.Block.Transactions[h.Index].RawDataHex || !slices.Equal(r.Tx.Signatures, f.Block.Transactions[h.Index].Signatures))) {
			return fmt.Errorf("unbound signed history row %d", i)
		}
		tx, e := signedOwnerTx(r.Tx, who.Bytes())
		if e != nil {
			return e
		}
		// Both operations may transfer value; neither lets a normal caller
		// withdraw its own stake. Resource opcodes execute as contracts.
		switch tx.RawData.Contract[0].Type {
		case core.Transaction_Contract_TransferAssetContract, core.Transaction_Contract_TriggerSmartContract:
		default:
			return fmt.Errorf("potential principal-changing owner operation %s", r.Tx.TxID)
		}
		seen[r.Tx.TxID] = true
		n, ms = r.Number, r.Timestamp
	}
	return nil
}

// HistoricalZeroBudget reads no target receipt. Legacy incoming delegation could
// not be created after Stake 2.0. Either native or TVM recall of incoming V2
// writes the receiver's current energy slot. Self plus outgoing principal cannot
// shrink on the permitted normal-owner history; inheritances can only add to it.
func (f *ContractBlockFixture) HistoricalZeroBudget() (*ZeroBudgetBound, error) {
	h := f.principal
	if h == nil {
		if f.FaultPrincipalSHA256 != "" {
			return nil, fmt.Errorf("missing principal companion")
		}
		return nil, nil
	}
	p := f.ParentHeader
	if p == nil || f.wire == nil || h.SchemaVersion != 1 || h.Parent != p.BlockID || h.Target != f.Block.BlockID ||
		h.Index < 0 || h.Index >= len(f.Block.Transactions) || f.Block.Transactions[h.Index].TxID != h.TxID {
		return nil, fmt.Errorf("unbound principal inputs")
	}
	raw, e := hex.DecodeString(h.Owner)
	if e != nil {
		return nil, e
	}
	who, e := address.FromBytes(raw)
	if e != nil {
		return nil, e
	}
	policy, e := f.wire.policy(p)
	if e != nil {
		return nil, e
	}
	// Use the first affirmative proposal. policy() validates the contiguous
	// history and rejects a later disabling/ambiguous change before the target.
	var enabled int64
	for _, r := range f.wire.Proposals {
		for _, v := range r.Parameters {
			if r.State == "APPROVED" && v.Key == 70 && v.Value > 0 && enabled == 0 {
				enabled = r.Expires
			}
		}
	}
	if enabled == 0 || policy.UnfreezeDelayDays <= 0 || policy.EnergyPrice <= 0 {
		return nil, fmt.Errorf("unproven Stake 2.0 activation or energy price")
	}
	// Leave a full maintenance-day margin after the recorded expiry, as in wire policy.
	through, e := h.checkViews(f, enabled+86_400_000)
	if e != nil {
		return nil, e
	}
	if e = h.checkHistory(f, who, through); e != nil {
		return nil, e
	}
	tx, e := signedOwnerTx(f.Block.Transactions[h.Index], raw)
	if e != nil {
		return nil, e
	}
	var call core.TriggerSmartContract
	if tx.RawData.Contract[0].Parameter.UnmarshalTo(&call) != nil || call.CallValue != 0 || call.CallTokenValue != 0 || f.PreState == nil {
		return nil, fmt.Errorf("unsupported signed call")
	}
	acct, ok := f.PreState.Accounts[h.Owner]
	callee := f.PreState.Accounts[hex.EncodeToString(call.ContractAddress)]
	if !ok || callee.Contract == nil || callee.Contract.ConsumeUserResourcePercent <= 0 || callee.Contract.ConsumeUserResourcePercent > 100 || !strings.HasPrefix(callee.Code, "60") {
		return nil, fmt.Errorf("missing caller balance or deployed first opcode/resource terms")
	}
	if h.BalanceQuery.Account.Address != h.Owner || h.BalanceQuery.Block != (wireID{p.Number, p.BlockID}) ||
		!slices.Equal(h.BalanceSources, []string{"http://13.228.119.63:8090/wallet", "http://18.139.193.235:8090/wallet"}) || len(h.Balances) != 2 ||
		h.BalanceAnchor.Number > p.Number || h.BalanceAnchor.Timestamp > p.Timestamp {
		return nil, fmt.Errorf("unbound parent-height balance")
	}
	if e = checkEvidenceHeader(h.BalanceAnchor); e != nil {
		return nil, e
	}
	for _, v := range h.Balances {
		if v.Balance == nil || *v.Balance != acct.Balance || *v.Balance < 0 || *v.Balance >= policy.EnergyPrice ||
			v.Block != (wireID{h.BalanceAnchor.Number, h.BalanceAnchor.BlockID}) {
			return nil, fmt.Errorf("parent balance does not bound affordable energy at zero")
		}
	}
	// Native balance queries are for the parent: reject any intervening touch,
	// not just debits. The known call itself has no value and no positive credit.
	if f.wire.SchemaVersion != 1 || f.wire.Target != h.Target || f.wire.Parent != h.Parent || f.wire.Trace.Block != (wireID{f.Block.Number, h.Target}) || f.wire.Trace.Timestamp != f.Block.Timestamp || len(f.wire.Trace.Txs) == 0 || !slices.Equal(f.wire.Sources, h.BalanceSources) {
		return nil, fmt.Errorf("unbound native trace")
	}
	index := make(map[string]int, len(f.Block.Transactions))
	for i, tf := range f.Block.Transactions {
		index[tf.TxID] = i
	}
	last := -1
	for _, r := range f.wire.Trace.Txs {
		pos, ok := index[r.ID]
		if !ok || pos <= last || len(r.Operation) == 0 {
			return nil, fmt.Errorf("foreign or incomplete native trace")
		}
		for j, op := range r.Operation {
			if op.Index == nil || *op.Index != j || op.Amount == nil || len(op.Address) != 42 || !strings.HasPrefix(op.Address, "41") {
				return nil, fmt.Errorf("incomplete native balance operation")
			}
			if pos <= h.Index && op.Address == h.Owner {
				return nil, fmt.Errorf("in-block caller balance not unchanged")
			}
		}
		last = pos
	}
	return &ZeroBudgetBound{Index: h.Index, TxID: h.TxID, Owner: h.Owner, Liquid: acct.Balance, Price: policy.EnergyPrice, SignedRows: len(h.Rows), LastEnergyMS: h.Views[0].LastEnergyMS}, nil
}
