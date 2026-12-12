package replay

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type headerEvidence struct {
	SchemaVersion                int
	Target, Parent, HeaderSource string
	Signatures                   []struct{ Source, Signature string }
	Headers                      []BlockFixture // descending: parent through oldest signed reference
}

// HeaderAdmission measures cryptographic block/reference checks, not contract execution or DPoS.
type HeaderAdmission struct {
	HashHistory                     *HashHistoryAudit `json:"inferredHashHistory,omitempty"`
	Rotation                        *WitnessRotation  `json:"observedRotation,omitempty"`
	AncestorHeaders                 int               `json:"ancestorHeaders"`
	OldestHeight                    int64             `json:"oldestHeight"`
	DistinctReferences              int               `json:"distinctReferences"`
	TAPOSMatched                    int               `json:"taposMatched"`
	WitnessDigest                   string            `json:"witnessDigest"`
	SignatureMatchesDeclaredWitness bool              `json:"signatureMatchesDeclaredWitness"`
	Scope                           string            `json:"scope"`
}

func (h *headerEvidence) signature(f *ContractBlockFixture) (string, error) {
	if h.SchemaVersion != 1 || h.Target != f.Block.BlockID || f.ParentHeader == nil || h.Parent != f.ParentHeader.BlockID || h.HeaderSource != "https://apilist.tronscanapi.com/api/block" || len(h.Signatures) != 2 {
		return "", errors.New("unbound header admission evidence")
	}
	for i, src := range []string{"http://13.228.119.63:8091/walletsolidity", "http://18.139.193.235:8091/walletsolidity"} {
		s := h.Signatures[i]
		v, e := hex.DecodeString(s.Signature)
		if e != nil || len(v) != 65 || hex.EncodeToString(v) != s.Signature || s.Source != src || s.Signature != h.Signatures[0].Signature {
			return "", errors.New("conflicting or malformed solid witness signatures")
		}
	}
	return h.Signatures[0].Signature, nil
}

// SignedBlock retains the witness signature separately from the block ID. Older
// diagnostic fixtures can omit it; native checkpoint admission never accepts its absence.
func (f *ContractBlockFixture) SignedBlock() (*core.Block, error) {
	b, e := f.Block.Build()
	if e != nil {
		return nil, e
	}
	s := f.WitnessSignature
	if f.headers != nil {
		captured, e := f.headers.signature(f)
		if e != nil {
			return nil, e
		}
		if s != "" && s != captured {
			return nil, errors.New("inline witness signature conflicts with capture")
		}
		s = captured
	}
	b.BlockHeader.WitnessSignature, e = hex.DecodeString(s)
	if e != nil || (s != "" && len(b.BlockHeader.WitnessSignature) != 65) {
		return nil, errors.New("invalid block witness signature")
	}
	return b, nil
}

func (f *ContractBlockFixture) AuditHeaderAdmission(b *core.Block) (*HeaderAdmission, error) {
	if f.headers == nil {
		return nil, nil
	}
	h := f.headers
	sig, err := h.signature(f)
	if err != nil {
		return nil, err
	}
	if hex.EncodeToString(b.GetBlockHeader().GetWitnessSignature()) != sig || len(b.GetTransactions()) == 0 {
		return nil, errors.New("incomplete signed admission target")
	}
	if e := f.Block.Check(b); e != nil {
		return nil, e
	}
	root, err := block.CalcTxTrieRoot(b.Transactions)
	if err != nil || !bytes.Equal(root, b.BlockHeader.RawData.TxTrieRoot) {
		return nil, errors.New("admission body Merkle root mismatch")
	}
	if err = checkEvidenceHeader(*f.ParentHeader); err != nil {
		return nil, err
	}
	p := f.ParentHeader.Number
	if p < 0 || p != block.Number(b)-1 || hex.EncodeToString(block.ParentHash(b)) != h.Parent {
		return nil, errors.New("wrong admission parent")
	}
	oldest := p
	used := map[string]bool{}
	for i, tx := range b.Transactions {
		lo := tx.GetRawData().GetRefBlockBytes()
		if len(lo) != 2 {
			return nil, fmt.Errorf("tx %d missing signed reference", i)
		}
		height := p - ((p - int64(binary.BigEndian.Uint16(lo))) & 0xffff)
		if height < 0 {
			return nil, errors.New("reference precedes genesis")
		}
		oldest = min(oldest, height)
		used[string(lo)] = true
	}
	if int64(len(h.Headers)) != p-oldest+1 {
		return nil, errors.New("incomplete or extraneous signed reference interval")
	}
	// Start with the candidate's actual parent, not a list of IDs supplied by an indexer.
	expected, newerTimestamp := h.Parent, b.GetBlockHeader().GetRawData().GetTimestamp()
	rows := map[string][]byte{}
	for i, a := range h.Headers {
		if a.Number != p-int64(i) || a.BlockID != expected || a.Timestamp >= newerTimestamp {
			return nil, fmt.Errorf("disconnected ancestor at %d", i)
		}
		if err := checkEvidenceHeader(a); err != nil {
			return nil, err
		}
		id, _ := hex.DecodeString(a.BlockID) // just rehashed
		k, v, _ := block.RecentReference(id)
		if used[string(k)] {
			rows[string(k)] = v
		}
		expected, newerTimestamp = a.ParentHash, a.Timestamp
	}
	for i, tx := range b.Transactions {
		if e := block.CheckTAPOS(tx.GetRawData(), func(k []byte) ([]byte, error) {
			v, ok := rows[string(k)]
			if !ok {
				return nil, errors.New("unbound recent header")
			}
			return v, nil
		}); e != nil {
			return nil, fmt.Errorf("archive tx %d: %w", i, e)
		}
	}
	raw := b.BlockHeader.RawData
	if err := consensus.VerifyWitnessSignature(b.BlockHeader, raw.WitnessAddress, crypto.VerifyTransactionSignature); err != nil {
		return nil, fmt.Errorf("signature not verified with header's declared address (delegated authority requires parent state): %w", err)
	}
	digest, err := block.HeaderRawHash(raw)
	if err != nil {
		return nil, err
	}
	window, err := f.auditHashHistory()
	if err != nil {
		return nil, err
	}
	return &HeaderAdmission{HashHistory: window, Rotation: f.observedRotation(), AncestorHeaders: len(h.Headers), OldestHeight: oldest, DistinctReferences: len(rows), TAPOSMatched: len(b.Transactions), WitnessDigest: hex.EncodeToString(digest), SignatureMatchesDeclaredWitness: true, Scope: "Rehashed ancestry and signature against declared address. Rotation, when present, is inferred from earlier production, not a native checkpoint, permission record, election or VM execution."}, nil
}
