//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func scanPlan(source checkpoint.Anchor) replay.CheckpointScanPlan {
	return replay.CheckpointScanPlan{Version: 1, Network: "mainnet", GenesisID: checkpoint.MainnetGenesis,
		Source: source, FromHeight: 3, ThroughHeight: 3,
		RuleSHA256: "ff82633a5d3dd0b09d985ee4476ea74e6ac7a1ee19f96c765fb74fedbe17f118"}
}

func scanEmptyBlock(t *testing.T, prev checkpoint.Anchor) (checkpoint.Anchor, []byte) {
	t.Helper()
	key, err := crypto.NewBlockSignerHex(fmt.Sprintf("%064x", 2))
	must(t, err)
	h := &core.BlockHeaderRaw{Timestamp: prev.Timestamp + 3000, Number: prev.Number + 1, ParentHash: unhex(t, prev.ID),
		TxTrieRoot: block.ZeroHash(), WitnessAddress: key.Address()}
	hash, err := block.HeaderRawHash(h)
	must(t, err)
	sig, err := key.Sign(hash)
	must(t, err)
	id, err := block.IDFromHeaderRaw(h)
	must(t, err)
	return checkpoint.Anchor{Number: h.Number, ID: fmt.Sprintf("%x", id), Timestamp: h.Timestamp},
		encode(t, &core.Block{BlockHeader: &core.BlockHeader{RawData: h, WitnessSignature: sig}})
}

func scanOptions(t *testing.T, files map[string][]byte) options {
	t.Helper()
	base := t.TempDir()
	o := options{scan: filepath.Join(base, "archive"), out: filepath.Join(base, "result"),
		expect: digest(files["registration.json"]), solidSHA: digest(files["solid.json"])}
	must(t, os.Mkdir(o.scan, 0700))
	for name, raw := range files {
		must(t, os.WriteFile(filepath.Join(o.scan, name), raw, 0400))
	}
	t.Cleanup(func() {
		if err := os.Chmod(o.out, 0700); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	})
	return o
}

func scanOutput(t *testing.T, o options, code int, status string) scanReport {
	t.Helper()
	r, err := run(t.Context(), o)
	var buf bytes.Buffer
	if got := printScan(&buf, r, err); got != code || err != nil {
		t.Fatalf("scan: expected exit %d, got %d: %s", code, got, buf.String())
	}
	var receipt scanReceipt
	must(t, json.Unmarshal(buf.Bytes(), &receipt))
	raw := read(t, filepath.Join(o.out, "report.json"))
	var report scanReport
	must(t, json.Unmarshal(raw, &report))
	if receipt.Status != status || report.Status != status || receipt.ReportSHA != digest(raw) ||
		receipt.ScanSHA != digest(read(t, filepath.Join(o.out, "scan.json"))) || receipt.ScanSHA != report.ScanSHA256 ||
		report.SolidSHA != o.solidSHA || report.RegistrationSHA != o.expect {
		t.Fatalf("bad scan evidence: %+v", receipt)
	}
	if c := report.Candidate; c != nil {
		var child core.Block
		must(t, proto.Unmarshal(read(t, filepath.Join(o.scan, fmt.Sprintf("%d.pb", c.Child.Number))), &child))
		if receipt.ChildVersion == nil || *receipt.ChildVersion != child.BlockHeader.RawData.Version || c.BlockVersion != nil {
			t.Fatal("child version must come from the signed scan, not the stored report")
		}
	} else if receipt.ChildVersion != nil {
		t.Fatal("scan without a candidate exposed a child version")
	}
	return report
}

// The bundle control uses the real scanner before staging the simulated
// Java handoff. Block 4 is only the solid bridge; its receipts are not used.
func scanControl(t *testing.T, source, child checkpoint.Anchor, body, http []byte) (replay.CheckpointSelection, scanReview) {
	t.Helper()
	registration := pretty(t, scanPlan(source))
	solid, end := scanEmptyBlock(t, child)
	evidence := pretty(t, solidRecord{Version: 1, RegistrationSHA: digest(registration), Solid: solid, BlockSHA: digest(end)})
	o := scanOptions(t, map[string][]byte{"registration.json": registration, "solid.json": evidence,
		"3.pb": body, "3.receipts.json": http, "4.pb": end})
	r := scanOutput(t, o, 0, "CANDIDATE")
	c := r.Candidate
	if r.Eligible != 1 || r.Scanned != 1 || c == nil || c.Child != child || c.Parent != source || len(c.TxIDs) != 556 ||
		c.ReceiptsSHA256 != digest(http) || c.BlockSHA256 != digest(body) || c.Selection.SolidThrough != 4 {
		t.Fatal("scanner lost candidate evidence")
	}
	return c.Selection, scanReview{
		dir: o.out, archive: o.scan, pin: digest(read(t, filepath.Join(o.out, "report.json"))),
	}
}

func TestCheckpointScanOffline(t *testing.T) {
	source := checkpoint.Anchor{Number: 2, ID: fmt.Sprintf("%016x%048x", 2, 77), Timestamp: 6000}
	child, body := scanEmptyBlock(t, source)
	p := scanPlan(source)
	inputs := func() map[string][]byte {
		reg := pretty(t, p)
		return map[string][]byte{"registration.json": reg, "3.pb": body, "3.receipts.json": []byte("[]"),
			"solid.json": pretty(t, solidRecord{Version: 1, RegistrationSHA: digest(reg), Solid: child, BlockSHA: digest(body)})}
	}
	a, b := scanOptions(t, inputs()), scanOptions(t, inputs())
	for _, o := range []options{a, b} {
		report := scanOutput(t, o, 2, "NO_CANDIDATE")
		if report.Scanned != 1 || report.Eligible != 0 || report.Candidate != nil {
			t.Fatal("empty block did not produce a complete negative scan")
		}
	}
	for _, name := range []string{"scan.json", "report.json"} {
		path := filepath.Join(a.out, name)
		st, err := os.Stat(path)
		must(t, err)
		if st.Mode().Perm() != 0400 || !bytes.Equal(read(t, path), read(t, filepath.Join(b.out, name))) {
			t.Fatal("unsealed or non-reproducible scan")
		}
	}
	_, err := run(t.Context(), a)
	wantFailure(t, err, "new directory")
	review := scanReview{dir: a.out, archive: a.scan, pin: digest(read(t, filepath.Join(a.out, "report.json")))}
	_, err = review.preflight(t.Context(), &plan{Source: source, Parent: source, Child: child}, originalTarget)
	wantFailure(t, err, "cannot bind a NO_CANDIDATE")
	for _, tc := range []struct {
		name, part string
		code       int
	}{
		{"no solid pin", "independent solid", 2}, {"no solid record", "solid.json", 2}, {"no block", "height 3", 2},
		{"no receipts", "3.receipts.json", 2}, {"wrong rule", "fixed selection rule", 1}, {"wrong network", "mainnet", 1},
		{"registration pin", "SHA-256 mismatch", 1}, {"solid pin", "SHA-256 mismatch", 1},
		{"foreign registration", "does not bind", 1}, {"wrong terminal digest", "solid block SHA-256", 1},
		{"wrong solid ID", "solid anchor", 1}, {"unfinalized tail", "does not cover", 1},
		{"broken link", "discontinuous", 1}, {"writable", "sealed regular", 1}, {"mode", "use only", 1},
		{"inside archive", "outside", 1}, {"duplicate key", "noncanonical", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := inputs()
			plan := p
			var evidence solidRecord
			must(t, json.Unmarshal(files["solid.json"], &evidence))
			switch tc.name {
			case "wrong rule":
				plan.RuleSHA256 = strings.Repeat("0", 64)
			case "wrong network":
				plan.Network = "nile"
			case "wrong solid ID":
				evidence.Solid.ID = fmt.Sprintf("%016x%048x", 3, 123)
			case "wrong terminal digest":
				evidence.BlockSHA = strings.Repeat("1", 64)
			case "unfinalized tail":
				plan.ThroughHeight++
			case "broken link":
				plan.Source.ID = fmt.Sprintf("%016x%048x", 2, 234)
			case "no block":
				delete(files, "3.pb")
			case "no receipts":
				delete(files, "3.receipts.json")
			}
			reg := pretty(t, plan)
			if tc.name == "duplicate key" {
				reg = bytes.Replace(reg, []byte("{"), []byte(`{"schemaVersion":1,`), 1)
			}
			evidence.RegistrationSHA = digest(reg)
			if tc.name == "foreign registration" {
				evidence.RegistrationSHA = digest(body)
			}
			files["registration.json"], files["solid.json"] = reg, pretty(t, evidence)
			if tc.name == "no solid record" {
				delete(files, "solid.json")
			}
			o := scanOptions(t, files)
			switch tc.name {
			case "no solid pin":
				o.solidSHA = ""
			case "registration pin":
				o.expect = digest(body)
			case "solid pin":
				o.solidSHA = digest(body)
			case "writable":
				must(t, os.Chmod(filepath.Join(o.scan, "3.pb"), 0600))
			case "mode":
				o.execute = true
			case "inside archive":
				o.out = filepath.Join(o.scan, "bad")
			}
			got, err := run(t.Context(), o)
			wantFailure(t, err, tc.part)
			var buf bytes.Buffer
			code := printScan(&buf, got, err)
			var receipt scanReceipt
			must(t, json.Unmarshal(buf.Bytes(), &receipt))
			if code != tc.code || receipt.Status != map[int]string{1: "FAIL", 2: "BLOCKED"}[code] || receipt.ChildID != "" {
				t.Fatalf("unexpected scan verdict %d: %s", code, buf.String())
			}
			absent(t, o.out)
		})
	}
}
