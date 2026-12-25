package node

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const badRetainedReceipt71 = "manager: invalid retained transaction receipt"

func receiptRow71(fee int64, total core.Transaction_ResultCode, execution core.Transaction_ResultContractResult) *core.Transaction_Result {
	return &core.Transaction_Result{Fee: fee, Ret: total, ContractRet: execution}
}

func seedReceipt71(t *testing.T, m *Manager, raw *core.TransactionRaw, ret ...*core.Transaction_Result) *core.Block {
	t.Helper()
	tx := &core.Transaction{RawData: proto.Clone(raw).(*core.TransactionRaw), Ret: ret}
	b := mkBlock(t, 71, make([]byte, 32), 1798013397123, tx)
	// Seed only the in-memory retained window. Do not run admission or execute
	// any part of this deliberately synthetic block.
	if err := m.khaos.Start(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func txID71(t *testing.T, raw *core.TransactionRaw) []byte {
	t.Helper()
	p, err := (proto.MarshalOptions{Deterministic: true}).Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(p)
	return id[:]
}

func infoOutcome71(t *testing.T, info *core.TransactionInfo, err error, id []byte, fee int64,
	total core.TransactionInfoCode, execution core.Transaction_ResultContractResult) {
	t.Helper()
	if err != nil || info == nil || !bytes.Equal(info.GetId(), id) || info.GetFee() != fee ||
		info.GetBlockNumber() != 71 || info.GetBlockTimeStamp() != 1798013397123 ||
		info.GetResult() != total || info.GetReceipt().GetResult() != execution ||
		(info.GetReceipt() == nil) != (execution == core.Transaction_Result_DEFAULT) {
		t.Errorf("want id=%x height=71 ms=1798013397123 fee=%d overall=%s execution=%s; got %+v err=%v",
			id, fee, total, execution, info, err)
	}
}

func TestManagerRetainedReceiptOriginal71(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 4)
	raw := &core.TransactionRaw{Timestamp: 100, Data: []byte("retained-receipt-71")}
	id := txID71(t, raw)
	var originalBlockID []byte
	for _, c := range []struct {
		name      string
		row       *core.Transaction_Result
		reject    bool
		total     core.TransactionInfoCode
		execution core.Transaction_ResultContractResult
	}{
		{"valid", receiptRow71(14, core.Transaction_Result_SUCESS, core.Transaction_Result_SUCCESS), false,
			core.TransactionInfo_SUCESS, core.Transaction_Result_SUCCESS},
		{"failed-vs-success", receiptRow71(14, core.Transaction_Result_FAILED, core.Transaction_Result_SUCCESS), true, 0, 0},
		{"unknown-total", receiptRow71(14, core.Transaction_ResultCode(44), core.Transaction_Result_SUCCESS), true, 0, 0},
		{"negative-fee", receiptRow71(-1, core.Transaction_Result_SUCESS, core.Transaction_Result_SUCCESS), true, 0, 0},
		{"default-total-with-revert", receiptRow71(14, core.Transaction_Result_SUCESS, core.Transaction_Result_REVERT), false,
			core.TransactionInfo_FAILED, core.Transaction_Result_REVERT},
		{"default-total-with-out-of-energy", receiptRow71(14, core.Transaction_Result_SUCESS, core.Transaction_Result_OUT_OF_ENERGY), false,
			core.TransactionInfo_FAILED, core.Transaction_Result_OUT_OF_ENERGY},
		{"explicit-failed-with-revert", receiptRow71(14, core.Transaction_Result_FAILED, core.Transaction_Result_REVERT), false,
			core.TransactionInfo_FAILED, core.Transaction_Result_REVERT},
		{"default-without-explicit-outcome", receiptRow71(14, core.Transaction_Result_SUCESS, core.Transaction_Result_DEFAULT), false,
			core.TransactionInfo_SUCESS, core.Transaction_Result_DEFAULT},
		{"empty-result", nil, false, core.TransactionInfo_SUCESS, core.Transaction_Result_DEFAULT},
		{"same-id-zero-fee", receiptRow71(0, core.Transaction_Result_SUCESS, core.Transaction_Result_SUCCESS), false,
			core.TransactionInfo_SUCESS, core.Transaction_Result_SUCCESS},
		{"restore-exact-original", receiptRow71(14, core.Transaction_Result_SUCESS, core.Transaction_Result_SUCCESS), false,
			core.TransactionInfo_SUCESS, core.Transaction_Result_SUCCESS},
	} {
		t.Run(c.name, func(t *testing.T) {
			var rows []*core.Transaction_Result
			if c.row != nil {
				rows = []*core.Transaction_Result{c.row}
			}
			b := seedReceipt71(t, m, raw, rows...)
			before, head := proto.Clone(b), m.Head()
			switch c.name {
			case "valid":
				originalBlockID = bytes.Clone(head.ID)
			case "restore-exact-original":
				if !bytes.Equal(head.ID, originalBlockID) {
					t.Fatalf("expected original retained block %x after restore, got %x", originalBlockID, head.ID)
				}
				t.Logf("restored original retained block %x", head.ID)
			}
			depth := m.db.Depth()
			txLookup, containing, err := m.TransactionByID(id)
			if err != nil || !proto.Equal(txLookup, b.Transactions[0]) || !proto.Equal(containing, b) {
				t.Fatalf("retained transaction differs before projection: %v", err)
			}
			info, err := m.TransactionInfoByID(id)
			t.Logf("tx=%x original=%s/%s fee=%d resultPresent=%t projected=%s/%s fee=%d error=%v",
				id, c.row.GetRet(), c.row.GetContractRet(), c.row.GetFee(), info != nil,
				info.GetResult(), info.GetReceipt().GetResult(), info.GetFee(), err)
			if c.reject {
				if info != nil || err == nil || err.Error() != badRetainedReceipt71 || errors.Is(err, db.ErrNotFound) {
					t.Errorf("want only the retained receipt read error and no partial projection; got %+v error=%v", info, err)
				}
			} else {
				infoOutcome71(t, info, err, id, c.row.GetFee(), c.total, c.execution)
				if info != nil {
					info.Id[0] ^= 1
					info.Fee = -100
					if info.Receipt != nil {
						info.Receipt.Result = core.Transaction_Result_UNKNOWN
					}
					reread, rereadErr := m.TransactionInfoByID(id)
					infoOutcome71(t, reread, rereadErr, id, c.row.GetFee(), c.total, c.execution)
				}
			}
			after := m.Head()
			if !proto.Equal(b, before) || !proto.Equal(after.Block, head.Block) ||
				!bytes.Equal(after.ID, head.ID) || m.db.Depth() != depth {
				t.Fatal("query changed source block, head, or DB snapshots")
			}
		})
	}
}

func TestManagerRetainedReceiptRepeatedRows71(t *testing.T) {
	const (
		protoDefault = core.Transaction_Result_SUCESS
		failed       = core.Transaction_Result_FAILED
		success      = core.Transaction_Result_SUCCESS
		revert       = core.Transaction_Result_REVERT
		noOutcome    = core.Transaction_Result_DEFAULT
	)
	m := NewManager(db.NewDatabase(db.NewMemKV()), 4)
	raw := &core.TransactionRaw{Timestamp: 100, Data: []byte("retained-repeated-71")}
	id := txID71(t, raw)
	ok := receiptRow71(14, protoDefault, success)
	for _, c := range []struct {
		name      string
		rows      []*core.Transaction_Result
		reject    bool
		fee       int64
		total     core.TransactionInfoCode
		execution core.Transaction_ResultContractResult
	}{
		{"negative-before-positive", []*core.Transaction_Result{receiptRow71(-1, protoDefault, noOutcome), ok}, true, 0, 0, 0},
		{"negative-after-positive", []*core.Transaction_Result{ok, receiptRow71(-1, protoDefault, success)}, true, 0, 0, 0},
		{"unknown-total-before-success", []*core.Transaction_Result{receiptRow71(3, core.Transaction_ResultCode(-1), success), ok}, true, 0, 0, 0},
		{"unknown-execution", []*core.Transaction_Result{receiptRow71(3, protoDefault, core.Transaction_Result_UNKNOWN)}, true, 0, 0, 0},
		{"unknown-execution-before-success", []*core.Transaction_Result{receiptRow71(3, protoDefault, core.Transaction_Result_UNKNOWN), ok}, true, 0, 0, 0},
		{"unrecognized-execution", []*core.Transaction_Result{receiptRow71(3, protoDefault, core.Transaction_ResultContractResult(44))}, true, 0, 0, 0},
		{"failed-but-success-then-valid", []*core.Transaction_Result{receiptRow71(8, failed, success), ok}, true, 0, 0, 0},
		{"explicit-failure-then-success", []*core.Transaction_Result{receiptRow71(7, failed, revert), ok}, true, 0, 0, 0},
		{"success-then-explicit-failure", []*core.Transaction_Result{ok, receiptRow71(7, failed, revert)}, true, 0, 0, 0},
		{"different-explicit-failures", []*core.Transaction_Result{receiptRow71(7, failed, revert),
			receiptRow71(8, protoDefault, core.Transaction_Result_OUT_OF_ENERGY)}, true, 0, 0, 0},
		{"failed-without-execution-before-success", []*core.Transaction_Result{receiptRow71(8, failed, noOutcome), ok}, true, 0, 0, 0},
		{"failed-without-execution-after-success", []*core.Transaction_Result{ok, receiptRow71(8, failed, noOutcome)}, true, 0, 0, 0},
		{"failed-without-execution", []*core.Transaction_Result{receiptRow71(8, failed, noOutcome)}, false, 8, core.TransactionInfo_FAILED, noOutcome},
		{"identical-failures-and-default", []*core.Transaction_Result{receiptRow71(14, protoDefault, revert),
			receiptRow71(2, failed, revert), receiptRow71(20, protoDefault, noOutcome)}, false, 20, core.TransactionInfo_FAILED, revert},
		{"original-maximum-fee-rule", []*core.Transaction_Result{receiptRow71(0, protoDefault, noOutcome),
			receiptRow71(math.MaxInt64, protoDefault, success), ok}, false, math.MaxInt64, core.TransactionInfo_SUCESS, success},
		{"restore", []*core.Transaction_Result{ok}, false, 14, core.TransactionInfo_SUCESS, success},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := seedReceipt71(t, m, raw, c.rows...)
			head := m.Head()
			m.historicalBlock = func([]byte) (*core.Block, error) {
				t.Error("retained receipt query performed an additional durable lookup")
				return nil, errors.New("unexpected lookup")
			}
			info, err := m.TransactionInfoByID(id)
			t.Logf("tx=%x rows=%d resultPresent=%t overall=%s execution=%s fee=%d error=%v",
				id, len(c.rows), info != nil, info.GetResult(), info.GetReceipt().GetResult(), info.GetFee(), err)
			if c.reject {
				if info != nil || !errors.Is(err, errInvalidRetainedReceipt) || errors.Is(err, db.ErrNotFound) {
					t.Fatalf("wanted only invalid retained receipt error; got %+v err=%v", info, err)
				}
			} else {
				infoOutcome71(t, info, err, id, c.fee, c.total, c.execution)
			}
			if !proto.Equal(m.HeadBlock(), head.Block) || !proto.Equal(b, head.Block) || m.db.Depth() != 0 {
				t.Fatal("projection changed the retained block or opened a session")
			}
		})
	}
}

func TestManagerRetainedReceiptMissingUnchanged71(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 4)
	id := txID71(t, &core.TransactionRaw{Timestamp: 200})
	b := seedReceipt71(t, m, &core.TransactionRaw{Timestamp: 100},
		receiptRow71(0, core.Transaction_Result_SUCESS, core.Transaction_Result_SUCCESS))
	info, err := m.TransactionInfoByID(id)
	t.Logf("missing tx: resultPresent=%t error=%v", info != nil, err)
	if info != nil || err == nil || errors.Is(err, errInvalidRetainedReceipt) || errors.Is(err, db.ErrNotFound) {
		t.Fatalf("unretained lookup protocol changed: %+v error=%v", info, err)
	}
	if !proto.Equal(m.HeadBlock(), b) {
		t.Fatal("unretained read mutated head")
	}
}
