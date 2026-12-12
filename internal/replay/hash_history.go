package replay

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type historyObservation struct {
	Source, Runtime string
	Contract        struct {
		Name          string
		Address       string `json:"contract_address"`
		Origin        string `json:"origin_address"`
		CallerPercent int64  `json:"consume_user_resource_percent"`
	}
}

type hashHistoryEvidence struct {
	SchemaVersion          int
	Source, Parent, Target string
	Headers                []BlockFixture
	LaterObservations      []historyObservation
}

// HashHistoryAudit predicts the ring from linked headers, conditional on
// installation. A digest covers all 8191 words in increasing slot order;
// neither digest is an authenticated state root.
type HashHistoryAudit struct {
	First        int64  `json:"first"`
	Last         int64  `json:"last"`
	Headers      int    `json:"headers"`
	Slot         uint64 `json:"slot"`
	PreviousID   string `json:"previousID"`
	WrittenID    string `json:"writtenID"`
	ParentDigest string `json:"parentDigest"`
	ChildDigest  string `json:"childDigest"`
	Scope        string `json:"scope"`
}

// The signed references have already been validated. Continue at exactly
// their oldest parent; no newer hash, tip query or receipt may seed a slot.
func (f *ContractBlockFixture) auditHashHistory() (*HashHistoryAudit, error) {
	extra := f.hashHistory
	if extra == nil {
		if f.HashHistorySHA256 != "" {
			return nil, errors.New("missing hash history companion")
		}
		return nil, nil
	}
	recent := f.headers.Headers
	if f.ParentHeader.Number < block.HistoryWindow || len(recent) == 0 || extra.SchemaVersion != 1 || extra.Parent != f.ParentHeader.BlockID || extra.Target != f.Block.BlockID || extra.Source != "https://apilist.tronscanapi.com/api/block" || len(extra.Headers) == 0 || len(recent)+len(extra.Headers) != block.HistoryWindow+1 || len(extra.LaterObservations) != 2 || f.wire == nil {
		return nil, errors.New("incomplete or foreign TIP-2935 history")
	}
	for i, endpoint := range []string{"http://13.228.119.63:8090/wallet/getcontractinfo", "http://18.139.193.235:8090/wallet/getcontractinfo"} {
		row := extra.LaterObservations[i]
		c := row.Contract
		if row.Source != endpoint || row.Runtime != block.HistoryRuntime || c.Address != block.HistoryAddress || c.Origin != block.HistoryDeployer || c.Name != "BlockHashHistory" || c.CallerPercent != 100 {
			return nil, errors.New("inconsistent TIP-2935 identity observation")
		}
	}
	newest := recent[0]
	older := recent[len(recent)-1]
	for _, h := range extra.Headers {
		if h.Number != older.Number-1 || h.BlockID != older.ParentHash || h.Timestamp >= older.Timestamp || len(h.Transactions) != 0 {
			return nil, fmt.Errorf("disconnected history header at %d", h.Number)
		}
		if err := checkEvidenceHeader(h); err != nil {
			return nil, err
		}
		older = h
	}
	// Require an approved proposal well before even the oldest retained ID.
	// This does not assert deployment (which has a separate collision guard).
	policy, err := f.wire.policy(&older)
	if err != nil {
		return nil, fmt.Errorf("TIP-2935 window policy: %w", err)
	}
	if policy.AllowTvmPrague != 1 || policy.AllowTvmShanghai != 1 {
		return nil, errors.New("TIP-2935 window predates required governance")
	}
	a := &HashHistoryAudit{First: older.Number, Last: newest.Number, Headers: len(recent) + len(extra.Headers), Slot: uint64(newest.Number) % block.HistoryWindow, PreviousID: older.BlockID, WrittenID: newest.BlockID, Scope: "Predicted from linked headers under native installation. Later runtime observations are not historical database rows."}
	words := make([]byte, 32*block.HistoryWindow)
	put := func(h BlockFixture) {
		offset := int(h.Number%block.HistoryWindow) * 32
		id, _ := hex.DecodeString(h.BlockID) // checked against serialized protobuf above
		copy(words[offset:offset+32], id)
	}
	for _, h := range extra.Headers {
		put(h)
	}
	for _, h := range recent[1:] {
		put(h)
	}
	a.ParentDigest = fmt.Sprintf("%x", sha256.Sum256(words))
	put(newest)
	a.ChildDigest = fmt.Sprintf("%x", sha256.Sum256(words))
	return a, nil
}

// HistoryHeaders returns protobuf header projections in oldest-first order
// for the independent JVM oracle. It never populates any checkpoint row.
func (f *ContractBlockFixture) HistoryHeaders() ([]*core.BlockHeader, error) {
	if f.headers == nil || f.hashHistory == nil {
		return nil, errors.New("no complete header interval")
	}
	var result []*core.BlockHeader
	for _, part := range [][]BlockFixture{f.hashHistory.Headers, f.headers.Headers} {
		for i := len(part) - 1; i >= 0; i-- {
			h, err := part[i].CapturedHeader()
			if err != nil {
				return nil, err
			}
			result = append(result, h)
		}
	}
	return result, nil
}
