//go:build linux || darwin

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Deliberately synthetic: a delegated producer and one active two-key call.
// No VM or Java process computes these states.
func signedPair(t *testing.T) (options, plan, *core.Transaction) {
	t.Helper()
	o, p := fixture(t, true)
	dir := filepath.Dir(o.file)
	key := func(n int) *crypto.BlockSigner {
		k, err := crypto.NewBlockSignerHex(fmt.Sprintf("%064x", n))
		must(t, err)
		return k
	}
	parentKey, childKey, payer, other := key(1), key(2), key(3), key(4)
	var schedule []byte
	var witnesses [][]byte
	for i := 0; i < 28; i++ {
		addr := append([]byte{0x41}, bytes.Repeat([]byte{byte(i + 1)}, 20)...)
		witnesses = append(witnesses, addr, encode(t, &core.Witness{Address: addr}))
		if i < 27 {
			schedule = append(schedule, addr...)
		}
	}
	makeBlock := func(n int64, prev []byte, signer *crypto.BlockSigner, txs ...*core.Transaction) *core.Block {
		root, err := block.CalcTxTrieRoot(txs)
		must(t, err)
		h := &core.BlockHeaderRaw{Number: n, Timestamp: n * 3000, ParentHash: prev, TxTrieRoot: root, WitnessAddress: witnesses[n*2]}
		hash, err := block.HeaderRawHash(h)
		must(t, err)
		sig, err := signer.Sign(hash)
		must(t, err)
		return &core.Block{BlockHeader: &core.BlockHeader{RawData: h, WitnessSignature: sig}, Transactions: txs}
	}
	previous, err := checkpoint.InspectLevelDB(filepath.Join(dir, "1"))
	must(t, err)
	pb := makeBlock(2, unhex(t, previous.ID), parentKey)
	p.ParentSigner = hex.EncodeToString(parentKey.Address())
	p.Parent = capsule(t, o.source, pb)
	p.Source = p.Parent
	pid := unhex(t, p.Parent.ID)
	param, err := anypb.New(&core.TriggerSmartContract{OwnerAddress: payer.Address(), ContractAddress: witnesses[12]})
	must(t, err)
	tx := &core.Transaction{RawData: &core.TransactionRaw{
		RefBlockBytes: pid[6:8], RefBlockHash: pid[8:16], Expiration: 66000,
		Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TriggerSmartContract, PermissionId: 2, Parameter: param}},
	}, Ret: []*core.Transaction_Result{{ContractRet: core.Transaction_Result_SUCCESS}}}
	id := actuator.TxID(tx)
	for _, k := range []*crypto.BlockSigner{payer, other} {
		sig, err := k.Sign(id)
		must(t, err)
		tx.Signature = append(tx.Signature, sig)
	}
	childDir := filepath.Join(dir, "3")
	cb := makeBlock(3, pid, childKey, tx)
	p.Child = capsule(t, childDir, cb)
	put(t, childDir, "block-index", number(2), pid)
	put(t, childDir, "block", pid, encode(t, pb))
	w := &core.Account{Address: cb.BlockHeader.RawData.WitnessAddress,
		WitnessPermission: &core.Permission{Keys: []*core.Key{{Address: childKey.Address(), Weight: 1}}}}
	owner := &core.Account{Address: payer.Address(), AssetOptimized: true,
		ActivePermission: []*core.Permission{{Id: 2, Type: core.Permission_Active, Threshold: 2, Operations: bytes.Repeat([]byte{255}, 32),
			Keys: []*core.Key{{Address: payer.Address(), Weight: 1}, {Address: other.Address(), Weight: 1}}}}}
	for _, d := range []string{o.source, childDir} {
		a := p.Parent
		var ids [][]byte
		if d == childDir {
			a, ids = p.Child, [][]byte{id}
		}
		for _, name := range []string{"asset-issue", "asset-issue-v2", "votes", "contract", "code", "storage-row",
			"contract-state", "delegation", "DelegatedResource", "DelegatedResourceAccountIndex"} {
			put(t, d, name)
		}
		put(t, d, "account", w.Address, encode(t, w), owner.Address, encode(t, owner))
		put(t, d, "account-asset", append(payer.Address(), "1001"...), number(9))
		put(t, d, "witness", witnesses...)
		put(t, d, "witness_schedule", []byte("active_witnesses"), schedule)
		put(t, d, "properties", []byte("ALLOW_MULTI_SIGN"), number(1), []byte("ALLOW_ASSET_OPTIMIZATION"), number(1),
			[]byte("TOTAL_SIGN_NUM"), []byte{0, 0, 0, 5}, []byte("MAINTENANCE_TIME_INTERVAL"), number(21600000),
			[]byte("state_flag"), make([]byte, 4), []byte("CONSENSUS_LOGIC_OPTIMIZATION"), number(1),
			[]byte("BURN_TRX_AMOUNT"), number(7), []byte("TOTAL_TRANSACTION_COST"), number(8),
			[]byte("TOTAL_CREATE_ACCOUNT_COST"), number(9))
		hash := unhex(t, a.ID)
		put(t, d, "recent-block", hash[6:8], hash[8:16])
		slot, raw, err := state.RecentTransactionRow(a.Number, ids)
		must(t, err)
		put(t, d, "recent-transaction", slot, raw)
	}
	put(t, o.source, "trans")
	put(t, childDir, "trans", id, number(3))
	savePlan(t, o, p)
	return o, p, tx
}

func wantFailure(t *testing.T, err error, msg string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("expected %q, got %v", msg, err)
	}
}

func TestHandoffAndPortableProbes(t *testing.T) {
	o, p, tx := signedPair(t)
	txid := hex.EncodeToString(actuator.TxID(tx))
	_, err := capture(t.Context(), o, p.fixedPair())
	must(t, err)
	dir := filepath.Join(o.out, "frozen")
	manifest := read(t, filepath.Join(dir, "manifest.json"))
	h := options{handoff: dir, file: o.file, expect: digest(manifest), out: filepath.Join(filepath.Dir(o.file), "probes")}
	var frozen report
	must(t, json.Unmarshal(manifest, &frozen))

	t.Run("reject wrong manifest, plan and stage", func(t *testing.T) {
		bad := h
		bad.expect = digest([]byte("unrelated"))
		_, err := run(t.Context(), bad)
		wantFailure(t, err, "SHA-256 mismatch")
		bad = h
		bad.file = filepath.Join(t.TempDir(), "other.json")
		other := p
		other.JarSHA = digest([]byte("other version"))
		savePlan(t, bad, other)
		_, err = run(t.Context(), bad)
		wantFailure(t, err, "bound to the supplied")
		bad = h
		bad.out = filepath.Join(dir, "parent", "export")
		_, err = run(t.Context(), bad)
		wantFailure(t, err, "outside")
		bad = h
		bad.execute = true
		_, err = run(t.Context(), bad)
		wantFailure(t, err, "another mode")
		absent(t, h.out)
		s := *frozen.Child
		x := frozen
		x.Child = &s
		s.ExitCode = nil
		wantFailure(t, validateFrozen(&x, &p), "successful Java exit")
		s = *frozen.Child
		s.Database = nil
		wantFailure(t, validateFrozen(&x, &p), "database checksum")
		s = *frozen.Child
		s.Tip = frozen.Parent.Tip
		wantFailure(t, validateFrozen(&x, &p), "inconsistent capture stage")
	})

	result, err := run(t.Context(), h)
	must(t, err)
	r := result.(*handoffReport)
	if r.Status != "HANDOFF_OK" || len(r.Stores) != 20 || !r.Exported || r.ParentDB != *frozen.Parent.Database ||
		r.ChildDB != *frozen.Child.Database || r.ParentDB.SHA256 == r.ChildDB.SHA256 ||
		r.Probe.Permissions.Signatures != 2 || r.Probe.Permissions.Multisigned != 1 || r.Probe.Permissions.Active != 1 ||
		r.Probe.TAPOS != 1 || r.Probe.Parent.Inventory.Witnesses != 28 || r.Probe.Child.Inventory.Witnesses != 28 ||
		r.Probe.Parent.Active != 27 || r.Probe.Child.IndexRows != 2 || r.Probe.Parent.IndexRows != 1 {
		t.Fatalf("unexpected handoff: %+v %+v", r, r.Probe)
	}
	_, err = run(t.Context(), h)
	wantFailure(t, err, "new directory")
	recheck := options{probes: h.out, expect: digest(read(t, filepath.Join(h.out, "handoff.json")))}
	receipt, err := run(t.Context(), recheck)
	must(t, err)
	if receipt.(*probeReceipt).Status != "PROBES_OK" {
		t.Fatal(receipt)
	}
	testIncompleteProbes(t, h.out, r, txid)
	t.Run("probe bundle remains bound to both exact exports", func(t *testing.T) {
		bad := recheck
		bad.expect = h.expect // manifest.json is not the handoff.json pin
		_, err := run(t.Context(), bad)
		wantFailure(t, err, "SHA-256 mismatch")
		name := filepath.Join(h.out, r.Probe.Parent.Inventory.ObservedSHA256+".readset.json.gz")
		must(t, os.Rename(name, name+".held-out"))
		_, err = run(t.Context(), recheck)
		if !os.IsNotExist(err) {
			t.Fatalf("missing export was not rejected: %v", err)
		}
	})

	t.Run("full checksum covers a non-probed file and requires read-only mode", func(t *testing.T) {
		target := filepath.Join(dir, "child", "height")
		check := h
		check.out = filepath.Join(t.TempDir(), "new")
		must(t, os.Chmod(target, 0600))
		_, err := run(t.Context(), check)
		wantFailure(t, err, "writable frozen entry")
		must(t, os.WriteFile(target, []byte("9"), 0600))
		must(t, os.Chmod(target, 0400))
		_, err = run(t.Context(), check)
		wantFailure(t, err, "database checksum mismatch")
		absent(t, check.out)
		must(t, os.Chmod(target, 0600))
		must(t, os.WriteFile(target, []byte("3"), 0600))
		must(t, os.Chmod(target, 0400))
	})
	t.Run("read-only handoff does not require probes", func(t *testing.T) {
		check := h
		check.out = ""
		got, err := verifyHandoff(t.Context(), check)
		must(t, err)
		if got.Exported || got.Status != "HANDOFF_OK" || got.ParentDB != r.ParentDB || got.ChildDB != r.ChildDB {
			t.Fatal("restored bytes did not reproduce the native digests")
		}
	})
	t.Run("mandatory but unqueried store must exist", func(t *testing.T) {
		parent := filepath.Join(dir, "parent")
		table := filepath.Join(parent, "contract-state")
		must(t, os.Chmod(parent, 0700))
		must(t, os.Chmod(table, 0700))
		must(t, os.Rename(table, filepath.Join(o.out, "held-out")))
		must(t, os.Chmod(parent, 0500))
		check := h
		check.out = ""
		_, err := run(t.Context(), check)
		wantFailure(t, err, `parent: handoff store "contract-state"`)
	})
}

// Rehash malformed probe data so failures exercise semantic checks, not
// just a filename/digest mismatch. Original exports are never modified.
func testIncompleteProbes(t *testing.T, dir string, r *handoffReport, txid string) {
	type data struct {
		Version int                        `json:"version"`
		Anchor  checkpoint.Anchor          `json:"stateTip"`
		Points  map[string][]byte          `json:"points"`
		Witness json.RawMessage            `json:"completeWitnessRange,omitempty"`
		Assets  map[string]json.RawMessage `json:"completeAccountAssetPrefixes"`
	}
	type pointMap = map[string][]byte
	readSet := func(hash string) data {
		z, err := gzip.NewReader(bytes.NewReader(read(t, filepath.Join(dir, hash+".readset.json.gz"))))
		must(t, err)
		var d data
		must(t, json.NewDecoder(z).Decode(&d))
		must(t, z.Close())
		return d
	}
	parent, child := r.Probe.Parent.Inventory, r.Probe.Child.Inventory
	set := readSet(parent.ObservedSHA256)
	if v, ok := set.Points["trans:"+txid]; !ok || v != nil {
		t.Fatal("missing observed absence for new txID")
	}
	t.Run("independent prior signing key", func(t *testing.T) {
		bad := *r
		bad.Plan.ParentSigner = r.Probe.Parent.Witness
		wantFailure(t, recheckProbes(t.Context(), dir, &bad), "parent witness signature")
	})
	replaceBlockSig := func(rows pointMap, key string) {
		var b core.Block
		must(t, proto.Unmarshal(rows[key], &b))
		b.BlockHeader.WitnessSignature = nil
		rows[key] = encode(t, &b)
	}
	for _, tc := range []struct {
		name  string
		child bool
		edit  func(*data)
		want  string
	}{
		{"unknown is not absent", false, func(d *data) { delete(d.Points, "trans:"+txid) }, "unknown checkpoint point"},
		{"duplicate transaction", false, func(d *data) { d.Points["trans:"+txid] = number(1) }, "duplicate transaction"},
		{"unavailable asset prefix", false, func(d *data) { d.Assets = map[string]json.RawMessage{} }, "unknown account-asset prefix"},
		{"missing witness range", true, func(d *data) { d.Witness = nil }, "missing complete native witness range"},
		{"missing standby", false, func(d *data) { delete(d.Points, "witness:41"+strings.Repeat("1c", 20)) }, "incomplete or modified native witness range"},
		{"wrong TAPOS", false, func(d *data) { d.Points["recent-block:0002"] = make([]byte, 8) }, "TAPOS"},
		{"child cannot delegate its own signature", false, func(d *data) {
			addr := r.Probe.Child.Witness
			d.Points["account:"+addr] = encode(t, &core.Account{Address: unhex(t, addr)})
		}, "child witness admission"},
		{"no permission", false, func(d *data) {
			for addr := range d.Assets {
				d.Points["account:"+addr] = encode(t, &core.Account{Address: unhex(t, addr)})
			}
		}, "missing permission 2"},
		{"wrong child index", true, func(d *data) { d.Points["trans:"+txid] = number(2) }, "wrong transaction-index"},
		{"missing ring", true, func(d *data) { delete(d.Points, "recent-transaction:0003") }, "unknown checkpoint point"},
		{"child signature", true, func(d *data) { replaceBlockSig(d.Points, "block:"+r.Plan.Child.ID) }, "child witness admission"},
		{"retained parent signed bytes", true, func(d *data) { replaceBlockSig(d.Points, "block:"+r.Plan.Parent.ID) }, "different signed parent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := *r
			probe := *r.Probe
			bad.Probe = &probe
			p, c := *parent, *child
			probe.Parent.Inventory, probe.Child.Inventory = &p, &c
			inv := &p
			if tc.child {
				inv = &c
			}
			d := readSet(inv.ObservedSHA256)
			tc.edit(&d)
			raw, err := json.Marshal(d)
			must(t, err)
			inv.ObservedSHA256 = digest(raw)
			var out bytes.Buffer
			z := gzip.NewWriter(&out)
			_, err = z.Write(raw)
			must(t, err)
			must(t, z.Close())
			must(t, os.WriteFile(filepath.Join(dir, inv.ObservedSHA256+".readset.json.gz"), out.Bytes(), 0600))
			wantFailure(t, recheckProbes(t.Context(), dir, &bad), tc.want)
		})
	}
}
