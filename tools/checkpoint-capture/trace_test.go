//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/tools/jtron-oracle/trace"
)

// The stand-in must get the exact child-only JVM selector. The actual
// writer is exercised separately by the JDK control, not by this shell.
func tracePair(t *testing.T) (options, plan, []byte) {
	t.Helper()
	o, p, tx := signedPair(t)
	p.TraceRevision, p.TraceHookSHA = trace.Compat, trace.HookSHA256()
	dir := filepath.Dir(o.file)
	java := strings.Replace(fakeJava, "test \"$1\" = -jar",
		"test \"$1\" = -Dgotron.trace.block="+p.Child.ID+" || exit 11\nshift\ntest \"$1\" = -jar", 1)
	java += `if [ -e "$root/sidecar" ]; then cp "$root/sidecar" trace.json; chmod 400 trace.json; fi
`
	must(t, os.WriteFile(o.java, []byte(java), 0700))
	p.JavaSHA = digest(read(t, o.java))
	savePlan(t, o, p)
	var call core.TriggerSmartContract
	must(t, tx.RawData.Contract[0].Parameter.UnmarshalTo(&call))
	meta := &core.SmartContract{ContractAddress: call.ContractAddress, OriginAddress: call.OwnerAddress, Version: 1}
	var slot, word [32]byte
	slot[31], word[31] = 1, 2
	physical, err := checkpoint.PhysicalRowKey(meta.ContractAddress, slot, meta)
	must(t, err)
	for _, d := range []string{o.source, filepath.Join(dir, "3")} {
		put(t, d, "contract", meta.ContractAddress, encode(t, meta))
	}
	put(t, filepath.Join(dir, "3"), "storage-row", physical[:], word[:])
	info := &core.TransactionInfo{Id: actuator.TxID(tx), BlockNumber: p.Child.Number, BlockTimeStamp: p.Child.Timestamp,
		ContractAddress: call.ContractAddress, ContractResult: [][]byte{{}}, Fee: 1,
		Receipt: &core.ResourceReceipt{Result: core.Transaction_Result_SUCCESS, NetUsage: 100, EnergyUsageTotal: 10, EnergyUsage: 10}}
	owner := hex.EncodeToString(call.OwnerAddress)
	b := trace.Block{Version: 1, Revision: p.TraceRevision, HookSHA: p.TraceHookSHA, Number: p.Child.Number,
		Timestamp: p.Child.Timestamp, ParentID: p.Parent.ID, BlockID: p.Child.ID, Transactions: []trace.Transaction{{
			ID: hex.EncodeToString(info.Id), State: "COMMIT", Info: hex.EncodeToString(encode(t, info)), Owner: owner, NetPayer: owner,
			Origin: owner, MultiSignFee: 1, EnergyTotal: 10, Writes: []trace.Write{{Address: hex.EncodeToString(call.ContractAddress),
				Slot: hex.EncodeToString(slot[:]), Before: fmt.Sprintf("%064x", 0), After: hex.EncodeToString(word[:])}},
		}}}
	raw, err := json.Marshal(b)
	must(t, err)
	return o, p, append(raw, '\n')
}

func TestFrozenTraceHandoff(t *testing.T) {
	o, p, raw := tracePair(t)
	base := filepath.Dir(o.file)
	if _, err := run(t.Context(), options{traceFile: "not-an-input"}); err == nil {
		t.Fatal("unexpected trace flag accepted")
	}
	// No selector fallback: if the jar didn't emit a trace, no FROZEN.
	missing := o
	missing.out = filepath.Join(base, "no-trace")
	_, err := capture(t.Context(), missing, p.fixedPair())
	wantFailure(t, err, "child trace")
	absent(t, filepath.Join(missing.out, "frozen"))
	must(t, os.WriteFile(filepath.Join(base, "sidecar"), raw, 0400))
	r, err := capture(t.Context(), o, p.fixedPair())
	must(t, err)
	if r.Parent.Trace != nil || r.Child.Trace == nil || r.Child.Trace.SHA256 != digest(raw) || r.Child.Trace.Writes != 1 {
		t.Fatalf("incorrect frozen trace: %+v", r.Child.Trace)
	}
	sealed := filepath.Join(o.out, "frozen")
	h := options{handoff: sealed, file: o.file, expect: digest(read(t, filepath.Join(sealed, "manifest.json"))), out: filepath.Join(base, "probes")}
	_, err = run(t.Context(), h)
	wantFailure(t, err, "-trace")
	h.traceFile = filepath.Join(base, "changed.json")
	must(t, os.WriteFile(h.traceFile, bytes.Replace(raw, []byte(`"energyTotal":10`), []byte(`"energyTotal":11`), 1), 0400))
	_, err = run(t.Context(), h)
	wantFailure(t, err, "SHA-256 mismatch")
	absent(t, h.out)
	h.traceFile = filepath.Join(o.out, "child", "trace.json")
	bad := *r.Child.Trace
	bad.Writes = 0
	_, err = verifyJavaTrace(t.Context(), &p, sealed, h.traceFile, &bad)
	wantFailure(t, err, "summary differs")
	got, err := run(t.Context(), h)
	must(t, err)
	report := got.(*handoffReport)
	if !report.Exported || report.Trace == nil || *report.Trace != *r.Child.Trace {
		t.Fatalf("missing handoff trace: %+v", report)
	}
	_, err = verifyProbes(t.Context(), h.out, digest(read(t, filepath.Join(h.out, "handoff.json"))))
	must(t, err)
	r.Child.Trace = nil
	wantFailure(t, validateFrozen(r, &p), "trace evidence")
}

func TestTracePinsAndSidecar(t *testing.T) {
	o, p := fixture(t, true)
	raw := read(t, o.file)
	must(t, os.WriteFile(o.file, append(raw[:len(raw)-1], `,"traceRevision":null,"traceHookSHA256":""}`...), 0600))
	_, err := readPlan(o.file)
	wantFailure(t, err, "traceHookSHA256")
	p.TraceRevision = trace.Compat
	savePlan(t, o, p)
	_, err = readPlan(o.file)
	wantFailure(t, err, "traceHookSHA256")
	p.TraceHookSHA = digest([]byte("unreviewed hook"))
	savePlan(t, o, p)
	_, err = readPlan(o.file)
	wantFailure(t, err, "traceHookSHA256")
	p.TraceHookSHA = trace.HookSHA256()
	p.TraceRevision = strings.Repeat("a", 40)
	savePlan(t, o, p)
	_, err = readPlan(o.file)
	wantFailure(t, err, "traceRevision")
	path := filepath.Join(t.TempDir(), "sidecar")
	must(t, os.WriteFile(path, []byte("not sealed"), 0600))
	_, err = readTrace(t.Context(), path, nil)
	wantFailure(t, err, "sealed regular trace")
	must(t, os.Chmod(path, 0400))
	must(t, os.Symlink(path, path+".link"))
	_, err = readTrace(t.Context(), path+".link", nil)
	wantFailure(t, err, "sealed regular trace")
}
