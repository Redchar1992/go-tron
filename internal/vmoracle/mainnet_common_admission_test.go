package vmoracle

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"google.golang.org/protobuf/proto"
)

func TestMainnetContractBlockCommonAdmission(t *testing.T) { checkCommonAdmission(t, nil) }

type admissionExample struct {
	name string
	tx   *core.Transaction
	want [3]bool // legacy, optimized normal, optimized post-maintenance
}

func admissionExamples(t *testing.T, head int64) []admissionExample {
	t.Helper()
	base := func(d int64) *core.Transaction {
		return &core.Transaction{RawData: &core.TransactionRaw{Expiration: head + d, Contract: []*core.Transaction_Contract{{}}}}
	}
	var rows []admissionExample
	for _, d := range []int64{-1, 0, 1, 2999, 3000, 3001, 8999, 9000, 9001, 86399999, 86400000, 86400001} {
		limit := d <= 86400000
		rows = append(rows, admissionExample{fmt.Sprintf("expiration%+dms", d), base(d), [3]bool{d > 0 && limit, d >= 3000 && limit, d >= 9000 && limit}})
	}
	for _, n := range []int{0, 2} {
		tx := base(60_000)
		tx.RawData.Contract = nil
		for i := 0; i < n; i++ {
			tx.RawData.Contract = append(tx.RawData.Contract, &core.Transaction_Contract{})
		}
		rows = append(rows, admissionExample{fmt.Sprintf("%d contracts", n), tx, [3]bool{}})
	}
	tx := base(60_000)
	tx.Ret = []*core.Transaction_Result{{}, {}}
	rows = append(rows, admissionExample{"extra signed result", tx, [3]bool{true, false, false}})
	// Isolate the reserve cutpoint and the absolute cutpoint. For the latter,
	// all padding is in the signed result (and vanishes from clearRet()).
	for _, inResult := range []bool{false, true} {
		for _, delta := range []int{-1, 0, 1} {
			tx := base(60_000)
			target := 512000 + delta
			if inResult {
				tx.Ret = []*core.Transaction_Result{{OrderId: make([]byte, 512000)}}
				tx.Ret[0].OrderId = tx.Ret[0].OrderId[:target-(proto.Size(tx)-512000)]
			} else {
				target -= 128
				tx.RawData.Data = make([]byte, 512000)
				tx.RawData.Data = tx.RawData.Data[:target-(proto.Size(tx)-512000)]
			}
			if proto.Size(tx) != target {
				t.Fatal("bad boundary vector", target, proto.Size(tx))
			}
			rows = append(rows, admissionExample{fmt.Sprintf("result padding %t size %d", inResult, target), tx, [3]bool{!inResult || delta <= 0, delta <= 0, delta <= 0}})
		}
	}
	return rows
}

type admissionBatch struct {
	NextSlot            int64
	ChildSlot           int64
	ChildTimeAdmissible bool
	Accepted            []string
	Controls            []bool
}

func checkCommonAdmission(t *testing.T, java *OracleClient) {
	t.Helper()
	f, err := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test", "differential", "testdata", "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.SignedBlock()
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.AuditHeaderAdmission(b)
	if err != nil || a == nil || len(b.Transactions) != 556 {
		t.Fatal("unbound signed target", err)
	}
	_, policy, _, err := f.AuditBandwidth(b)
	if err != nil || policy.ConsensusLogicOptimization != 1 {
		t.Fatal("unresolved signed-block optimization switch", err)
	}
	h, err := f.ParentHeader.CapturedHeader()
	if err != nil {
		t.Fatal(err)
	}
	parentID, err := block.ID(&core.Block{BlockHeader: h})
	if err != nil || !bytes.Equal(parentID, b.BlockHeader.RawData.ParentHash) || f.ParentHeader.Number+1 != f.Block.Number {
		t.Fatal("wrong parent header", err)
	}
	wire := func(m proto.Message) string {
		v, e := proto.Marshal(m)
		if e != nil {
			t.Fatal(e)
		}
		return hex.EncodeToString(v)
	}
	head := h.RawData.Timestamp
	sizes := 0
	minGap, maxGap := int64(math.MaxInt64), int64(0)
	examples := admissionExamples(t, head)
	in := CommonAdmissionInput{Block: wire(b), Parent: wire(h)}
	for _, ex := range examples {
		tx := proto.CloneOf(ex.tx)
		c := AdmissionControl{DataBytes: len(tx.RawData.Data)}
		tx.RawData.Data = nil
		if len(tx.Ret) > 0 {
			c.ResultBytes = len(tx.Ret[0].OrderId)
			tx.Ret[0].OrderId = nil
		}
		c.Wire = wire(tx)
		in.Controls = append(in.Controls, c)
	}
	var goBatches []admissionBatch
	for mode := 0; mode < 3; mode++ {
		p := block.InclusionPolicy{ParentMS: head, Optimized: mode != 0, AfterMaintenance: mode == 2}
		batch := admissionBatch{NextSlot: head + 3000}
		if mode == 2 {
			batch.NextSlot = head + 9000
		}
		check := func(tx *core.Transaction) bool { return p.CheckCounts(tx) == nil && p.CheckCommon(tx) == nil }
		for _, tx := range b.Transactions {
			if check(tx) {
				batch.Accepted = append(batch.Accepted, hex.EncodeToString(actuator.TxID(tx)))
			}
			if mode == 1 {
				gap := tx.RawData.Expiration - head
				minGap = min(minGap, gap)
				maxGap = max(maxGap, gap)
				sizes = max(sizes, proto.Size(tx))
			}
		}
		if want := []int{556, 556, 553}[mode]; len(batch.Accepted) != want {
			t.Fatalf("mode %d: %d accepted, want %d", mode, len(batch.Accepted), want)
		}
		for _, ex := range examples {
			orig := proto.CloneOf(ex.tx)
			ok := check(ex.tx)
			if ok != ex.want[mode] || !proto.Equal(ex.tx, orig) {
				t.Fatalf("mode %d %s: accepted %t, want %t, wire unchanged %t", mode, ex.name, ok, ex.want[mode], proto.Equal(ex.tx, orig))
			}
			batch.Controls = append(batch.Controls, ok)
		}
		goBatches = append(goBatches, batch)
	}
	t.Logf("signed transaction acceptance legacy/normal/post-maintenance: %d/%d/%d of 556; expiration from parent [%d,%d] ms, max serialized size %d bytes, %d boundary controls per policy", len(goBatches[0].Accepted), len(goBatches[1].Accepted), len(goBatches[2].Accepted), minGap, maxGap, sizes, len(examples))
	if java == nil {
		return
	}
	var native struct {
		BlockID, ParentID string
		Batches           []admissionBatch
		ChildFlags        []int
	}
	if err = java.roundTrip(Request{Method: "commonAdmission", CommonAdmission: &in}, &native); err != nil {
		t.Fatal(err)
	}
	if native.ParentID != f.ParentHeader.BlockID || native.BlockID != f.Block.BlockID || len(native.Batches) != 3 || !slices.Equal(native.ChildFlags, []int{1, 1, 0}) {
		t.Fatalf("unbound native response at %s/%s", native.ParentID, native.BlockID)
	}
	counts := []int{}
	var sensitive []map[string]any
	afterMaintenance := map[string]bool{}
	for _, id := range native.Batches[2].Accepted {
		afterMaintenance[id] = true
	}
	for i, tx := range b.Transactions {
		id := hex.EncodeToString(actuator.TxID(tx))
		if !afterMaintenance[id] {
			sensitive = append(sensitive, map[string]any{"index": i, "txID": id, "expirationAfterParentMS": tx.RawData.Expiration - head})
		}
	}
	if len(sensitive) != 3 {
		t.Fatal("changed historical expiration cohort", sensitive)
	}
	for k, g := range goBatches {
		n := native.Batches[k]
		if n.NextSlot != g.NextSlot || n.ChildSlot != []int64{1, 1, 0}[k] || n.ChildTimeAdmissible != (k != 2) || !slices.Equal(n.Accepted, g.Accepted) || !slices.Equal(n.Controls, g.Controls) {
			t.Fatalf("native mismatch, mode %d: slots %d/%d, accepted %d/%d, controls %v/%v", k, n.NextSlot, g.NextSlot, len(n.Accepted), len(g.Accepted), n.Controls, g.Controls)
		}
		counts = append(counts, len(n.Accepted))
	}
	if path := os.Getenv("GOTRON_COMMON_ADMISSION_REPORT"); path != "" {
		if err = writeMeteringReport(path, map[string]any{
			"referenceRevision":          historicalV37Revision,
			"blockHeight":                f.Block.Number,
			"blockID":                    native.BlockID,
			"parentID":                   native.ParentID,
			"parentTimestampMS":          head,
			"proposalEvidenceSHA256":     f.BandwidthEvidenceSHA256,
			"consensusLogicOptimization": policy.ConsensusLogicOptimization,
			"modes":                      []string{"legacy-control", "optimized-normal-slot", "optimized-post-maintenance-slot"},
			"matchedAcceptedCounts":      counts,
			"referenceHeaderSlotsNormalAndPostMaintenance":       []int64{native.Batches[1].ChildSlot, native.Batches[2].ChildSlot},
			"referenceAcceptsHeaderTimeNormalAndPostMaintenance": []bool{native.Batches[1].ChildTimeAdmissible, native.Batches[2].ChildTimeAdmissible},
			"postMaintenanceOnlyRejections":                      sensitive,
			"maintenanceBoundaryChildFlags":                      native.ChildFlags,
			"matchedBoundaryControlsPerMode":                     len(examples),
			"minExpirationAfterParentMS":                         minGap,
			"maxExpirationAfterParentMS":                         maxGap,
			"maxSignedTransactionBytes":                          sizes,
			"fullBlockSignedOff":                                 false,
			"scope":                                              "Native admission and slot checks. Only the normal clock admits the canonical child time, even with a permissive controlled witness schedule. Not a raw state_flag read, actual election, authorization, VM execution or post-state proof.",
		}); err != nil {
			t.Fatal(err)
		}
	}
}
