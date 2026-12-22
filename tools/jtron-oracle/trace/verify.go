// Package trace validates an optional java-tron sidecar, never a Go replay.
// The independent plan selects the code and the native child selects the
// complete, ordered denominator. No RPC defaults or Go VM output are inputs.
package trace

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

const (
	Compat   = "a79693e4508c05650cc474f23e7f97451d2861ec"
	Target   = "d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071"
	MaxBytes = 64 << 20
)

//go:embed prepare.py
var recipe []byte

//go:embed BlockTrace.java
var writer []byte

// HookSHA256 identifies the actual instrumentation recipe and writer in
// this build. The patched JAR has its own independent pin in the plan.
func HookSHA256() string {
	h := sha256.New()
	h.Write(recipe)
	h.Write([]byte{0})
	h.Write(writer)
	return hex.EncodeToString(h.Sum(nil))
}

func maxBlockVersion(revision string) int32 {
	switch revision {
	case Compat:
		return 35
	case Target:
		return 37
	default:
		return -1
	}
}

func CheckSource(revision, hook string) error {
	if maxBlockVersion(revision) < 0 || hook != HookSHA256() {
		return errors.New("need a supported traceRevision and this build's traceHookSHA256")
	}
	return nil
}

// CheckBlockVersion applies the same revision limits to the selected header
// before capture and to the native child during trace verification. This is
// the protocol header version, not the sidecar schema or the JVM version.
func CheckBlockVersion(revision string, version int32) error {
	limit := maxBlockVersion(revision)
	if limit < 0 {
		return errors.New("unsupported traceRevision")
	}
	if version < 0 || version > limit {
		return fmt.Errorf("trace source does not cover block version %d (traceRevision %s supports 0..%d)", version, revision, limit)
	}
	return nil
}

type Block struct {
	Version      int           `json:"version"`
	Revision     string        `json:"revision"`
	HookSHA      string        `json:"hookSHA256"`
	BlockID      string        `json:"blockID"`
	ParentID     string        `json:"parentID"`
	Number       int64         `json:"number"`
	Timestamp    int64         `json:"timestamp"`
	Transactions []Transaction `json:"transactions"`
}

type Transaction struct {
	Index         int     `json:"index"`
	ID            string  `json:"txID"`
	State         string  `json:"state"`
	Info          string  `json:"info"` // exact TransactionInfo bytes, including receipt, results and logs
	Owner         string  `json:"owner"`
	NetPayer      string  `json:"netPayer"`
	Origin        string  `json:"origin"`
	EnergyTotal   int64   `json:"energyTotal"`
	EnergyPenalty int64   `json:"energyPenalty"`
	MultiSignFee  int64   `json:"multiSignFee"`
	MemoFee       int64   `json:"memoFee"`
	ActuatorFee   int64   `json:"actuatorFee"`
	Writes        []Write `json:"writes"`
}

type Write struct {
	Address string `json:"address"`
	Slot    string `json:"slot"`
	Before  string `json:"before"`
	After   string `json:"after"`
}

type Summary struct {
	SHA256        string `json:"sha256"`
	Transactions  int    `json:"transactions"`
	Native        int    `json:"native"`
	Committed     int    `json:"committed"`
	EmptyCommits  int    `json:"emptyCommits"`
	Reverts       int    `json:"reverts"`
	Faults        int    `json:"faults"`
	PaidFailures  int    `json:"paidFailures"`
	Logs          int    `json:"logs"`
	Writes        int    `json:"writes"`
	DistinctSlots int    `json:"distinctSlots"`
}

type Reader interface {
	Get([]byte) ([]byte, error)
}

// Verify requires the exact wire format: an omitted zero, null, duplicate
// JSON key, unknown field or missing array cannot silently become evidence.
func Verify(ctx context.Context, raw []byte, revision, hook string, b *core.Block, parent, child Reader) (*Summary, error) {
	if err := CheckSource(revision, hook); err != nil {
		return nil, err
	}
	if len(raw) > MaxBytes || len(b.GetTransactions()) == 0 || parent == nil || child == nil {
		return nil, errors.New("expected a bounded trace, nonempty block and both states")
	}
	var t Block
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	wire, err := json.Marshal(&t)
	if err != nil || !bytes.Equal(raw, append(wire, '\n')) {
		return nil, errors.New("noncanonical or incomplete Java trace")
	}
	h := b.GetBlockHeader().GetRawData()
	id, err := block.ID(b)
	if err != nil || h == nil || t.Version != 1 || t.Revision != revision || t.HookSHA != hook ||
		t.Number != h.Number || t.Timestamp != h.Timestamp || t.BlockID != hex.EncodeToString(id) ||
		t.ParentID != hex.EncodeToString(h.ParentHash) || len(t.Transactions) != len(b.Transactions) {
		return nil, errors.New("trace source, block or transaction count mismatch")
	}
	if err := CheckBlockVersion(revision, h.Version); err != nil {
		return nil, err
	}
	root, err := block.CalcTxTrieRoot(b.Transactions)
	if err != nil || !bytes.Equal(h.TxTrieRoot, root) {
		return nil, errors.New("child transaction Merkle root mismatch")
	}
	s := &Summary{SHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Transactions: len(t.Transactions)}
	seen := make(map[string]bool)
	last := make(map[string]string)
	var keys []string
	for i, tx := range b.Transactions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := &t.Transactions[i]
		if r.Index != i || seen[r.ID] || r.ID != hex.EncodeToString(actuator.TxID(tx)) {
			return nil, fmt.Errorf("tx %d: duplicate or out-of-order txID/index", i)
		}
		seen[r.ID] = true
		info, err := r.decode(tx, h, parent, child)
		if err != nil {
			return nil, fmt.Errorf("tx %d %s: %w", i, r.ID, err)
		}
		switch r.State {
		case "NATIVE":
			s.Native++
		case "COMMIT":
			s.Committed++
			if len(r.Writes) == 0 {
				s.EmptyCommits++
			}
		case "REVERT":
			s.Reverts++
		case "FAULT":
			s.Faults++
		}
		if info.Result == core.TransactionInfo_FAILED && info.Fee > 0 {
			s.PaidFailures++
		}
		s.Logs += len(info.Log)
		s.Writes += len(r.Writes)
		prev := ""
		for _, w := range r.Writes {
			key := w.Address + w.Slot
			if !address(w.Address) || !word(w.Slot) || !word(w.Before) || !word(w.After) ||
				w.Before == w.After || key <= prev {
				return nil, fmt.Errorf("tx %d: invalid, unchanged, duplicate or unsorted slot", i)
			}
			prev = key
			if before, ok := last[key]; ok {
				if before != w.Before {
					return nil, fmt.Errorf("tx %d: discontinuous write to %s", i, key)
				}
			} else {
				if err := checkSlot(parent, key, w.Before); err != nil {
					return nil, fmt.Errorf("tx %d parent: %w", i, err)
				}
				keys = append(keys, key)
			}
			last[key] = w.After
		}
	}
	if s.Native == s.Transactions {
		return nil, errors.New("no VM transaction in trace")
	}
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := checkSlot(child, key, last[key]); err != nil {
			return nil, fmt.Errorf("child: %w", err)
		}
	}
	s.DistinctSlots = len(last)
	return s, nil
}

func checkSlot(state Reader, key, expected string) error {
	k, _ := hex.DecodeString(key)
	value, err := state.Get(append([]byte("s/"), k...))
	if errors.Is(err, db.ErrNotFound) {
		value = make([]byte, 32) // only proven absence reads as zero
	} else if err != nil {
		return fmt.Errorf("read slot %s: %w", key, err)
	}
	if hex.EncodeToString(value) != expected {
		return fmt.Errorf("storage mismatch at %s", key)
	}
	return nil
}

func address(s string) bool {
	return len(s) == 42 && s[:2] == "41" && canonicalHex(s)
}

func word(s string) bool { return len(s) == 64 && canonicalHex(s) }

func canonicalHex(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && hex.EncodeToString(b) == s
}

func (r *Transaction) decode(tx *core.Transaction, h *core.BlockHeaderRaw, parent, child Reader) (*core.TransactionInfo, error) {
	if len(tx.GetRawData().GetContract()) != 1 || r.Writes == nil {
		return nil, errors.New("need one contract and an explicit writes array")
	}
	owner, err := actuator.TransactionOwner(tx)
	if err != nil || !address(r.Owner) || r.Owner != hex.EncodeToString(owner) || !address(r.NetPayer) {
		return nil, errors.New("missing or inconsistent fee payer")
	}
	raw, err := hex.DecodeString(r.Info)
	info := new(core.TransactionInfo)
	if err != nil || hex.EncodeToString(raw) != r.Info || proto.Unmarshal(raw, info) != nil ||
		info.Receipt == nil || hex.EncodeToString(info.Id) != r.ID || info.BlockNumber != h.Number ||
		info.BlockTimeStamp != h.Timestamp || len(info.ContractResult) != 1 {
		return nil, errors.New("missing or mismatched native TransactionInfo")
	}
	c := tx.RawData.Contract[0]
	if err := r.checkBill(info, c, parent, child); err != nil {
		return nil, err
	}
	if (r.MultiSignFee != 0 && len(tx.Signature) <= 1) || (r.MemoFee != 0 && len(tx.RawData.Data) == 0) {
		return nil, errors.New("fee without multiple signatures or memo")
	}
	bill := info.Receipt
	switch c.Type {
	case core.Transaction_Contract_CreateSmartContract:
		if r.Origin != r.Owner || !bytes.Equal(info.ContractAddress, tvm.CreateContractAddress(owner, info.Id)) {
			return nil, errors.New("wrong deployment address or origin")
		}
	case core.Transaction_Contract_TriggerSmartContract:
		var call core.TriggerSmartContract
		if c.Parameter.UnmarshalTo(&call) != nil || !bytes.Equal(info.ContractAddress, call.ContractAddress) {
			return nil, errors.New("wrong trigger contract")
		}
		var meta core.SmartContract
		if err := metadata(parent, child, "m/", call.ContractAddress, &meta); err != nil {
			return nil, fmt.Errorf("trigger metadata: %w", err)
		}
		if !bytes.Equal(meta.ContractAddress, call.ContractAddress) || !address(r.Origin) ||
			r.Origin != hex.EncodeToString(meta.OriginAddress) {
			return nil, errors.New("wrong trigger origin")
		}
	default:
		if r.State != "NATIVE" || r.Origin != "" || len(r.Writes)+len(info.Log) != 0 ||
			info.Result != core.TransactionInfo_SUCESS || bill.Result != core.Transaction_Result_DEFAULT ||
			r.EnergyTotal != 0 || bill.EnergyFee != 0 {
			return nil, errors.New("unexpected VM evidence for native transaction")
		}
		return info, nil
	}
	if len(tx.Ret) != 1 || tx.Ret[0].GetContractRet() != bill.Result ||
		bill.Result <= core.Transaction_Result_DEFAULT || bill.Result > core.Transaction_Result_INVALID_CODE {
		return nil, errors.New("VM receipt disagrees with signed block result")
	}
	want := "FAULT"
	switch bill.Result {
	case core.Transaction_Result_SUCCESS:
		want = "COMMIT"
	case core.Transaction_Result_REVERT:
		want = "REVERT"
	}
	if r.State != want {
		return nil, errors.New("commit/rollback marker differs from VM result")
	}
	if want != "COMMIT" {
		if info.Result != core.TransactionInfo_FAILED || len(info.Log)+len(r.Writes) != 0 {
			return nil, errors.New("rollback must fail without committed logs or writes")
		}
	} else if info.Result != core.TransactionInfo_SUCESS {
		return nil, errors.New("commit with unsuccessful result")
	}
	for _, log := range info.Log {
		if len(log.Address) != 20 || len(log.Topics) > 4 {
			return nil, errors.New("invalid VM log")
		}
		for _, topic := range log.Topics {
			if len(topic) != 32 {
				return nil, errors.New("invalid VM log topic")
			}
		}
	}
	return info, nil
}

// A contract or asset can be created earlier in H. Never fall back on
// read errors or on a missing portable observation.
func metadata(parent, child Reader, prefix string, id []byte, into proto.Message) error {
	key := append([]byte(prefix), id...)
	b, err := parent.Get(key)
	if errors.Is(err, db.ErrNotFound) {
		b, err = child.Get(key)
	}
	if err != nil {
		return err
	}
	return proto.Unmarshal(b, into)
}

func (r *Transaction) checkBill(info *core.TransactionInfo, c *core.Transaction_Contract, parent, child Reader) error {
	b := info.Receipt
	if r.EnergyTotal != b.EnergyUsageTotal || r.EnergyPenalty != b.EnergyPenaltyTotal ||
		r.EnergyPenalty < 0 || r.EnergyPenalty > r.EnergyTotal || b.EnergyUsage < 0 ||
		b.OriginEnergyUsage < 0 || b.EnergyUsage > r.EnergyTotal-b.OriginEnergyUsage ||
		(b.OriginEnergyUsage != 0 && r.Origin == r.Owner) ||
		(b.EnergyFee > 0) != (b.EnergyUsage < r.EnergyTotal-b.OriginEnergyUsage) ||
		b.NetUsage < 0 || (b.NetUsage > 0 && b.NetFee > 0) {
		return errors.New("inconsistent resource or energy split")
	}
	// Subtract under a bound, never sum untrusted int64 fee components.
	remaining := info.Fee
	for _, fee := range []int64{b.EnergyFee, b.NetFee, r.MultiSignFee, r.MemoFee, r.ActuatorFee} {
		if fee < 0 || fee > remaining {
			return errors.New("invalid fee component")
		}
		remaining -= fee
	}
	if remaining != 0 {
		return errors.New("fee components differ from native total")
	}
	if r.NetPayer != r.Owner {
		var transfer core.TransferAssetContract
		if c.Type != core.Transaction_Contract_TransferAssetContract || b.NetUsage == 0 ||
			c.Parameter.UnmarshalTo(&transfer) != nil {
			return errors.New("unexpected bandwidth sponsor")
		}
		var asset core.AssetIssueContract
		if err := metadata(parent, child, "ai2/", transfer.AssetName, &asset); err != nil {
			return fmt.Errorf("bandwidth sponsor: %w", err)
		}
		if string(transfer.AssetName) != asset.Id || r.NetPayer != hex.EncodeToString(asset.OwnerAddress) {
			return errors.New("bandwidth sponsor differs from issuer")
		}
	}
	return nil
}
