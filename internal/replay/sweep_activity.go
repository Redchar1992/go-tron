package replay

// The signed sweep cohort is a historical reference for native parent reads,
// not a patch to the state database. In particular an energy grant is not a
// clock write, and a recall does not necessarily clear the receiver's debt.

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/merkle"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

const (
	sweepToken           = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	sweepTo              = "417452f02038a6039b730c7ec929a3380ff1b4a6e7"
	sweepDelegator       = "41208227e02dfe6742caa77d0e42eb96141e8c9913"
	sweepPrincipal int64 = 7593000000
)

type energyHistory struct {
	SchemaVersion                 int
	Target, Parent, EarlierParent string
	PackedHeaders                 []byte
	Activity                      []struct {
		First, Last           int64
		SHA256, ChargesSHA256 string
		InternalHits          *int
		Calls                 []indexedCall
	}
	Accounts []activityAccount
}

type indexedCall struct {
	Stake    int64
	Height   int64
	Position int
	TxID     string
}
type activityAccount struct {
	Index              int
	Owner, TxID, Query string
	HasNext            *bool
	PageSize           int
	Older              *struct {
		Number, Timestamp int64
		TxID              string
	}
	Rows []activityRow
}

type activityRow struct {
	Number int64
	Tx     TxFixture
	Proof  *struct {
		Position, Count int
		Siblings        []string
	}
	EventPosition *int
	Usage         *struct{ Stake, Total, Fee *int64 }
}

// EnergyRound retains the signed inputs for independent checks. Charge and
// recall use the previous block's head slot, not the transaction timestamp.
type EnergyRound struct {
	GrantHeight, ChargeHeight, RecallHeight int64
	ChargeSlot, RecallSlot                  int64
	StakeUsage                              int64
	Recall                                  TxFixture
}

type EnergyPayer struct {
	Index          int           `json:"index"`
	Address        string        `json:"address"`
	GrantSun       int64         `json:"grantSun"`
	Triggers       int           `json:"priorTriggers"`
	LastRecallSlot int64         `json:"lastRecallSlot,omitempty"`
	Rounds         []EnergyRound `json:"-"`
}

type EnergyActivityAudit struct {
	First          int64         `json:"first"`
	ParentSlot     int64         `json:"parentSlot"`
	Headers        int           `json:"headers"`
	Proofs         int           `json:"inclusions"`
	Grants         int           `json:"energyGrants"`
	Recalls        int           `json:"energyRecalls"`
	Triggers       int           `json:"priorTriggers"`
	NoRecentWriter int           `json:"withoutIndexedWriter"`
	Payers         []EnergyPayer `json:"payers"`
	Scope          string        `json:"scope"`
}

// AuditEnergyActivity is only called by the strict checkpoint path. This
// supplement never changes diagnostic scope or supplies a VM budget.
func (f *ContractBlockFixture) AuditEnergyActivity(path string) (*EnergyActivityAudit, error) {
	if f.EnergyActivitySHA256 == "" {
		return nil, nil
	}
	var h energyHistory
	if err := readBoundEvidence(path, ".energy-activity.json.gz", f.EnergyActivitySHA256, &h); err != nil {
		return nil, err
	}
	chain, err := h.headers(f)
	if err != nil {
		return nil, err
	}
	return h.audit(f, chain)
}

// The older extension stores only milliseconds, version, producer and Merkle
// root per height. The predecessor of each next header is COMPUTED locally.
// The resulting ID must meet the already retained 8,192-header ancestry.
func (h *energyHistory) headers(f *ContractBlockFixture) ([]BlockFixture, error) {
	const stride = 8 + 1 + 21 + 32
	const older = resource.DefaultWindowSlots - (block.HistoryWindow + 1)
	if h.SchemaVersion != 1 || f.ParentHeader == nil || h.Target != f.Block.BlockID || h.Parent != f.Block.ParentHash || h.Parent != f.ParentHeader.BlockID ||
		f.Block.Number != 86495208 || f.headers == nil || f.hashHistory == nil || len(f.headers.Headers)+len(f.hashHistory.Headers) != block.HistoryWindow+1 ||
		len(h.PackedHeaders) != int(older)*stride {
		return nil, errors.New("unbound sweep recovery history")
	}
	first := f.Block.Number - resource.DefaultWindowSlots
	hash, e := hex.DecodeString(h.EarlierParent)
	if e != nil || len(hash) != 32 || binary.BigEndian.Uint64(hash) != uint64(first-1) {
		return nil, errors.New("foreign recovery start")
	}
	prev := h.EarlierParent
	chain := make([]BlockFixture, 0, resource.DefaultWindowSlots)
	for data := h.PackedHeaders; len(data) > 0; data = data[stride:] {
		b := BlockFixture{Number: first + int64(len(chain)), Timestamp: int64(binary.BigEndian.Uint64(data)), Version: int32(data[8]), ParentHash: prev,
			WitnessAddress: hex.EncodeToString(data[9:30]), TxTrieRoot: hex.EncodeToString(data[30:stride])}
		if b.Version != 37 || data[9] != 0x41 {
			return nil, fmt.Errorf("invalid recovery producer or version at %d", b.Number)
		}
		header, e := b.CapturedHeader()
		if e != nil {
			return nil, e
		}
		id, e := block.IDFromHeaderRaw(header.RawData)
		if e != nil {
			return nil, e
		}
		b.BlockID = hex.EncodeToString(id)
		chain = append(chain, b)
		prev = b.BlockID
	}
	for _, part := range [][]BlockFixture{f.hashHistory.Headers, f.headers.Headers} {
		for j := len(part) - 1; j >= 0; j-- {
			b := part[j]
			if b.ParentHash != prev || len(b.Transactions) != 0 || checkEvidenceHeader(b) != nil {
				return nil, fmt.Errorf("disconnected recovery header %d", b.Number)
			}
			chain = append(chain, b)
			prev = b.BlockID
		}
	}
	var stamp int64
	for j, b := range chain {
		if b.Number != first+int64(j) || b.Timestamp <= stamp || b.Timestamp%resource.BlockProducedIntervalMs != 0 {
			return nil, fmt.Errorf("noncanonical recovery clock %d", b.Number)
		}
		stamp = b.Timestamp
	}
	if prev != h.Parent || stamp != f.ParentHeader.Timestamp || stamp >= f.Block.Timestamp {
		return nil, errors.New("wrong recovery parent")
	}
	return chain, nil
}

func (h *energyHistory) index(first, end int64) (map[string]indexedCall, error) {
	out := map[string]indexedCall{}
	next := first
	for _, p := range h.Activity {
		digest, err := hex.DecodeString(p.SHA256)
		charges, ce := hex.DecodeString(p.ChargesSHA256)
		if p.First != next || p.Last < p.First || p.Last >= end || p.InternalHits == nil || *p.InternalHits != 0 || err != nil || len(digest) != 32 || ce != nil || len(charges) != 32 || bytes.Equal(charges, digest) {
			return nil, errors.New("open or nonempty internal activity interval")
		}
		var prior indexedCall
		for _, c := range p.Calls {
			if _, dup := out[c.TxID]; dup || c.Stake <= 0 || c.Height < p.First || c.Height > p.Last || c.Height < prior.Height || c.Position < 0 || (c.Height == prior.Height && c.Position <= prior.Position) {
				return nil, errors.New("invalid trigger position in recovery index")
			}
			out[c.TxID] = c
			prior = c
		}
		next = p.Last + 1
	}
	if next != end || len(out) != 84 {
		return nil, errors.New("incomplete prior trigger index")
	}
	return out, nil
}

func directSweep(tf TxFixture, owner []byte) bool {
	tx, err := signedOwnerTx(tf, owner)
	if err != nil {
		return false
	}
	op := tx.RawData.Contract[0]
	var c core.TriggerSmartContract
	if op.Type != core.Transaction_Contract_TriggerSmartContract || op.PermissionId != 0 || op.Parameter.UnmarshalTo(&c) != nil {
		return false
	}
	return len(tx.RawData.Data) == 0 && tx.RawData.FeeLimit == 50000000 && hex.EncodeToString(c.ContractAddress) == sweepToken &&
		c.CallValue == 0 && c.CallTokenValue == 0 && c.TokenId == 0 && len(c.Data) == 68 &&
		hex.EncodeToString(c.Data[:36]) == "a9059cbb000000000000000000000000"+sweepTo[2:] && !bytes.Equal(c.Data[36:], make([]byte, 32))
}

func (h *energyHistory) audit(f *ContractBlockFixture, chain []BlockFixture) (*EnergyActivityAudit, error) {
	if len(h.Accounts) != 62 || len(chain) != int(resource.DefaultWindowSlots) {
		return nil, errors.New("incomplete recovery cohort")
	}
	r := &EnergyActivityAudit{First: chain[0].Number, Headers: len(chain), ParentSlot: resource.HeadSlot(f.ParentHeader.Timestamp, 0),
		Scope: "Signed historical actions, not parent state. Public index coverage and no unobserved sponsor writes are required for clock predictions. Grant floors are not net energy."}
	index, err := h.index(r.First, f.Block.Number)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	prior := -1
	for _, a := range h.Accounts {
		raw, e := hex.DecodeString(a.Owner)
		addr, ae := address.FromBytes(raw)
		if e != nil || ae != nil || addr.Hex() != a.Owner || a.Owner == sweepTo || a.Owner == sweepDelegator || seen[a.Owner] || a.Index <= prior || a.Index >= len(f.Block.Transactions) ||
			f.Block.Transactions[a.Index].TxID != a.TxID || !directSweep(f.Block.Transactions[a.Index], raw) {
			return nil, fmt.Errorf("invalid sweep owner at %d", a.Index)
		}
		prior = a.Index
		seen[a.Owner] = true
		url := fmt.Sprintf("https://api.trongrid.io/v1/accounts/%s/transactions?only_confirmed=true&min_timestamp=0&max_timestamp=%d&order_by=block_timestamp%%2Cdesc&limit=200", addr.Base58(), f.Block.Timestamp-1)
		if a.Query != url || a.HasNext == nil || a.PageSize < 1 || a.PageSize > 200 || (*a.HasNext && a.PageSize != 200) ||
			len(a.Rows) == 0 || len(a.Rows) > a.PageSize || (a.Older != nil) != (a.PageSize > len(a.Rows)) || a.PageSize == 200 && a.Older == nil {
			return nil, fmt.Errorf("unclosed address history %d", a.Index)
		}
		if b := a.Older; b != nil && (b.Number >= r.First || b.Number <= 0 || b.Timestamp >= chain[0].Timestamp || b.Timestamp <= 0 || len(b.TxID) != 64) {
			return nil, fmt.Errorf("invalid older history boundary %d", a.Index)
		}
		p, err := a.trace(chain, index, seen)
		if err != nil {
			return nil, fmt.Errorf("payer %d: %w", a.Index, err)
		}
		r.Grants += len(p.Rounds) + 1
		r.Recalls += len(p.Rounds)
		r.Triggers += p.Triggers
		if p.LastRecallSlot == 0 {
			r.NoRecentWriter++
		}
		r.Payers = append(r.Payers, *p)
	}
	if len(index) != 0 {
		return nil, errors.New("historical calls absent from signed activity")
	}
	// An entire unused grant/recall pair (#305) could disappear while
	// the trigger index still reconciles. Require the full pinned cohort.
	if r.Recalls != 85 || r.Grants != 147 || r.NoRecentWriter != 44 {
		return nil, errors.New("incomplete signed grant/recall history")
	}
	r.Proofs = r.Grants + r.Recalls + r.Triggers
	return r, nil
}

func (r activityRow) inclusion(b BlockFixture, tx *core.Transaction) error {
	p := r.Proof
	if p == nil || p.Count <= 0 || len(tx.Ret) != 1 || tx.Ret[0].ContractRet != core.Transaction_Result_SUCCESS || tx.Ret[0].Ret != core.Transaction_Result_SUCESS {
		return errors.New("missing successful historical leaf")
	}
	root, err := hex.DecodeString(b.TxTrieRoot)
	if err != nil {
		return err
	}
	leaf, err := block.TxMerkleHash(tx)
	if err != nil {
		return err
	}
	var siblings [][]byte
	for _, s := range p.Siblings {
		item, e := hex.DecodeString(s)
		if e != nil {
			return e
		}
		siblings = append(siblings, item)
	}
	if !merkle.VerifyProof(root, leaf, p.Position, p.Count, siblings) {
		return fmt.Errorf("unbound activity at %d/%d", r.Number, p.Position)
	}
	return nil
}

// trace replays the chronology, not a guessed initial stake. Two adjacent
// D/U operations with no charge between them still write a receiver clock.
func (a *activityAccount) trace(chain []BlockFixture, index map[string]indexedCall, seen map[string]bool) (*EnergyPayer, error) {
	payer, err := hex.DecodeString(a.Owner)
	if err != nil {
		return nil, err
	}
	source, _ := hex.DecodeString(sweepDelegator)
	p := &EnergyPayer{Index: a.Index, Address: a.Owner}
	var open *EnergyRound
	var last, lastEnergy int64
	for _, row := range a.Rows {
		i := row.Number - chain[0].Number
		if i < 0 || i >= int64(len(chain)) || row.Number < last || seen[row.Tx.TxID] {
			return nil, errors.New("duplicate, unordered or foreign operation")
		}
		last = row.Number
		seen[row.Tx.TxID] = true
		tx, e := row.Tx.BuildTx()
		if e != nil || len(tx.RawData.Contract) != 1 {
			return nil, errors.New("unknown account operation")
		}
		wire, e := hex.DecodeString(row.Tx.RawDataHex)
		if e != nil || fmt.Sprintf("%x", sha256.Sum256(wire)) != row.Tx.TxID {
			return nil, errors.New("unbound account transaction")
		}
		op := tx.RawData.Contract[0]
		msg, e := op.Parameter.UnmarshalNew()
		if e != nil || string(msg.ProtoReflect().Descriptor().Name()) != op.Type.String() {
			return nil, errors.New("mistyped operation")
		}
		// Classify by decoded protocol operation, never by a missing proof or
		// the publisher's type label. Incoming transfers cannot reset Energy.
		var receiver []byte
		var kind core.ResourceCode
		switch m := msg.(type) {
		case *core.TransferContract:
			receiver = m.ToAddress
		case *core.TransferAssetContract:
			receiver = m.ToAddress
		case *core.DelegateResourceContract:
			receiver, kind = m.ReceiverAddress, m.Resource
		case *core.UnDelegateResourceContract:
			receiver, kind = m.ReceiverAddress, m.Resource
		case *core.TriggerSmartContract:
			receiver, kind = m.OwnerAddress, core.ResourceCode_ENERGY
		default:
			return nil, errors.New("unmodeled native operation")
		}
		if !bytes.Equal(receiver, payer) {
			return nil, errors.New("unrelated or outbound principal change")
		}
		if kind == core.ResourceCode_BANDWIDTH {
			if row.Proof != nil || row.Usage != nil || row.EventPosition != nil {
				return nil, errors.New("unexpected energy attribution")
			}
			continue
		}
		if kind != core.ResourceCode_ENERGY || i == 0 || row.Number <= lastEnergy || op.PermissionId != 0 {
			return nil, errors.New("ambiguous energy chronology")
		}
		lastEnergy = row.Number
		if e := row.inclusion(chain[i], tx); e != nil {
			return nil, e
		}
		before := resource.HeadSlot(chain[i-1].Timestamp, 0)
		if op.Type != core.Transaction_Contract_TriggerSmartContract {
			if _, e = signedOwnerTx(row.Tx, source); e != nil || row.Usage != nil || row.EventPosition != nil {
				return nil, errors.New("foreign or billed delegation")
			}
		}
		switch m := msg.(type) {
		case *core.DelegateResourceContract:
			if open != nil || m.Balance != sweepPrincipal || m.Lock || m.LockPeriod != 0 {
				return nil, errors.New("wrong or overlapping energy grant")
			}
			open = &EnergyRound{GrantHeight: row.Number}
		case *core.TriggerSmartContract:
			pos, ok := index[row.Tx.TxID]
			u := row.Usage
			if !ok || pos.Height != row.Number || pos.Position != row.Proof.Position || row.EventPosition == nil || *row.EventPosition != pos.Position ||
				open == nil || open.ChargeHeight != 0 || !directSweep(row.Tx, payer) || u == nil || u.Stake == nil || u.Total == nil || u.Fee == nil ||
				*u.Stake != pos.Stake || *u.Total != *u.Stake || *u.Fee != 0 {
				return nil, errors.New("unbound earlier energy charge")
			}
			delete(index, row.Tx.TxID)
			open.ChargeHeight, open.ChargeSlot, open.StakeUsage = row.Number, before, *u.Stake
			p.Triggers++
		case *core.UnDelegateResourceContract:
			if open == nil || m.Balance != sweepPrincipal {
				return nil, errors.New("unpaired recall")
			}
			open.RecallHeight, open.RecallSlot, open.Recall = row.Number, before, row.Tx
			p.Rounds = append(p.Rounds, *open)
			p.LastRecallSlot = before
			open = nil
		}
	}
	if open == nil || open.GrantHeight != chain[len(chain)-1].Number-6 || open.ChargeHeight != 0 {
		return nil, errors.New("missing final grant interval")
	}
	p.GrantSun = sweepPrincipal
	return p, nil
}
