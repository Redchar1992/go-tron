package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

// Build a local, unsigned candidate and recompute both later rechecks, the
// later solids, full header ID and bridge using its actual ordered body.
func cliTxWindow109(t *testing.T, fields [][2]byte) (window, wire []byte, ref cliHeaderRef107, root [32]byte) {
	t.Helper()
	original, proof, _, _ := cliEmptyBlock108(t)
	heads := bridgeHeaders107(t, proof, 2)
	if len(fields) < 2 || len(fields) > 3 {
		t.Fatal("fixture requires two or three synthetic transactions")
	}
	txs := make([]*core.Transaction, len(fields))
	leaves := make([][32]byte, len(fields))
	for i, field := range fields {
		tag, fee := field[0], field[1]
		txs[i] = &core.Transaction{RawData: &core.TransactionRaw{Data: []byte{tag}, Timestamp: 7},
			Ret: []*core.Transaction_Result{{Fee: int64(fee)}}}
		raw := []byte{0x52, 1, tag, 0x70, 7}
		full := []byte{0x0a, 5, 0x52, 1, tag, 0x70, 7, 0x2a, 2, 0x08, fee}
		got, err := proto.Marshal(txs[i])
		if err != nil || !bytes.Equal(got, full) {
			t.Fatalf("native transaction does not match test wire: %v", err)
		}
		leaves[i] = sha256.Sum256(full)
		t.Logf("synthetic position=%d raw_data=%x ret.fee=%d txid=%x full-leaf=%x",
			i+1, raw, fee, sha256.Sum256(raw), leaves[i])
	}
	root = sha256.Sum256(append(leaves[0][:], leaves[1][:]...))
	if len(txs) == 3 {
		root = sha256.Sum256(append(root[:], leaves[2][:]...))
	}
	parent, err := hex.DecodeString(heads[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	h := &core.BlockHeaderRaw{Number: heads[1].Height, Timestamp: heads[1].TimestampMS, ParentHash: parent,
		TxTrieRoot: root[:], Version: 41, WitnessAddress: append([]byte{0x41}, make([]byte, 20)...)}
	response, id := cliHeader99(t, h)
	ref = cliHeaderRef107{Height: h.Number, TimestampMS: h.Timestamp, ID: hex.EncodeToString(id), Parent: hex.EncodeToString(parent)}
	var doc, later map[string]json.RawMessage
	var rows []map[string]json.RawMessage
	if json.Unmarshal(original, &doc) != nil || json.Unmarshal(doc["later_recording"], &later) != nil ||
		json.Unmarshal(later["reads"], &rows) != nil || len(rows) != 6 {
		t.Fatal("bad base synthetic recording")
	}
	for _, index := range []int{1, 3, 4, 5} {
		rows[index]["response"] = json.RawMessage(response)
	}
	encode := func(v any) []byte {
		t.Helper()
		got, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	later["reads"] = encode(rows)
	doc["later_recording"] = encode(later)
	proof, err = nileobserve.ReplayBridge(bytes.NewReader(doc["earlier_recording"]), bytes.NewReader(doc["later_recording"]), nil)
	if err != nil || bridgeHeaders107(t, proof, 2)[1] != ref {
		t.Fatalf("derived later header did not verify: %v", err)
	}
	doc["verification"] = proof
	window = encode(doc)
	if verified, err := nileobserve.ReplayWindow(bytes.NewReader(window)); err != nil || !bytes.Equal(verified, proof) {
		t.Fatalf("full window did not verify: %v", err)
	}
	wire, err = proto.Marshal(&core.Block{BlockHeader: &core.BlockHeader{RawData: h}, Transactions: txs})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("synthetic after height=%d id=%s parent=%s root=%x", ref.Height, ref.ID, ref.Parent, root)
	return window, wire, ref, root
}

func TestCompareBlockTxIDCounterexampleCLI109(t *testing.T) {
	for _, c := range []struct {
		name   string
		fields [][2]byte
		second int
	}{
		{"different-ret", [][2]byte{{1, 1}, {1, 2}}, 2},
		{"same-wire", [][2]byte{{1, 1}, {2, 3}, {1, 1}}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			window, wire, ref, root := cliTxWindow109(t, c.fields)
			dir := t.TempDir()
			w := filepath.Join(dir, "private-g109-window.json")
			b := filepath.Join(dir, "private-g109-candidate.pb")
			put := func(wdata, bdata []byte) {
				t.Helper()
				if err := os.WriteFile(w, wdata, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(b, bdata, 0600); err != nil {
					t.Fatal(err)
				}
			}
			put(window, wire)
			args := []string{"--replay-window", w, "--compare-block", b}
			code, result := compareHeaderProcess107(t, args...)
			var parsed struct {
				Header   cliHeaderRef107 `json:"header"`
				Root     string          `json:"tx_trie_root"`
				Count    int             `json:"transaction_count"`
				Ready    *bool           `json:"ready"`
				Accepted bool            `json:"historical_structure_match"`
			}
			isVerified := func(out []byte, ref cliHeaderRef107, root [32]byte, count int) bool {
				parsed.Ready = nil
				return json.Unmarshal(out, &parsed) == nil && parsed.Header == ref &&
					parsed.Root == hex.EncodeToString(root[:]) && parsed.Count == count &&
					parsed.Ready != nil && !*parsed.Ready && parsed.Accepted
			}
			if code == 0 {
				if !isVerified(result, ref, root, len(c.fields)) {
					t.Fatalf("old CLI did not verify the coherent fixture: %s", result)
				}
				t.Log("G109_BASELINE_ACCEPTED_CLI")
			}
			if code != 1 {
				t.Fatalf("expected exit 1 for duplicate transaction IDs, got %d", code)
			}
			want := fmt.Sprintf("candidate block has duplicate transaction IDs at positions 1 and %d", c.second)
			requireCLIError82(t, result, want) // one redacted field, no path/ID/result

			// Confirm the same path fails and then succeeds in the same
			// process, with an independently rebuilt, unique candidate.
			var out bytes.Buffer
			if code := runOffline65(t, args, &out); code != 1 {
				t.Fatalf("same-process duplicate exit=%d", code)
			}
			requireCLIError82(t, out.Bytes(), want)
			window, wire, ref, root = cliTxWindow109(t, [][2]byte{{1, 1}, {2, 1}, {3, 1}})
			put(window, wire)
			out.Reset()
			if code := runOffline65(t, args, &out); code != 0 || !isVerified(out.Bytes(), ref, root, 3) {
				t.Fatalf("unique correction exit=%d output=%s", code, out.Bytes())
			}
			t.Log("CLI same-process recovery exit=0, same ret.fee and three distinct raw IDs")
		})
	}
}
