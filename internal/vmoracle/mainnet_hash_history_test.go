package vmoracle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"google.golang.org/protobuf/proto"
)

// Independent native write trace. The JVM receives only protobuf headers and
// the signed target. No desired hash, key, code, ordering digest or outcome.
type nativeHistory struct {
	Address, Runtime, PreviousID, WrittenID, PhysicalKey string
	ParentDigest, ChildDigest, KeyDigest                 string
	CollisionSkipped, Installed                          bool
	DistinctRows, Writes                                 int
}

type getterCheck struct {
	Height int64  `json:"height"`
	Result string `json:"result"`
	Return string `json:"return,omitempty"`
	Energy int64  `json:"energy"`
}

func TestMainnetContractBlockHistoryGetter(t *testing.T) { checkHistoryGetter(t, nil) }

func checkHistoryGetter(t *testing.T, java *OracleClient) {
	t.Helper()
	f, e := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.SignedBlock()
	if e != nil {
		t.Fatal(e)
	}
	a, e := f.AuditHeaderAdmission(b)
	if e != nil || a == nil || a.HashHistory == nil {
		t.Fatalf("missing authenticated interval: %v", e)
	}
	proof := a.HashHistory
	rows, e := f.HistoryHeaders()
	if e != nil || len(rows) != 8192 {
		t.Fatalf("history rows=%d: %v", len(rows), e)
	}
	wire := func(m proto.Message) string {
		v, e := proto.Marshal(m)
		if e != nil {
			t.Fatal(e)
		}
		return hex.EncodeToString(v)
	}
	var jvm nativeHistory
	if java != nil {
		in := HistoryInput{Block: wire(b)}
		for _, header := range rows {
			in.Headers = append(in.Headers, wire(header))
		}
		if err := java.roundTrip(Request{Method: "historyHash", HistoryHash: &in}, &jvm); err != nil {
			t.Fatal(err)
		}
		addr, _ := hex.DecodeString(block.HistoryAddress)
		keys := sha256.New()
		var targetKey string
		for i := uint64(0); i < 8191; i++ {
			row, e := checkpoint.PhysicalRowKey(addr, block.HistorySlot(i), &core.SmartContract{ContractAddress: addr})
			if e != nil {
				t.Fatal(e)
			}
			keys.Write(row[:])
			if i == proof.Slot {
				targetKey = hex.EncodeToString(row[:])
			}
		}
		if !jvm.CollisionSkipped || !jvm.Installed || jvm.Address != block.HistoryAddress || jvm.Runtime != block.HistoryRuntime ||
			jvm.Writes != 8192 || jvm.DistinctRows != 8191 || jvm.PreviousID != proof.PreviousID || jvm.WrittenID != proof.WrittenID || jvm.PhysicalKey != targetKey ||
			jvm.KeyDigest != hex.EncodeToString(keys.Sum(nil)) || jvm.ParentDigest != proof.ParentDigest || jvm.ChildDigest != proof.ChildDigest {
			t.Fatalf("v37 deployment or history differs: %+v, Go %+v", jvm, proof)
		}
		t.Logf("v37: %d system writes across %d physical rows; key %s, collision skipped", jvm.Writes, jvm.DistinctRows, jvm.PhysicalKey)
	}
	// Only input words that the deployed getter may inspect. Rejecting
	// height N-8192 must not accidentally reveal the replacement at N-1.
	n := f.Block.Number
	w, tx := baseWorld(block.HistoryRuntime, 0, 0, 0)
	delete(w.Accounts, tx.Contract)
	tx.Contract = block.HistoryAddress
	w.Version = f.Block.Version
	w.Block = Block{Number: n, Timestamp: f.Block.Timestamp, Witness: f.Block.WitnessAddress}
	words := map[string]string{}
	w.Accounts[tx.Contract] = Account{Code: block.HistoryRuntime, Storage: words}
	var checks []getterCheck
	for _, height := range []int64{n - 8192, n - 8191, n - 8190, n - 1, n, n + 1} {
		want, ret := "REVERT", ""
		if height >= n-8191 && height < n {
			header := rows[height-proof.First]
			raw := header.GetRawData()
			if raw.Number != height {
				t.Fatalf("unordered header %d", height)
			}
			id, e := block.IDFromHeaderRaw(raw)
			if e != nil {
				t.Fatal(e)
			}
			want, ret = "SUCCESS", hex.EncodeToString(id)
			words[fmt.Sprintf("%064x", height%8191)] = ret
		} else if height == n-8192 {
			words[fmt.Sprintf("%064x", height%8191)] = proof.WrittenID
		}
		tx.Data = fmt.Sprintf("%064x", height)
		got, err := Execute(w, tx)
		if err != nil || got.Result != want || got.Return != ret || len(got.StorageWrites) != 0 || len(got.Logs) != 0 {
			t.Fatalf("history(%d) = %s %s, expected %s %s: %v", height, got.Result, got.Return, want, ret, err)
		}
		if java != nil {
			native, err := java.Execute(w, tx)
			if err != nil {
				t.Fatal(err)
			}
			if diff := Diff(got, native); len(diff) > 0 {
				t.Fatalf("getter %d: %+v", height, diff)
			}
		}
		checks = append(checks, getterCheck{height, got.Result, got.Return, got.EnergyUsed})
	}
	if checks[3].Return != f.ParentHeader.BlockID || checks[3].Energy != 173 {
		t.Fatal("unexpected parent read or cost")
	}
	t.Logf("TIP-2935 runtime: %d boundary calls, parent %s, cost %d; original JVM=%t", len(checks), checks[3].Return, checks[3].Energy, java != nil)
	if path := os.Getenv("GOTRON_HASH_HISTORY_REPORT"); java != nil && path != "" {
		if e := writeMeteringReport(path, map[string]any{"blockID": f.Block.BlockID, "revision": historicalV37Revision, "native": jvm, "go": proof, "getters": checks, "scope": "Canonical header inputs, controlled deployment/backing KV and getter calls. No historical installation or snapshot claim. No additional transaction credited."}); e != nil {
			t.Fatal(e)
		}
	}
}

// Reject an unavailable pre-Shanghai opcode, rather than enabling it at every height.
func TestMainnetContractBlockHistoryBeforeShanghai(t *testing.T) {
	w, tx := baseWorld(block.HistoryRuntime, 0, 0, 0)
	w.Version = 27
	tx.Data = strings.Repeat("00", 32)
	result, err := Execute(w, tx)
	if err != nil || result.Result != "ILLEGAL_OPERATION" {
		t.Fatalf("PUSH0 gate: %s %v", result.Result, err)
	}
}
