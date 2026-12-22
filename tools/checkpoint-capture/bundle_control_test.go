//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/tools/jtron-oracle/trace"
)

func pretty(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := canonicalJSON(v)
	must(t, err)
	return raw
}

type bundleScenario int

const (
	missingFeePool bundleScenario = iota
	completeBlock
	wrongReceiverBalance
)

// Synthetic evidence only. The same signed block exercises both missing
// state and a complete independently specified transition. Build the cold
// databases, HTTP archive and simulated sidecar BEFORE any Go execution.
func preparedCapture(t *testing.T, scenario bundleScenario) (options, plan, replay.CheckpointSelection) {
	t.Helper()
	o, p, raw := tracePair(t)
	base := filepath.Dir(o.file)
	child := filepath.Join(base, "3")
	pid := unhex(t, p.Parent.ID)
	var tr trace.Block
	must(t, json.Unmarshal(raw, &tr))
	// Exercise the v37 schema; this revision label is synthetic, like the jar.
	p.TraceRevision, tr.Revision = trace.Target, trace.Target
	seed := tr.Transactions[0]
	tr.Transactions = nil
	owner, contract := unhex(t, seed.Owner), unhex(t, seed.Writes[0].Address)
	receiver := controlAddress(0x81)
	programs := controlPrograms(contract)
	key := func(n int) *crypto.BlockSigner {
		k, err := crypto.NewBlockSignerHex(fmt.Sprintf("%064x", n))
		must(t, err)
		return k
	}
	keys := []*crypto.BlockSigner{key(3), key(4)}
	var txs []*core.Transaction
	var ids, rows [][]byte
	var receipts []map[string]any
	var netSun int64
	for i := 0; i < 556; i++ {
		var call proto.Message
		var feeLimit int64
		var program *controlProgram
		kind := core.Transaction_Contract_TransferContract
		switch {
		case i < 208:
			kind = core.Transaction_Contract_TriggerSmartContract
			program = &programs[min(i, 2)]
			feeLimit = 10_000_000
			call = &core.TriggerSmartContract{OwnerAddress: owner, ContractAddress: program.address}
		case i == 208:
			kind = core.Transaction_Contract_TransferAssetContract
			call = &core.TransferAssetContract{OwnerAddress: owner, ToAddress: receiver, AssetName: []byte("1001"), Amount: 1}
		case i == 209:
			kind = core.Transaction_Contract_DelegateResourceContract
			call = &core.DelegateResourceContract{OwnerAddress: owner, ReceiverAddress: receiver, Balance: 1000000}
		case i == 210:
			kind = core.Transaction_Contract_UnDelegateResourceContract
			call = &core.UnDelegateResourceContract{OwnerAddress: owner, ReceiverAddress: receiver, Balance: 1000000}
		default:
			call = &core.TransferContract{OwnerAddress: owner, ToAddress: receiver, Amount: 1}
		}
		param, err := anypb.New(call)
		must(t, err)
		ret := core.Transaction_Result_SUCCESS
		if i == 1 {
			ret = core.Transaction_Result_REVERT
		}
		tx := &core.Transaction{RawData: &core.TransactionRaw{
			RefBlockBytes: pid[6:8], RefBlockHash: pid[8:16], Timestamp: int64(6000 + i), Expiration: 66000, FeeLimit: feeLimit,
			Contract: []*core.Transaction_Contract{{Type: kind, PermissionId: 2, Parameter: param}},
		}, Ret: []*core.Transaction_Result{{ContractRet: ret}}}
		id := actuator.TxID(tx)
		for _, k := range keys {
			sig, err := k.Sign(id)
			must(t, err)
			tx.Signature = append(tx.Signature, sig)
		}
		txs = append(txs, tx)
		ids = append(ids, id)
		rows = append(rows, id, number(3))

		// VM-enabled bandwidth bills the signed transaction without ret
		// plus the 64-byte result allowance. All transactions burn 2 SUN/byte.
		body := &core.Transaction{RawData: tx.RawData, Signature: tx.Signature}
		net := int64(len(encode(t, body))+64) * 2
		netSun += net
		item, row := controlReceipt(t, seed, i, id, program, net, scenario)
		tr.Transactions = append(tr.Transactions, item)
		receipts = append(receipts, row)
	}
	root, err := block.CalcTxTrieRoot(txs)
	must(t, err)
	h := &core.BlockHeaderRaw{Number: 3, Timestamp: 9000, Version: 37, ParentHash: pid, TxTrieRoot: root,
		WitnessAddress: controlAddress(4)}
	hash, err := block.HeaderRawHash(h)
	must(t, err)
	sig, err := key(2).Sign(hash)
	must(t, err)
	signed := &core.Block{BlockHeader: &core.BlockHeader{RawData: h, WitnessSignature: sig}, Transactions: txs}
	p.Child = capsule(t, child, signed)
	http, err := json.Marshal(receipts)
	must(t, err)
	http = append(http, ' ', '\n') // HTTP whitespace must survive gzip
	selection, review := scanControl(t, p.Source, p.Child, encode(t, signed), http)
	o.review = review
	put(t, child, "trans", rows...)
	slot, index, err := state.RecentTransactionRow(3, ids)
	must(t, err)
	put(t, child, "recent-transaction", slot, index)
	cid := unhex(t, p.Child.ID)
	put(t, child, "recent-block", cid[6:8], cid[8:16])
	put(t, child, "recent-block", pid[6:8], pid[8:16])
	for _, dir := range []string{o.source, child} {
		seedControlState(t, dir, dir == child, scenario, keys, key(2).Address(), receiver, programs, netSun)
	}
	java := bytes.Replace(read(t, o.java), []byte(tr.BlockID), []byte(p.Child.ID), 1)
	must(t, os.WriteFile(o.java, java, 0700))
	p.JavaSHA = digest(java)
	savePlan(t, o, p)
	tr.BlockID = p.Child.ID
	raw, err = json.Marshal(tr)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(base, "sidecar"), append(raw, '\n'), 0400))
	return o, p, selection
}

func bundleControl(t *testing.T, scenario bundleScenario) (options, scanReview) {
	t.Helper()
	o, p, selection := preparedCapture(t, scenario)
	base := filepath.Dir(o.file)
	scan := read(t, filepath.Join(o.review.dir, "scan.json"))
	http := read(t, filepath.Join(o.review.archive, "3.receipts.json"))
	got, err := run(t.Context(), o)
	must(t, err)

	frozen := filepath.Join(o.out, "frozen")
	var sealed report
	must(t, json.Unmarshal(read(t, filepath.Join(frozen, "manifest.json")), &sealed))
	if sealed.Status != "FROZEN" || sealed.Scan == nil || sealed.Scan.Status != "SCAN_PRECHECKED" ||
		sealed.Scan.ReportSHA != o.review.pin || sealed.Scan.ScanSHA != digest(scan) ||
		sealed.Scan.ReceiptsSHA != digest(http) || sealed.Scan.Transactions != 556 ||
		got.(*report).Scan == nil || *got.(*report).Scan != *sealed.Scan {
		t.Fatalf("missing or inconsistent capture precheck: %+v", sealed.Scan)
	}
	sidecar := filepath.Join(o.out, "child", "trace.json")
	report, err := run(t.Context(), options{handoff: frozen, file: o.file, traceFile: sidecar,
		expect: digest(read(t, filepath.Join(frozen, "manifest.json"))), out: filepath.Join(base, "probes")})
	must(t, err)
	handoff := pretty(t, report)
	recipe := pretty(t, bundleRecipe{Version: 1, ParentID: p.Parent.ID, ChildID: p.Child.ID,
		HandoffSHA: digest(handoff), ReceiptsSHA: digest(http), Selection: selection})
	input := filepath.Join(base, "input")
	must(t, os.Mkdir(input, 0700))
	for name, data := range map[string][]byte{"recipe.json": recipe, "handoff.json": handoff,
		"receipts.json": http, "scan.json": scan, "trace.json": read(t, sidecar)} {
		must(t, os.WriteFile(filepath.Join(input, name), data, 0400))
	}
	return options{bundle: input, expect: digest(recipe), handoff: frozen, out: filepath.Join(base, "first")}, o.review
}
