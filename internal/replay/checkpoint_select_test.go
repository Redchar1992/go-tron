package replay

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Reconstruct the original signed capsule; the HTTP bytes, external
// denominator and ID are taken from the immutable archive, not this scanner.
func archivedScanInputs(t *testing.T) (checkpointTarget, *core.Block, []byte) {
	t.Helper()
	var target checkpointTarget
	pin, err := os.ReadFile(targetBase + ".target.json")
	targetOK(t, err)
	targetOK(t, json.Unmarshal(pin, &target))
	_, b, err := LoadPinnedCheckpoint(targetBase+".json", targetDigest(pin))
	targetOK(t, err)
	f, err := os.Open(targetBase + ".receipts.json.gz")
	targetOK(t, err)
	defer f.Close()
	z, err := gzip.NewReader(f)
	targetOK(t, err)
	defer z.Close()
	http, err := io.ReadAll(io.LimitReader(z, 32<<20))
	targetOK(t, err)
	return target, b, http
}

func TestCheckpointScanArchive(t *testing.T) {
	target, b, http := archivedScanInputs(t)
	wire, err := proto.Marshal(b)
	targetOK(t, err)
	p := CheckpointScanPlan{Version: 1, Network: "mainnet", GenesisID: checkpoint.MainnetGenesis, RuleSHA256: target.RuleSHA256,
		Source: target.Parent, FromHeight: target.Child.Number, ThroughHeight: target.Child.Number}
	run := func(body, receipts []byte) (*CheckpointScanResult, error) {
		return ScanCheckpoint(t.Context(), p, target.Child, func(int64, bool) ([]byte, []byte, error) { return body, receipts, nil })
	}
	r, err := run(wire, http)
	targetOK(t, err)
	if r.Candidate != nil || r.Status != "BLOCKED" || r.Scanned != 1 || r.Eligible != 1 || !strings.Contains(r.Reason, "86495208") {
		t.Fatal("relabelled or skipped the historical sample")
	}
	var scan checkpointScan
	targetOK(t, json.Unmarshal(r.Scan, &scan))
	if len(scan.Rows) != 1 || scan.Rows[0].ID != target.Child.ID || scan.Rows[0].Parent != target.Parent.ID ||
		!maps.Equal(scan.Rows[0].Types, target.Types) || !maps.Equal(scan.Rows[0].Outcomes, target.Oracle.Outcomes) ||
		scan.Rows[0].Multisigned != 7 {
		t.Fatal("historical denominator or signed links changed")
	}
	t.Logf("archive #%d: %v, %v, multisigned=%d; %s", target.Child.Number, scan.Rows[0].Types, scan.Rows[0].Outcomes, scan.Rows[0].Multisigned, r.Status)
	// Truncating the body or changing even a signature suffix breaks the full leaf root.
	b.Transactions[162].Signature[0][67] ^= 1
	mutated, err := proto.Marshal(b)
	targetOK(t, err)
	if _, err = run(mutated, http); err == nil || !strings.Contains(err.Error(), "Merkle") {
		t.Fatalf("accepted altered signature suffix: %v", err)
	}
	var rows []json.RawMessage
	targetOK(t, json.Unmarshal(http, &rows))
	for _, tc := range []struct {
		name   string
		change func([]json.RawMessage)
	}{
		{"order", func(a []json.RawMessage) { a[0], a[1] = a[1], a[0] }},
		{"duplicate", func(a []json.RawMessage) { a[0] = a[1] }},
		{"outcome", func(a []json.RawMessage) {
			for i, v := range a {
				if bytes.Contains(v, []byte("OUT_OF_ENERGY")) {
					a[i] = bytes.Replace(v, []byte("OUT_OF_ENERGY"), []byte("SUCCESS"), 1)
					return
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := slices.Clone(rows)
			tc.change(bad)
			payload, err := json.Marshal(bad)
			targetOK(t, err)
			if _, err := run(wire, payload); err == nil {
				t.Fatal("conflicting receipt archive accepted")
			}
		})
	}
}

func TestCheckpointScanInterval(t *testing.T) {
	target, b, http := archivedScanInputs(t)
	// Synthetic links and timestamps, not an execution or admission claim.
	// Include two qualifying bodies, plus a prefix, empty and native-only
	// rows, a tail after the second match and a later solid anchor.
	p := CheckpointScanPlan{Version: 1, Network: "mainnet", GenesisID: checkpoint.MainnetGenesis, RuleSHA256: target.RuleSHA256,
		Source: target.Child, FromHeight: target.Child.Number + 2, ThroughHeight: target.Child.Number + 6}
	key, err := crypto.NewBlockSignerHex(strings.Repeat("01", 32))
	targetOK(t, err)
	var rows []map[string]any
	dec := json.NewDecoder(bytes.NewReader(http))
	dec.UseNumber()
	targetOK(t, dec.Decode(&rows))
	var native int
	for rows[native]["receipt"].(map[string]any)["result"] != nil {
		native++
	}
	blocks, archives := map[int64][]byte{}, map[int64][]byte{}
	prev := p.Source
	var first, parent checkpoint.Anchor
	for n := p.Source.Number + 1; n <= p.ThroughHeight+1; n++ {
		var txs []*core.Transaction
		infos := []map[string]any{}
		switch n {
		case p.FromHeight + 1:
			txs = b.Transactions[native : native+1]
			infos = rows[native : native+1]
		case p.FromHeight + 2, p.FromHeight + 3:
			txs = b.Transactions
			infos = rows
		}
		root, err := block.CalcTxTrieRoot(txs)
		targetOK(t, err)
		pid, err := hex.DecodeString(prev.ID)
		targetOK(t, err)
		h := &core.BlockHeaderRaw{Number: n, Timestamp: prev.Timestamp + 3000, ParentHash: pid, TxTrieRoot: root, WitnessAddress: key.Address()}
		// A trace overlay cannot cover the first match. It is still the
		// selected child, not the later match or the terminal bridge.
		if n == p.FromHeight+2 {
			h.Version = 38
		} else if n == p.FromHeight+3 {
			h.Version = 35
		}
		hash, err := block.HeaderRawHash(h)
		targetOK(t, err)
		sig, err := key.Sign(hash)
		targetOK(t, err)
		blocks[n], err = proto.Marshal(&core.Block{BlockHeader: &core.BlockHeader{RawData: h, WitnessSignature: sig}, Transactions: txs})
		targetOK(t, err)
		for _, row := range infos {
			row["blockNumber"], row["blockTimeStamp"] = n, h.Timestamp
		}
		archives[n], err = json.Marshal(infos)
		targetOK(t, err)
		id, err := block.IDFromHeaderRaw(h)
		targetOK(t, err)
		a := checkpoint.Anchor{Number: n, ID: HexBytes(id), Timestamp: h.Timestamp}
		if n == p.FromHeight+2 {
			first, parent = a, prev
		}
		prev = a
	}
	load := func(n int64, need bool) ([]byte, []byte, error) {
		if need != (n >= p.FromHeight && n <= p.ThroughHeight) {
			t.Fatal("wrong receipt interval")
		}
		if blocks[n] == nil {
			return nil, nil, os.ErrNotExist
		}
		if !need {
			return blocks[n], nil, nil
		}
		return blocks[n], archives[n], nil
	}
	r, err := ScanCheckpoint(t.Context(), p, prev, load)
	targetOK(t, err)
	c := r.Candidate
	if r.Status != "CANDIDATE" || r.Scanned != 5 || r.Eligible != 2 || c == nil || c.Child != first || c.Parent != parent ||
		c.BlockVersion == nil || *c.BlockVersion != 38 ||
		c.TxTrieRoot != target.TxTrieRoot || !slices.Equal(c.TxIDs, target.TxIDs) || c.ReceiptsSHA256 != targetDigest(archives[first.Number]) ||
		c.Selection.SolidThrough != prev.Number || c.Selection.FirstEligibleID != first.ID || c.Selection.ScanSHA256 != targetDigest(r.Scan) {
		t.Fatal("did not bind first complete candidate")
	}
	// Exercise the existing downstream bundle verifier, not a new schema.
	var scan checkpointScan
	targetOK(t, json.Unmarshal(r.Scan, &scan))
	target.Parent, target.Child, target.Selection = parent, first, &c.Selection
	targetOK(t, target.checkScan(p.Source, scan.Rows[1].Parent, r.Scan))
	archives[p.ThroughHeight] = []byte("[ ]\n")
	second, err := ScanCheckpoint(t.Context(), p, prev, load)
	targetOK(t, err)
	if !bytes.Equal(second.Scan, r.Scan) || second.ArchiveSHA256 == r.ArchiveSHA256 {
		t.Fatal("must bind the unselected HTTP bytes separately from the counters")
	}
	archives[p.ThroughHeight] = []byte("null")
	if got, err := ScanCheckpoint(t.Context(), p, prev, load); err == nil || got != nil {
		t.Fatal("selected before validating the tail")
	}
	archives[p.ThroughHeight] = []byte("[]")
	delete(blocks, prev.Number)
	if got, err := ScanCheckpoint(t.Context(), p, prev, load); !errors.Is(err, os.ErrNotExist) || got != nil {
		t.Fatal("missing solid bridge accepted")
	}
}
