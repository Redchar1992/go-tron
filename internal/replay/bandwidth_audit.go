package replay

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// BandwidthAudit is independent of VM execution coverage. Serialized size, the
// signed transfer value and trace debits are not balances or free/staked quotas.
type BandwidthAudit struct {
	Transactions               int                     `json:"transactions"`
	VMTransactions             int                     `json:"vmTransactions"`
	NativeTraceTransactions    int                     `json:"nativeTraceTransactions"`
	Covered                    int                     `json:"covered"`
	Burned                     int                     `json:"burned"`
	Activations                int                     `json:"activations"`
	MultiSignatureTransactions int                     `json:"multiSignatureTransactions"`
	UniqueTraceSplits          int                     `json:"uniqueTraceSplits"`
	AmbiguousTraceTxIDs        []string                `json:"ambiguousTraceTxIDs,omitempty"`
	BillableBytes              int64                   `json:"billableBytes"`
	NetUsage                   int64                   `json:"netUsage"`
	NetFeeSun                  int64                   `json:"netFeeSun"`
	ActivationFeeSun           int64                   `json:"activationFeeSun"`
	MemoFeeSun                 int64                   `json:"memoFeeSun"`
	MultiSignFeeSun            int64                   `json:"multiSignFeeSun"`
	ReceiptEnergyBurnSun       int64                   `json:"receiptEnergyBurnSun"`
	TraceTotalFeeSun           int64                   `json:"traceTotalFeeSun"`
	PriorProposals             int                     `json:"priorProposals"`
	AssetSponsorship           *AssetSponsorshipAudit  `json:"assetSponsorship,omitempty"`
	OptimizedFeeProjection     *OptimizedFeeProjection `json:"optimizedFeeProjection,omitempty"`
	NotVerified                []string                `json:"notVerified"`
}

// Fee-attributable increments only, not historical parent/child stocks. A
// single native debit need not distinguish paid bandwidth from paid energy.
type OptimizedFeeProjection struct {
	TraceFeeBurnSun            int64 `json:"traceFeeBurnSun"`
	TraceTransactionCostMinSun int64 `json:"traceTransactionCostMinSun"`
	TraceTransactionCostMaxSun int64 `json:"traceTransactionCostMaxSun"`
	ReceiptTransactionCostSun  int64 `json:"receiptTransactionCostSun"`
	TraceCreateAccountCostSun  int64 `json:"traceCreateAccountCostSun"`
}

type WirePolicy struct {
	AllowTvmShanghai           int64 `json:"allowTvmShanghai"`
	AllowTvmPrague             int64 `json:"allowTvmPrague"`
	WitnessPayPerBlock         int64 `json:"witnessPayPerBlock"`
	Witness127PayPerBlock      int64 `json:"witness127PayPerBlock"`
	ChangeDelegation           int64 `json:"changeDelegation"`
	ConsensusLogicOptimization int64 `json:"consensusLogicOptimization"`
	AllowTransactionFeePool    int64 `json:"allowTransactionFeePool"`
	AllowBlackHoleOptimization int64 `json:"allowBlackHoleOptimization"`
	AssetIDActivationMS        int64 `json:"assetIDActivationMS,omitempty"`
	FreeNetLimit               int64 `json:"freeNetLimit"`
	UnfreezeDelayDays          int64 `json:"unfreezeDelayDays"`
	AllowCancelAllUnfreezeV2   int64 `json:"allowCancelAllUnfreezeV2"`
	SupportVM                  bool  `json:"supportVM"`
	BytePrice                  int64 `json:"bytePrice"`
	CreatePrice                int64 `json:"createPrice"`
	CreateRate                 int64 `json:"createRate"`
	ActivationFee              int64 `json:"activationFee"`
	MultiSignFee               int64 `json:"multiSignFee"`
	MemoFee                    int64 `json:"memoFee"`
	EnergyPrice                int64 `json:"energyPrice"`
}
type BandwidthVector struct {
	ID                    string
	Creates               bool
	Size                  int
	CoveredUnits, BurnSun int64
}
type wireID struct {
	Number int64
	Hash   string
}
type wireOperation struct {
	Index   *int `json:"operation_identifier"`
	Address string
	Amount  *int64
}
type wireTrace struct {
	ID           string `json:"transaction_identifier"`
	Type, Status string
	Operation    []wireOperation
}
type wireProposal struct {
	ID         int   `json:"proposal_id"`
	Created    int64 `json:"create_time"`
	Expires    int64 `json:"expiration_time"`
	State      string
	Parameters []struct{ Key, Value int64 }
}
type wireBirth struct {
	Index         int
	TxID, Address string
	CreateTime    int64
}
type wireEvidence struct {
	SchemaVersion  int
	Parent, Target string
	Sources        []string
	Proposals      []wireProposal
	Activations    []wireBirth
	Trace          struct {
		Block     wireID `json:"block_identifier"`
		Timestamp int64
		Txs       []wireTrace `json:"transaction_balance_trace"`
	}
}

func readWireEvidence(path, digest string) (*wireEvidence, error) {
	var v wireEvidence
	if err := readBoundEvidence(path, ".bandwidth.json.gz", digest, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func readBoundEvidence(path, suffix, digest string, dst any) error {
	dir, e := os.OpenRoot(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer dir.Close()
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) + suffix
	file, e := dir.Open(name)
	if e != nil {
		return e
	}
	defer file.Close()
	z, e := gzip.NewReader(file)
	if e != nil {
		return e
	}
	defer z.Close()
	const limit = 4 << 20
	data, e := io.ReadAll(io.LimitReader(z, limit+1))
	if e != nil {
		return e
	}
	if len(data) > limit || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return fmt.Errorf("%s: excessive evidence or incorrect SHA-256", name)
	}
	return json.Unmarshal(data, dst)
}

// The catalog brackets the historical height with contiguous IDs. Apply only
// approved, expired changes, in activation order. Refuse ambiguity at a maintenance boundary.
func (h *wireEvidence) policy(parent *BlockFixture) (WirePolicy, error) {
	p := WirePolicy{WitnessPayPerBlock: 32_000_000, Witness127PayPerBlock: 16_000_000, FreeNetLimit: bandwidth.DefaultFreeNetLimit, BytePrice: 10, CreatePrice: 100000, CreateRate: 1, MultiSignFee: 1000000, EnergyPrice: 10}
	fields := map[int64]*int64{
		2: &p.CreatePrice, 3: &p.BytePrice, 5: &p.WitnessPayPerBlock, 7: &p.ActivationFee,
		8: &p.CreateRate, 11: &p.EnergyPrice, 23: &p.MultiSignFee, 30: &p.ChangeDelegation,
		31: &p.Witness127PayPerBlock, 48: &p.AllowTransactionFeePool, 49: &p.AllowBlackHoleOptimization,
		61: &p.FreeNetLimit, 68: &p.MemoFee, 70: &p.UnfreezeDelayDays, 76: &p.AllowTvmShanghai,
		77: &p.AllowCancelAllUnfreezeV2, 88: &p.ConsensusLogicOptimization, 95: &p.AllowTvmPrague,
	}
	last := map[int64]int64{}
	var created int64
	if len(h.Proposals) < 2 {
		return p, fmt.Errorf("missing proposal fence")
	}
	for i, r := range h.Proposals {
		if r.ID != i+1 || r.Created <= 0 || r.Created < created {
			return p, fmt.Errorf("noncontiguous or unordered proposal %d", r.ID)
		}
		created = r.Created
		if i == len(h.Proposals)-1 {
			if r.Created <= parent.Timestamp || r.State != "" || len(r.Parameters) != 0 {
				return p, fmt.Errorf("wrong later proposal fence")
			}
			continue
		}
		if r.Created > parent.Timestamp || r.Expires < r.Created || (r.State != "APPROVED" && r.State != "CANCELED" && r.State != "DISAPPROVED") {
			return p, fmt.Errorf("unresolved proposal %d", r.ID)
		}
		if r.State != "APPROVED" {
			continue
		}
		for _, v := range r.Parameters {
			ptr, ok := fields[v.Key]
			if !ok && v.Key != 9 && v.Key != 15 {
				continue
			}
			if r.Expires > parent.Timestamp || parent.Timestamp-r.Expires < 86_400_000 || r.Expires <= last[v.Key] || v.Value < 0 || v.Value > 100_000_000_000 {
				return p, fmt.Errorf("unresolved bandwidth/energy proposal %d", r.ID)
			}
			if (v.Key == 61 && v.Value > 100_000) || (v.Key == 70 && (v.Value < 1 || v.Value > 365)) || (v.Key == 77 && v.Value != 1) {
				return p, fmt.Errorf("invalid resource window proposal %d", r.ID)
			}
			last[v.Key] = r.Expires
			if (v.Key == 76 || v.Key == 95) && v.Value != 1 {
				return p, fmt.Errorf("invalid TVM gate proposal %d", r.ID)
			}
			if v.Key == 30 && v.Value > 1 {
				return p, fmt.Errorf("invalid delegation reward proposal %d", r.ID)
			}
			if v.Key == 88 && v.Value > 1 {
				return p, fmt.Errorf("invalid consensus optimization proposal %d", r.ID)
			}
			if (v.Key == 48 || v.Key == 49) && v.Value > 1 {
				return p, fmt.Errorf("invalid fee disposition proposal %d", r.ID)
			}
			if v.Key == 9 {
				if v.Value != 1 {
					return p, fmt.Errorf("invalid TVM proposal")
				}
				p.SupportVM = true
			} else if v.Key == 15 {
				if v.Value != 1 || p.AssetIDActivationMS != 0 {
					return p, fmt.Errorf("unresolved asset-ID activation")
				}
				p.AssetIDActivationMS = r.Expires
			} else {
				*ptr = v.Value
			}
		}
	}
	if p.BytePrice <= 0 || p.EnergyPrice <= 0 || p.CreatePrice <= 0 || p.CreateRate <= 0 {
		return p, fmt.Errorf("unsupported zero-price allocation ambiguity")
	}
	return p, nil
}

type wirePart struct {
	address string
	amount  int64
}
type wireSplit struct{ net, netFee, energy, fee int64 }

// AuditBandwidth derives candidate fee splits BEFORE consulting a receipt. A single
// debit equal to byte cost can alternatively be an energy burn; retain both answers.
// block must have passed the canonical block/root and parent checks in the caller.
func (f *ContractBlockFixture) AuditBandwidth(block *core.Block) (*BandwidthAudit, WirePolicy, []BandwidthVector, error) {
	h := f.wire
	var policy WirePolicy
	fail := func(s string, args ...any) (*BandwidthAudit, WirePolicy, []BandwidthVector, error) {
		return nil, policy, nil, fmt.Errorf("bandwidth audit: "+s, args...)
	}
	if h == nil {
		if f.BandwidthEvidenceSHA256 != "" {
			return fail("missing companion")
		}
		return nil, policy, nil, nil
	}
	if h.SchemaVersion != 1 || f.ParentHeader == nil || h.Parent != f.ParentHeader.BlockID || h.Target != f.Block.BlockID || h.Trace.Block != (wireID{f.Block.Number, f.Block.BlockID}) || h.Trace.Timestamp != f.Block.Timestamp || !slices.Equal(h.Sources, []string{"http://13.228.119.63:8090/wallet", "http://18.139.193.235:8090/wallet"}) {
		return fail("foreign or incomplete native evidence")
	}
	var err error
	policy, err = h.policy(f.ParentHeader)
	if err != nil {
		return fail("%v", err)
	}
	if block == nil || len(f.blockInfos) == 0 || len(block.Transactions) != len(f.blockInfos) || len(f.Block.Transactions) != len(f.blockInfos) {
		return fail("complete raw receipt archive required")
	}
	traces := map[string][]wirePart{}
	order := map[string]int{}
	for i, row := range f.Block.Transactions {
		order[row.TxID] = i
	}
	last := -1
	for _, tr := range h.Trace.Txs {
		idx, ok := order[tr.ID]
		if !ok || idx <= last || tr.Status != "SUCCESS" || len(tr.Operation) == 0 || len(block.Transactions[idx].GetRawData().GetContract()) != 1 || block.Transactions[idx].RawData.Contract[0].Type.String() != tr.Type {
			return fail("foreign, unordered or empty native trace %s", tr.ID)
		}
		last = idx
		for j, o := range tr.Operation {
			if o.Index == nil || *o.Index != j || o.Amount == nil || len(o.Address) != 42 || !strings.HasPrefix(o.Address, "41") {
				return fail("invalid native operation %s/%d", tr.ID, j)
			}
			traces[tr.ID] = append(traces[tr.ID], wirePart{o.Address, *o.Amount})
		}
	}
	births := map[int]wireBirth{}
	seenAddress := map[string]bool{}
	for _, v := range h.Activations {
		if v.Index < 0 || v.Index >= len(block.Transactions) || v.TxID != f.Block.Transactions[v.Index].TxID || v.CreateTime != f.ParentHeader.Timestamp || seenAddress[v.Address] {
			return fail("unbound account birth")
		}
		if _, ok := births[v.Index]; ok {
			return fail("duplicate activation")
		}
		births[v.Index] = v
		seenAddress[v.Address] = true
	}
	rep := &BandwidthAudit{NativeTraceTransactions: len(traces), PriorProposals: len(h.Proposals) - 1, NotVerified: []string{"historical free, staked or TRC10 issuer pool allocation and recovery", "independent bandwidth/energy split for listed ambiguous single debits", "VM effects and original energy quotas not implied by a native debit"}}
	vectors := make([]BandwidthVector, 0, len(block.Transactions))
	if policy.AllowTransactionFeePool == 0 && policy.AllowBlackHoleOptimization == 1 {
		rep.OptimizedFeeProjection = new(OptimizedFeeProjection)
	}
	for i, tx := range block.Transactions {
		id := f.Block.Transactions[i].TxID
		r := f.blockInfos[i]
		raw, e := hex.DecodeString(f.Block.Transactions[i].RawDataHex)
		if e != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != id || r.ID != id || r.BlockNumber != f.Block.Number || r.BlockTimeStamp != f.Block.Timestamp || r.Resource == nil {
			return fail("unbound receipt %d", i)
		}
		size, e := bandwidth.BillableSize(tx, policy.SupportVM)
		if e != nil || size <= 0 || len(tx.Signature) == 0 {
			return fail("invalid signed wire transaction %d", i)
		}
		entry := tx.RawData.Contract[0]
		m, e := entry.Parameter.UnmarshalNew()
		if e != nil {
			return fail("invalid payload %d", i)
		}
		ownerOp, ok := m.(interface{ GetOwnerAddress() []byte })
		if !ok || entry.Type.String() != string(m.ProtoReflect().Descriptor().Name()) {
			return fail("invalid payer %d", i)
		}
		owner := hex.EncodeToString(ownerOp.GetOwnerAddress())
		var to string
		var amount int64
		vm := false
		switch op := m.(type) {
		case *core.TransferContract:
			to = hex.EncodeToString(op.ToAddress)
			amount = op.Amount
			if amount <= 0 || to == owner {
				return fail("unsupported transfer %d", i)
			}
		case *core.TransferAssetContract:
			to = hex.EncodeToString(op.ToAddress)
		case *core.DelegateResourceContract, *core.UnDelegateResourceContract:
		case *core.TriggerSmartContract:
			if op.CallValue != 0 || op.CallTokenValue != 0 {
				return fail("nonzero VM call value at %d", i)
			}
			vm = true
			rep.VMTransactions++
		default:
			return fail("unsupported native fee decomposition at %d: %s", i, entry.Type)
		}
		birth, creates := births[i]
		v := BandwidthVector{ID: id, Size: size, Creates: creates, CoveredUnits: int64(size), BurnSun: int64(size) * policy.BytePrice}
		activation, multi, memo := int64(0), int64(0), int64(0)
		if creates {
			if birth.Address != to || amount <= 0 {
				return fail("activation address mismatch at %d", i)
			}
			v.CoveredUnits *= policy.CreateRate
			v.BurnSun = policy.CreatePrice
			activation = policy.ActivationFee
			rep.Activations++
		}
		if len(tx.Signature) > 1 {
			multi = policy.MultiSignFee
			rep.MultiSignatureTransactions++
		}
		if len(tx.RawData.Data) > 0 {
			memo = policy.MemoFee
		}
		ops := traces[id]
		candidates := make([]wireSplit, 0, 2)
		for _, burned := range []bool{false, true} {
			rest := ops
			take := func(a string, n int64) bool {
				if len(rest) == 0 || rest[0] != (wirePart{a, n}) {
					return false
				}
				rest = rest[1:]
				return true
			}
			c := wireSplit{net: v.CoveredUnits}
			if burned {
				c.net = 0
				c.netFee = v.BurnSun
				if !take(owner, -c.netFee) {
					continue
				}
			}
			if multi > 0 && !take(owner, -multi) || memo > 0 && !take(owner, -memo) {
				continue
			}
			if amount > 0 {
				if !take(owner, -(amount+activation)) || !take(to, amount) {
					continue
				}
			}
			if vm && len(rest) > 0 {
				if len(rest) != 1 || rest[0].address != owner || rest[0].amount >= 0 || rest[0].amount < -tx.RawData.FeeLimit || rest[0].amount%policy.EnergyPrice != 0 {
					continue
				}
				c.energy = -rest[0].amount
				rest = rest[1:]
			}
			if len(rest) != 0 {
				continue
			}
			c.fee = c.netFee + multi + activation + memo + c.energy
			candidates = append(candidates, c)
		}
		if len(candidates) == 0 {
			return fail("no decomposition of independent native trace at %d (%s)", i, id)
		}
		if len(candidates) == 1 {
			rep.UniqueTraceSplits++
		} else {
			rep.AmbiguousTraceTxIDs = append(rep.AmbiguousTraceTxIDs, id)
			if candidates[0].fee != candidates[1].fee {
				return fail("ambiguous total fee at %d", i)
			}
		}
		actual := wireSplit{r.Resource.NetUsage, r.Resource.NetFee, r.Resource.EnergyFee, r.Fee}
		if !slices.Contains(candidates, actual) {
			return fail("receipt differs at %d %s: observed %+v; trace allows %+v", i, id, actual, candidates)
		}
		if p := rep.OptimizedFeeProjection; p != nil {
			lo, hi := candidates[0].netFee, candidates[0].netFee
			for _, c := range candidates[1:] {
				lo = min(lo, c.netFee)
				hi = max(hi, c.netFee)
			}
			p.TraceFeeBurnSun += candidates[0].fee
			if creates {
				if lo != hi {
					return fail("ambiguous creation bandwidth at %d", i)
				}
				p.TraceCreateAccountCostSun += lo
			} else {
				p.TraceTransactionCostMinSun += lo
				p.TraceTransactionCostMaxSun += hi
				p.ReceiptTransactionCostSun += actual.netFee
			}
		}
		rep.Transactions++
		rep.BillableBytes += int64(size)
		rep.NetUsage += actual.net
		rep.NetFeeSun += actual.netFee
		rep.ActivationFeeSun += activation
		rep.MultiSignFeeSun += multi
		rep.MemoFeeSun += memo
		rep.ReceiptEnergyBurnSun += actual.energy
		rep.TraceTotalFeeSun += candidates[0].fee
		if actual.netFee > 0 {
			rep.Burned++
		} else {
			rep.Covered++
		}
		vectors = append(vectors, v)
	}
	if f.assetEvidence != nil {
		rep.AssetSponsorship, err = f.auditAssetSponsorship(block, policy)
		if err != nil {
			return fail("asset sponsorship: %v", err)
		}
		if a := rep.AssetSponsorship; a.SponsorExcluded == a.Transfers {
			rep.NotVerified[0] = "historical payer free vs staked allocation, raw issuer quotas and recovery (issuer charges excluded separately)"
		}
	}
	return rep, policy, vectors, nil
}
