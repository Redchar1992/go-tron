package trace

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wire(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	must(t, err)
	return append(raw, '\n')
}

func encoded(t *testing.T, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	must(t, err)
	return b
}

type sample struct {
	block         *core.Block
	trace         Block
	parent, child *db.MemKV
}

func (s sample) verify(t *testing.T, b []byte) (*Summary, error) {
	t.Helper()
	return Verify(t.Context(), b, Compat, HookSHA256(), s.block, s.parent, s.child)
}

// Synthetic, not a replay. One contract slot changes twice across paid
// rollbacks. An independent restore-to-original must not appear as a delta.
func control(t *testing.T) sample {
	s := sample{parent: db.NewMemKV(), child: db.NewMemKV()}
	h := &core.BlockHeaderRaw{Number: 12, Timestamp: 36000, Version: 35, ParentHash: bytes.Repeat([]byte{4}, 32)}
	s.block = &core.Block{BlockHeader: &core.BlockHeader{RawData: h}}
	s.trace = Block{Version: 1, Number: h.Number, Timestamp: h.Timestamp, ParentID: hex.EncodeToString(h.ParentHash),
		Revision: Compat, HookSHA: HookSHA256()}
	addr := func(n byte) []byte { return append([]byte{0x41}, bytes.Repeat([]byte{n}, 20)...) }
	owner, origin, contract := addr(1), addr(2), addr(3)
	must(t, s.parent.Put(append([]byte("m/"), contract...), encoded(t, &core.SmartContract{
		ContractAddress: contract, OriginAddress: origin,
	})))
	must(t, s.parent.Put([]byte("ai2/1001"), encoded(t, &core.AssetIssueContract{Id: "1001", OwnerAddress: origin})))
	trigger, err := anypb.New(&core.TriggerSmartContract{OwnerAddress: owner, ContractAddress: contract})
	must(t, err)
	asset, err := anypb.New(&core.TransferAssetContract{OwnerAddress: owner, AssetName: []byte("1001")})
	must(t, err)
	zero, slot, value := fmt.Sprintf("%064x", 0), fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 9)
	for i, state := range []string{"COMMIT", "REVERT", "FAULT", "COMMIT", "COMMIT", "NATIVE"} {
		c := &core.Transaction_Contract{Type: core.Transaction_Contract_TriggerSmartContract, Parameter: trigger}
		tx := &core.Transaction{RawData: &core.TransactionRaw{Timestamp: int64(i + 1), Contract: []*core.Transaction_Contract{c}}}
		r := Transaction{Index: i, State: state, Owner: hex.EncodeToString(owner), Origin: hex.EncodeToString(origin),
			NetPayer: hex.EncodeToString(owner), Writes: []Write{}}
		bill := &core.ResourceReceipt{Result: core.Transaction_Result_SUCCESS, NetUsage: 100}
		info := &core.TransactionInfo{BlockNumber: h.Number, BlockTimeStamp: h.Timestamp, ContractAddress: contract,
			Receipt: bill, ContractResult: [][]byte{{}}}
		switch i {
		case 0:
			r.Writes = []Write{{hex.EncodeToString(contract), slot, zero, value}}
			r.EnergyTotal, r.EnergyPenalty = 12, 2
			bill.EnergyUsage, bill.OriginEnergyUsage = 8, 4
			info.ContractResult = [][]byte{{1, 2}}
			info.Log = []*core.TransactionInfo_Log{{Address: contract[1:], Topics: [][]byte{make([]byte, 32)}, Data: []byte{1}}}
		case 1:
			tx.RawData.Data = []byte("memo")
			bill.Result, info.Result = core.Transaction_Result_REVERT, core.TransactionInfo_FAILED
			bill.NetUsage, bill.NetFee, r.MemoFee, info.Fee = 0, 3, 2, 5
			info.ResMessage = []byte("REVERT")
		case 2:
			tx.Signature = [][]byte{{1}, {2}} // only fee eligibility, no signature verification here
			bill.Result, info.Result = core.Transaction_Result_OUT_OF_ENERGY, core.TransactionInfo_FAILED
			bill.EnergyFee, r.EnergyTotal, r.MultiSignFee, info.Fee = 6, 2, 1, 7
		case 3:
			r.Writes = []Write{{hex.EncodeToString(contract), slot, value, zero}}
		case 5:
			c.Type, c.Parameter = core.Transaction_Contract_TransferAssetContract, asset
			r.Origin, r.NetPayer = "", hex.EncodeToString(origin)
			bill.Result, info.ContractAddress = core.Transaction_Result_DEFAULT, nil
			info.Fee, r.ActuatorFee = 4, 4
		}
		bill.EnergyUsageTotal, bill.EnergyPenaltyTotal = r.EnergyTotal, r.EnergyPenalty
		tx.Ret = []*core.Transaction_Result{{ContractRet: bill.Result}}
		info.Id = actuator.TxID(tx)
		r.ID, r.Info = hex.EncodeToString(info.Id), hex.EncodeToString(encoded(t, info))
		s.trace.Transactions = append(s.trace.Transactions, r)
		s.block.Transactions = append(s.block.Transactions, tx)
	}
	h.TxTrieRoot, err = block.CalcTxTrieRoot(s.block.Transactions)
	must(t, err)
	id, err := block.ID(s.block)
	must(t, err)
	s.trace.BlockID = hex.EncodeToString(id)
	return s
}

func TestOrderedTrace(t *testing.T) {
	s := control(t)
	got, err := s.verify(t, wire(t, s.trace))
	must(t, err)
	if got.Transactions != 6 || got.Native != 1 || got.Committed != 3 || got.EmptyCommits != 1 ||
		got.Reverts != 1 || got.Faults != 1 || got.PaidFailures != 2 || got.Logs != 1 ||
		got.DistinctSlots != 1 || got.Writes != 2 {
		t.Fatalf("wrong counts %+v", got)
	}
}

func TestTraceRequiresExplicitEvidence(t *testing.T) {
	s := control(t)
	raw := string(wire(t, s.trace))
	for _, pair := range [][2]string{
		{`,"writes":[]`, ""}, {`,"writes":[]`, `,"writes":null`},
		{`,"energyTotal":0`, ""}, {`,"energyPenalty":0`, `,"energyPenalty":null`},
		{`"index":0`, `"index":0,"index":0`}, {`"version":1`, `"version":1,"ok":true`},
		{`,"multiSignFee":0`, ""}, {`,"info":`, `,"ignored":`},
	} {
		b := strings.Replace(raw, pair[0], pair[1], 1)
		if _, err := s.verify(t, []byte(b)); err == nil {
			t.Fatalf("accepted missing/ambiguous evidence %v", pair)
		}
	}
}

func TestTraceContradictions(t *testing.T) {
	info := func(r *Transaction, edit func(*core.TransactionInfo)) {
		b, err := hex.DecodeString(r.Info)
		must(t, err)
		var v core.TransactionInfo
		must(t, proto.Unmarshal(b, &v))
		edit(&v)
		r.Info = hex.EncodeToString(encoded(t, &v))
	}
	badSlot := func(store *db.MemKV, w Write) {
		k, err := hex.DecodeString(w.Address + w.Slot)
		must(t, err)
		must(t, store.Put(append([]byte("s/"), k...), bytes.Repeat([]byte{7}, 32)))
	}
	for _, test := range []struct {
		name   string
		change func(*sample, []Transaction)
	}{
		{"block", func(s *sample, r []Transaction) { s.trace.Number++ }},
		{"parent ID", func(s *sample, r []Transaction) { s.trace.ParentID = s.trace.BlockID }},
		{"revision", func(s *sample, r []Transaction) { s.trace.Revision = Target }},
		{"recipe", func(s *sample, r []Transaction) { s.trace.HookSHA = s.trace.BlockID }},
		{"truncated", func(s *sample, r []Transaction) { s.trace.Transactions = r[:5] }},
		{"index", func(s *sample, r []Transaction) { r[1].Index = 0 }},
		{"reordered", func(s *sample, r []Transaction) { r[0], r[1] = r[1], r[0]; r[0].Index, r[1].Index = 0, 1 }},
		{"other info", func(s *sample, r []Transaction) { r[1].Info = r[2].Info }},
		{"order in block", func(s *sample, r []Transaction) {
			s.block.Transactions[1].Ret[0].ContractRet = core.Transaction_Result_SUCCESS
		}},
		{"failed commit", func(s *sample, r []Transaction) { r[1].State = "COMMIT" }},
		{"fault as revert", func(s *sample, r []Transaction) { r[2].State = "REVERT" }},
		{"reverted writes", func(s *sample, r []Transaction) { r[1].Writes = r[0].Writes }},
		{"reverted log", func(s *sample, r []Transaction) {
			info(&r[1], func(v *core.TransactionInfo) { v.Log = []*core.TransactionInfo_Log{{Address: make([]byte, 20)}} })
		}},
		{"receipt result", func(s *sample, r []Transaction) {
			info(&r[1], func(v *core.TransactionInfo) { v.Receipt.Result = core.Transaction_Result_SUCCESS })
		}},
		{"fee sum", func(s *sample, r []Transaction) { r[2].MultiSignFee = 0 }},
		{"wrong fee category", func(s *sample, r []Transaction) { r[1].MultiSignFee, r[1].MemoFee = r[1].MemoFee, 0 }},
		{"negative fee", func(s *sample, r []Transaction) { r[1].MemoFee = -1 }},
		{"overflow", func(s *sample, r []Transaction) {
			r[0].MemoFee = math.MaxInt64
			r[0].ActuatorFee = math.MaxInt64
			r[0].MultiSignFee = 2
		}},
		{"energy", func(s *sample, r []Transaction) { r[2].EnergyTotal = 0 }},
		{"penalty", func(s *sample, r []Transaction) { r[0].EnergyPenalty = 0 }},
		{"split", func(s *sample, r []Transaction) {
			info(&r[0], func(v *core.TransactionInfo) { v.Receipt.OriginEnergyUsage++ })
		}},
		{"sponsor", func(s *sample, r []Transaction) { r[5].NetPayer = r[0].Writes[0].Address }},
		{"origin", func(s *sample, r []Transaction) { r[2].Origin = r[2].Owner }},
		{"payer", func(s *sample, r []Transaction) { r[0].Owner = r[0].Origin }},
		{"duplicate", func(s *sample, r []Transaction) { r[0].Writes = append(r[0].Writes, r[0].Writes[0]) }},
		{"same word", func(s *sample, r []Transaction) { r[0].Writes[0].Before = r[0].Writes[0].After }},
		{"discontinuous", func(s *sample, r []Transaction) { r[3].Writes[0].Before = fmt.Sprintf("%064x", 7) }},
		{"parent mismatch", func(s *sample, r []Transaction) { badSlot(s.parent, r[0].Writes[0]) }},
		{"child mismatch", func(s *sample, r []Transaction) { badSlot(s.child, r[0].Writes[0]) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := control(t)
			test.change(&s, s.trace.Transactions)
			if _, err := s.verify(t, wire(t, s.trace)); err == nil {
				t.Fatal("accepted contradictory evidence")
			}
		})
	}
}

type unavailable struct{}

func (unavailable) Get([]byte) ([]byte, error) { return nil, errors.New("missing observation") }

func TestUnknownStorageIsNotZero(t *testing.T) {
	s := control(t)
	_, err := Verify(t.Context(), wire(t, s.trace), Compat, HookSHA256(), s.block, s.parent, unavailable{})
	if err == nil || !strings.Contains(err.Error(), "missing observation") {
		t.Fatalf("wanted missing child slot, got %v", err)
	}
}

// A well-formed trace for the control is not evidence for the actual signed block.
func TestArchivedBlockRejectsSubstitution(t *testing.T) {
	f, err := replay.LoadContractBlock("../../../test/differential/testdata/contract_block.json")
	must(t, err)
	b, err := f.SignedBlock()
	must(t, err)
	s := control(t)
	s.trace.Number, s.trace.BlockID, s.trace.ParentID, s.trace.Timestamp = f.Block.Number, f.Block.BlockID, f.Block.ParentHash, f.Block.Timestamp
	reject := func(rev, reason string) {
		t.Helper()
		s.trace.Revision = rev
		_, err = Verify(t.Context(), wire(t, s.trace), rev, HookSHA256(), b, s.parent, s.child)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("wanted %s, got %v", reason, err)
		}
	}
	reject(Target, "count mismatch")
	s.trace.Transactions = make([]Transaction, len(b.Transactions))
	reject(Compat, "does not cover block version 37")
	reject(Target, "tx 0: duplicate or out-of-order")
}

func TestJavaWriter(t *testing.T) {
	if os.Getenv("GOTRON_TRACE_JDK") != "1" {
		t.Skip("make test-java-trace runs the JDK interop control")
	}
	dir := t.TempDir()
	run := func(tool string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, tool, args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", tool, err, output)
		}
	}
	here, err := os.Getwd()
	must(t, err)
	run("javac", "-J-Xmx192m", "-J-XX:ActiveProcessorCount=2", "--release", "8", "-proc:none", "-d", dir,
		filepath.Join(here, "BlockTrace.java"), filepath.Join(here, "TraceControl.java"))
	s := control(t)
	b := s.trace
	args := []string{"-Xmx192m", "-XX:ActiveProcessorCount=2", "-cp", dir, "org.tron.core.db.TraceControl",
		b.Revision, b.HookSHA, b.BlockID, b.ParentID, b.Transactions[0].Owner, b.Transactions[0].Origin, b.Transactions[0].Writes[0].Address}
	for _, tx := range b.Transactions {
		args = append(args, tx.ID, tx.Info)
	}
	run("java", args...)
	raw, err := os.ReadFile(filepath.Join(dir, "trace.json"))
	must(t, err)
	if !bytes.Equal(raw, wire(t, b)) {
		t.Fatal("JDK output differs from the expected ordered control, including empty arrays and zero fields")
	}
	_, err = s.verify(t, raw)
	must(t, err)
}
