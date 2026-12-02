package replay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/merkle"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

type assetObservation struct {
	ID, Name string
	Owner    string `json:"owner_address"`
	Start    int64  `json:"start_time"`
	Supply   int64  `json:"total_supply"`
	// Capture expands a default scalar from the full native Wallet protobuf.
	// The normalized observation itself must carry an explicit value.
	Last *int64 `json:"public_latest_free_net_time"`
}
type assetView struct {
	Source                string
	Before, After, Target BlockFixture
	Records               map[string]assetObservation
}
type indexedSignedTx struct {
	Tx                TxFixture
	Number, Timestamp int64
}
type issuedAsset struct {
	ID, Issuer, Discovery, HistoryURL, ThroughTx string
	HasNext                                      *bool
	PageSize, Index, Count                       int
	ThroughTime                                  int64
	CompleteRows                                 []indexedSignedTx
	Birth                                        BlockFixture
	Tx                                           TxFixture
	Siblings                                     []string
	Allocation                                   []struct {
		ID, AssetIssueID            string
		BlockNumber, BlockTimeStamp int64
	}
}
type assetHistory struct {
	SchemaVersion     int
	Parent, Target    string
	AllocationSources []string
	SolidViews        []assetView
	Issues            []issuedAsset
}
type AssetLaneEvidence struct {
	AssetID                     string `json:"assetID"`
	IssuanceHeight              int64  `json:"issuanceHeight"`
	IssuanceTxID                string `json:"issuanceTxID"`
	Transfers                   int    `json:"transfers"`
	CompleteIssuerHistory       bool   `json:"completeIssuerHistory"`
	DisabledByHistoricalLimits  bool   `json:"disabledByHistoricalLimits"`
	ExcludedByLaterSponsorClock bool   `json:"excludedByLaterSponsorClock"`
}
type AssetSponsorshipAudit struct {
	Transfers                int                 `json:"transfers"`
	SponsorExcluded          int                 `json:"sponsorExcluded"`
	HistoricalLimitsDisabled int                 `json:"historicalLimitsDisabled"`
	Assets                   []AssetLaneEvidence `json:"assets"`
	Scope                    string              `json:"scope"`
}

func checkEvidenceHeader(h BlockFixture) error {
	raw, e := h.CapturedHeader()
	if e != nil {
		return e
	}
	id, e := block.IDFromHeaderRaw(raw.RawData)
	if e != nil || hex.EncodeToString(id) != h.BlockID {
		return fmt.Errorf("unbound header %d", h.Number)
	}
	return nil
}

// Bind the actual signer, signed parameter and inclusion leaf independently.
// A transaction-info's ID or a metadata name by itself is not an issuance.
func signedOwnerTx(tf TxFixture, owner []byte) (*core.Transaction, error) {
	tx, e := tf.BuildTx()
	if e != nil {
		return nil, e
	}
	raw, e := hex.DecodeString(tf.RawDataHex)
	if e != nil {
		return nil, e
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != tf.TxID || len(tx.Signature) != 1 || !crypto.VerifyTransactionSignature(sum[:], tx.Signature[0], owner) || len(tx.RawData.Contract) != 1 {
		return nil, fmt.Errorf("invalid owner signature or ID %s", tf.TxID)
	}
	c := tx.RawData.Contract[0]
	msg, e := c.Parameter.UnmarshalNew()
	if e != nil {
		return nil, e
	}
	p, ok := msg.(interface{ GetOwnerAddress() []byte })
	if !ok || !bytes.Equal(p.GetOwnerAddress(), owner) || c.Type.String() != string(msg.ProtoReflect().Descriptor().Name()) {
		return nil, fmt.Errorf("foreign signed operation %s", tf.TxID)
	}
	return tx, nil
}

func (s issuedAsset) issuance(policy WirePolicy, target BlockFixture) (*core.AssetIssueContract, error) {
	who, e := address.FromBase58(s.Issuer)
	if e != nil {
		return nil, e
	}
	tx, e := signedOwnerTx(s.Tx, who.Bytes())
	if e != nil {
		return nil, e
	}
	var issue core.AssetIssueContract
	c := tx.RawData.Contract[0]
	if c.Type != core.Transaction_Contract_AssetIssueContract || c.Parameter.UnmarshalTo(&issue) != nil || issue.TotalSupply <= 0 || issue.PublicLatestFreeNetTime != 0 || len(tx.Ret) != 1 || tx.Ret[0].GetContractRet() != core.Transaction_Result_SUCCESS {
		return nil, fmt.Errorf("not confirmed fresh asset issuance %s", s.ID)
	}
	if e := checkEvidenceHeader(s.Birth); e != nil {
		return nil, e
	}
	root, e := hex.DecodeString(s.Birth.TxTrieRoot)
	if e != nil {
		return nil, e
	}
	leaf, e := block.TxMerkleHash(tx)
	if e != nil {
		return nil, e
	}
	var proof [][]byte
	for _, h := range s.Siblings {
		p, e := hex.DecodeString(h)
		if e != nil {
			return nil, e
		}
		proof = append(proof, p)
	}
	if !merkle.VerifyProof(root, leaf, s.Index, s.Count, proof) || s.Birth.Number >= target.Number || s.Birth.Timestamp <= policy.AssetIDActivationMS || policy.AssetIDActivationMS <= 0 || s.Birth.Timestamp >= target.Timestamp {
		return nil, fmt.Errorf("invalid post-ID-migration issuance proof %s", s.ID)
	}
	if len(s.Allocation) != 2 || s.Allocation[0] != s.Allocation[1] {
		return nil, fmt.Errorf("conflicting native allocation %s", s.ID)
	}
	a := s.Allocation[0]
	if a.AssetIssueID != s.ID || a.ID != s.Tx.TxID || a.BlockNumber != s.Birth.Number || a.BlockTimeStamp != s.Birth.Timestamp {
		return nil, fmt.Errorf("unbound assigned ID %s", s.ID)
	}
	return &issue, nil
}

// We assert unchanged limits ONLY for a complete, strictly scoped issuer page
// with no UpdateAssetContract. For a truncated page even matching birth/head
// limits do not show that the value remained constant.
func (s issuedAsset) unchanged(target BlockFixture, owner []byte) (bool, error) {
	url := fmt.Sprintf("https://api.trongrid.io/v1/accounts/%s/transactions?only_from=true&only_confirmed=true&min_timestamp=%d&max_timestamp=%d&order_by=block_timestamp%%2Casc&limit=200", s.Issuer, s.Birth.Timestamp, target.Timestamp)
	end, e := hex.DecodeString(s.ThroughTx)
	if s.Discovery != "https://apilist.tronscanapi.com/api/token?id="+s.ID || s.HistoryURL != url || s.HasNext == nil || s.PageSize < 1 || s.PageSize > 200 || len(end) != 32 || e != nil || s.ThroughTime < s.Birth.Timestamp || s.ThroughTime > target.Timestamp {
		return false, fmt.Errorf("invalid issuer history boundary %s", s.ID)
	}
	if *s.HasNext {
		if len(s.CompleteRows) != 0 {
			return false, fmt.Errorf("partial history marked complete")
		}
		return false, nil
	}
	if s.PageSize == 200 || s.CompleteRows == nil || s.PageSize != len(s.CompleteRows) {
		return false, fmt.Errorf("truncated issuer activity")
	}
	seen := map[string]bool{}
	births := 0
	updated := false
	prevT, prevH := s.Birth.Timestamp, s.Birth.Number
	for _, row := range s.CompleteRows {
		tx, e := signedOwnerTx(row.Tx, owner)
		if e != nil {
			return false, e
		}
		if seen[row.Tx.TxID] || row.Number < prevH || row.Timestamp < prevT || row.Number > target.Number || row.Timestamp > target.Timestamp {
			return false, fmt.Errorf("unordered issuer history %s", s.ID)
		}
		prevT, prevH = row.Timestamp, row.Number
		seen[row.Tx.TxID] = true
		switch tx.RawData.Contract[0].Type {
		case core.Transaction_Contract_AssetIssueContract:
			if row.Tx.TxID != s.Tx.TxID || row.Number != s.Birth.Number || row.Timestamp != s.Birth.Timestamp {
				return false, fmt.Errorf("unrelated issuance in history")
			}
			births++
		case core.Transaction_Contract_UpdateAssetContract:
			updated = true // do not infer its outcome
		}
	}
	if births != 1 || prevT != s.ThroughTime || s.CompleteRows[len(s.CompleteRows)-1].Tx.TxID != s.ThroughTx {
		return false, fmt.Errorf("issuer history missing its birth or end")
	}
	return !updated, nil
}

func (f *ContractBlockFixture) auditAssetSponsorship(b *core.Block, p WirePolicy) (*AssetSponsorshipAudit, error) {
	h := f.assetEvidence
	if h == nil || h.SchemaVersion != 1 || h.Parent != f.ParentHeader.BlockID || h.Target != f.Block.BlockID || len(h.SolidViews) != 2 || !slices.Equal(h.AllocationSources, f.wire.Sources) {
		return nil, fmt.Errorf("missing or foreign issuer sources")
	}
	counts := map[string]int{}
	owners := map[string]map[string]bool{}
	for _, tx := range b.Transactions {
		for _, c := range tx.RawData.Contract {
			if c.Type != core.Transaction_Contract_TransferAssetContract {
				continue
			}
			var op core.TransferAssetContract
			if e := c.Parameter.UnmarshalTo(&op); e != nil {
				return nil, e
			}
			id := string(op.AssetName)
			counts[id]++
			if owners[id] == nil {
				owners[id] = map[string]bool{}
			}
			owners[id][string(op.OwnerAddress)] = true
		}
	}
	if len(h.Issues) == 0 || len(counts) != len(h.Issues) {
		return nil, fmt.Errorf("missing signed asset IDs")
	}
	nodes := []string{"http://13.228.119.63:8091/walletsolidity", "http://18.139.193.235:8091/walletsolidity"}
	for i, v := range h.SolidViews {
		for _, a := range []BlockFixture{v.Before, v.After, v.Target} {
			if e := checkEvidenceHeader(a); e != nil {
				return nil, e
			}
		}
		if v.Source != nodes[i] || len(v.Records) != len(counts) || v.Target.BlockID != h.Target || v.Target.Number != f.Block.Number || v.Before.Number <= f.Block.Number || v.Before.Timestamp <= f.Block.Timestamp || v.After.Number < v.Before.Number || v.After.Timestamp < v.Before.Timestamp || v.After.Number == v.Before.Number && v.After.BlockID != v.Before.BlockID {
			return nil, fmt.Errorf("unbound solid observation %d", i)
		}
	}
	result := &AssetSponsorshipAudit{Scope: "Only the issuer lane. A closed issuer index is not a state root. Later monotone clocks exclude charges, not historical mutable limits; free/staked/burn allocation and whole-block execution are separate."}
	slot := resource.HeadSlot(f.ParentHeader.Timestamp, 0)
	last := ""
	for _, s := range h.Issues {
		n := counts[s.ID]
		if n <= 0 || s.ID <= last {
			return nil, fmt.Errorf("duplicate/foreign issue %s", s.ID)
		}
		last = s.ID
		issue, e := s.issuance(p, f.Block)
		if e != nil {
			return nil, e
		}
		unchanged, e := s.unchanged(f.Block, issue.OwnerAddress)
		if e != nil {
			return nil, e
		}
		r := AssetLaneEvidence{AssetID: s.ID, IssuanceTxID: s.Tx.TxID, IssuanceHeight: s.Birth.Number, Transfers: n, CompleteIssuerHistory: !(*s.HasNext), DisabledByHistoricalLimits: unchanged && (issue.FreeAssetNetLimit == 0 || issue.PublicFreeAssetNetLimit == 0), ExcludedByLaterSponsorClock: !owners[s.ID][string(issue.OwnerAddress)]}
		for _, v := range h.SolidViews {
			a, ok := v.Records[s.ID]
			if !ok || a.ID != s.ID || a.Name != hex.EncodeToString(issue.Name) || a.Owner != hex.EncodeToString(issue.OwnerAddress) || a.Supply != issue.TotalSupply || a.Start != issue.StartTime || a.Last == nil || *a.Last < 0 || *a.Last > resource.HeadSlot(v.After.Timestamp, 0) {
				return nil, fmt.Errorf("solid record is not the same native asset %s", s.ID)
			}
			// Successful useAssetAccountNet persists the parent's slot. UpdateAsset
			// changes limits, not this clock; Wallet.updateUsage decays only usage.
			r.ExcludedByLaterSponsorClock = r.ExcludedByLaterSponsorClock && *a.Last < slot
		}
		if r.DisabledByHistoricalLimits {
			result.HistoricalLimitsDisabled += n
		}
		if r.DisabledByHistoricalLimits || r.ExcludedByLaterSponsorClock {
			result.SponsorExcluded += n
		}
		result.Transfers += n
		result.Assets = append(result.Assets, r)
	}
	return result, nil
}
