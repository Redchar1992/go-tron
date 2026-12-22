package replay

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// CheckpointObservation comes from the independently verified Java trace,
// never from a Go execution. Only native transactions have nil Writes.
type CheckpointObservation struct {
	Info   *core.TransactionInfo
	Writes map[string]map[string]string
}

// CheckpointInputs is the projection of a verified native handoff needed
// to generate a candidate. The recipe commits to the entire handoff, not
// just the projections below. Neither this nor the target is a sign-off.
type CheckpointInputs struct {
	Source                        checkpoint.Anchor
	Selection                     CheckpointSelection
	RecipeSHA256                  string
	Parent, Child, Receipts, Scan []byte
	Observations                  []CheckpointObservation
}

func captureHeader(b *core.Block) (*BlockFixture, error) {
	h := b.GetBlockHeader().GetRawData()
	if h == nil || len(b.BlockHeader.WitnessSignature) != 65 {
		return nil, errors.New("missing signed checkpoint header")
	}
	id, err := block.ID(b)
	if err != nil {
		return nil, err
	}
	return &BlockFixture{Number: h.Number, BlockID: HexBytes(id), Timestamp: h.Timestamp,
		ParentHash: HexBytes(h.ParentHash), TxTrieRoot: HexBytes(h.TxTrieRoot),
		WitnessAddress: HexBytes(h.WitnessAddress), WitnessID: h.WitnessId,
		Version: h.Version, AccountStateRoot: HexBytes(h.AccountStateRoot)}, nil
}

func captureTransaction(tx *core.Transaction) (TxFixture, error) {
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(tx.GetRawData())
	if err != nil {
		return TxFixture{}, err
	}
	t := TxFixture{TxID: targetDigest(raw), RawDataHex: HexBytes(raw)}
	for _, sig := range tx.Signature {
		t.Signatures = append(t.Signatures, HexBytes(sig))
	}
	for _, ret := range tx.Ret {
		t.Ret = append(t.Ret, TxResultFixture{Ret: ret.GetRet().String(), ContractRet: ret.GetContractRet().String()})
	}
	return t, nil
}

// BuildCheckpointFixture emits the minimal block fixture and its G0.5-05
// target. No prestate, scope, or synthetic HTTP values are generated.
func BuildCheckpointFixture(in CheckpointInputs) (fixture, target []byte, err error) {
	var parent, child core.Block
	if err := proto.Unmarshal(in.Parent, &parent); err != nil {
		return nil, nil, err
	}
	if err := proto.Unmarshal(in.Child, &child); err != nil {
		return nil, nil, err
	}
	p, err := captureHeader(&parent)
	if err != nil {
		return nil, nil, err
	}
	b, err := captureHeader(&child)
	if err != nil {
		return nil, nil, err
	}
	pin, err := hex.DecodeString(in.RecipeSHA256)
	if err != nil || len(pin) != 32 || HexBytes(pin) != in.RecipeSHA256 {
		return nil, nil, errors.New("invalid checkpoint recipe pin")
	}
	f := ContractBlockFixture{SchemaVersion: 1, Network: "mainnet", ParentHeader: p, Block: *b, CheckpointRecipeSHA256: in.RecipeSHA256,
		Selection: &in.Selection, WitnessSignature: HexBytes(child.BlockHeader.WitnessSignature),
		ReceiptArchiveSHA256: targetDigest(in.Receipts), Receipts: make(map[string]Receipt)}
	if err := decodeCheckpointReceipts(in.Receipts, &f.blockInfos); err != nil {
		return nil, nil, err
	}
	if len(in.Observations) != len(child.Transactions) || len(f.blockInfos) != len(child.Transactions) {
		return nil, nil, errors.New("incomplete checkpoint receipt or trace coverage")
	}
	// Inline only storage, not zero-valued fields from a Go Receipt.
	type supplement struct {
		Writes map[string]map[string]string `json:"storageWrites"`
	}
	storage := make(map[string]supplement)
	for i, tx := range child.Transactions {
		t, err := captureTransaction(tx)
		if err != nil {
			return nil, nil, err
		}
		f.Block.Transactions = append(f.Block.Transactions, t)
		r, obs := f.blockInfos[i], in.Observations[i]
		if err := r.matchObservation(t.TxID, obs); err != nil {
			return nil, nil, fmt.Errorf("receipt %d (%s): %w", i, t.TxID, err)
		}
		if obs.Writes != nil {
			f.Receipts[t.TxID] = Receipt{StorageWrites: obs.Writes}
			storage[t.TxID] = supplement{obs.Writes}
		}
	}
	// The fixture schema encodes a subset of Result. Refuse a lossy
	// conversion (including unknown wire fields) rather than dropping data.
	rebuilt, err := f.SignedBlock()
	if err != nil {
		return nil, nil, err
	}
	if !proto.Equal(rebuilt, &child) {
		return nil, nil, errors.New("fixture cannot reproduce signed child")
	}
	coverage, err := f.deriveCheckpointStorage(f.Receipts)
	if err != nil {
		return nil, nil, err
	}
	f.CheckpointStorageSHA256 = coverage.SHA256
	wire := struct {
		SchemaVersion int                   `json:"schemaVersion"`
		Network       string                `json:"network"`
		Recipe        string                `json:"checkpointRecipeSHA256"`
		Selection     *CheckpointSelection  `json:"checkpointSelection"`
		Parent        *BlockFixture         `json:"parentHeader"`
		Block         BlockFixture          `json:"block"`
		Signature     string                `json:"witnessSignature"`
		Archive       string                `json:"receiptArchiveSHA256"`
		Storage       string                `json:"checkpointStorageSHA256"`
		Receipts      map[string]supplement `json:"receipts"`
	}{
		SchemaVersion: f.SchemaVersion, Network: f.Network, Recipe: f.CheckpointRecipeSHA256,
		Selection: f.Selection, Parent: p, Block: f.Block, Signature: f.WitnessSignature,
		Archive: f.ReceiptArchiveSHA256, Storage: f.CheckpointStorageSHA256, Receipts: storage,
	}
	raw, err := json.MarshalIndent(wire, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	fixture = append(raw, '\n')
	t, err := f.describeTarget(rebuilt, targetDigest(fixture))
	if err != nil {
		return nil, nil, err
	}
	if err := t.checkScan(in.Source, p.ParentHash, in.Scan); err != nil {
		return nil, nil, err
	}
	target, err = json.MarshalIndent(t, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return fixture, append(target, '\n'), nil
}
