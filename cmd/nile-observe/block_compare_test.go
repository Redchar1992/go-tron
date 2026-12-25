package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/nileobserve"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func TestCompareBlockCLIUsage108(t *testing.T) {
	const w, b = "private-g108-missing-window", "private-g108-missing-block"
	for _, c := range []struct {
		name string
		args []string
	}{
		{"no-window", []string{"--compare-block", b}},
		{"no-candidate", []string{"--replay-window", w, "--compare-block"}},
		{"empty-candidate", []string{"--replay-window", w, "--compare-block", ""}},
		{"flag-as-candidate", []string{"--replay-window", w, "--compare-block", "--live"}},
		{"wrong-order", []string{"--compare-block", b, "--replay-window", w}},
		{"duplicate-block", []string{"--replay-window", w, "--compare-block", b, "--compare-block", b}},
		{"also-compare-header", []string{"--replay-window", w, "--compare-block", b, "--compare-header", b}},
		{"compare-header-then-block", []string{"--replay-window", w, "--compare-header", b, "--compare-block", b}},
		{"extra-file", []string{"--replay-window", w, "--compare-block", b, b}},
		{"mixed-live", []string{"--live", "--replay-window", w, "--compare-block", b}},
		{"mixed-replay", []string{"--replay", w, "--compare-block", b}},
		{"mixed-next", []string{"--replay-window", w, "--next", w, "--compare-block", b}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			code := runOffline65(t, c.args, &out)
			msg := requireCLIError82(t, out.Bytes(), "")
			if code != 2 || !strings.Contains(msg, "--compare-block <block-file>") || strings.Contains(msg, "private-g108") {
				t.Fatalf("invalid combination should stop before file access: exit=%d msg=%q", code, msg)
			}
			t.Log("exit=2, usage only")
		})
	}
}

// A local, unsigned empty block and two synthetic captures. The genesis
// replies are the same static fixtures used by the other CLI replay tests.
func cliEmptyBlock108(t *testing.T) (window, proof, blockWire []byte, before cliHeaderRef107) {
	t.Helper()
	a, b, _, _ := cliFixture99(t)
	pathList := []string{a, b}
	var recordings [2][]byte
	parent := make([]byte, 32)
	binary.BigEndian.PutUint64(parent, 99)
	for i, path := range pathList {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture map[string]any
		dec := json.NewDecoder(file)
		dec.UseNumber()
		err = dec.Decode(&fixture)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		start, err := time.Parse(time.RFC3339Nano, fixture["started_at"].(string))
		if err != nil {
			t.Fatal(err)
		}
		raw := &core.BlockHeaderRaw{Number: 100 + int64(i), Timestamp: start.Add(-time.Second).UnixMilli(),
			Version: 41, ParentHash: parent, TxTrieRoot: make([]byte, 32),
			WitnessAddress: append([]byte{0x41}, make([]byte, 20)...)}
		response, id := cliHeader99(t, raw)
		if i == 0 {
			before = cliHeaderRef107{Height: raw.Number, ID: hex.EncodeToString(id), TimestampMS: raw.Timestamp,
				Parent: hex.EncodeToString(parent)}
			blockWire, err = proto.Marshal(&core.Block{BlockHeader: &core.BlockHeader{RawData: raw}})
			if err != nil {
				t.Fatal(err)
			}
		}
		parent = id
		rows := fixture["reads"].([]any)
		for _, j := range []int{1, 3, 4, 5} {
			row := rows[j].(map[string]any)
			row["response"] = json.RawMessage(response)
			if j >= 4 {
				row["request"] = fmt.Sprintf("/walletsolidity/getblockbynum?num=%d", raw.Number)
			}
		}
		recordings[i], err = json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
	}
	proof, err := nileobserve.ReplayBridge(bytes.NewReader(recordings[0]), bytes.NewReader(recordings[1]), nil)
	if err != nil {
		t.Fatal(err)
	}
	window, err = json.Marshal(map[string]any{
		"schema": "gotron.nile.recorded_window.v1", "mode": "record-window", "network": "nile",
		"scope": "external_headers_only", "ready": false,
		"earlier_recording": json.RawMessage(recordings[0]), "later_recording": json.RawMessage(recordings[1]),
		"supplements": []json.RawMessage{}, "verification": json.RawMessage(proof),
	})
	if err != nil {
		t.Fatal(err)
	}
	return window, proof, blockWire, before
}

func checkCLIEmptyBlock108(t *testing.T, out []byte, header cliHeaderRef107) {
	t.Helper()
	var got struct {
		Schema     string          `json:"schema"`
		Mode       string          `json:"mode"`
		Scope      string          `json:"scope"`
		Network    string          `json:"network"`
		Ready      *bool           `json:"ready"`
		Point      string          `json:"common_point"`
		Header     cliHeaderRef107 `json:"header"`
		Count      *int            `json:"transaction_count"`
		TxTrieRoot string          `json:"tx_trie_root"`
		Match      bool            `json:"historical_structure_match"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(out, &got) != nil || json.Unmarshal(out, &fields) != nil || len(fields) != 10 ||
		got.Schema != "gotron.nile.window_block_comparison.v1" || got.Mode != "compare-window-block" ||
		got.Scope != "external_headers_only" || got.Network != "nile" || got.Ready == nil || *got.Ready ||
		got.Point != "before" || got.Header != header || got.Count == nil || *got.Count != 0 ||
		got.TxTrieRoot != strings.Repeat("0", 64) || !got.Match || out[len(out)-1] != '\n' {
		t.Fatalf("unexpected synthetic CLI response: %s", out)
	}
	t.Logf("synthetic empty comparison: %s", out)
}

func TestCompareBlockCLIOutputAndRecovery108(t *testing.T) {
	window, proof, wire, ref := cliEmptyBlock108(t)
	dir := t.TempDir()
	w, b := filepath.Join(dir, "synthetic-window.json"), filepath.Join(dir, "synthetic-block.pb")
	put := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--replay-window", w, "--compare-block", b}
	for _, c := range []struct {
		name string
		want string
	}{
		{"missing-candidate", "candidate block: input read failed"},
		{"non-regular", "candidate block: input read failed"},
		{"bad-window", "window recording: expected JSON object"},
		{"truncated-candidate", "invalid canonical core.Block"},
		{"write-error", ""},
		{"short-write", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			put(w, window)
			put(b, wire)
			args := append([]string(nil), args...)
			switch c.name {
			case "missing-candidate":
				args[3] = filepath.Join(dir, "private-g108-unreadable")
			case "non-regular":
				args[3] = dir
			case "bad-window":
				put(w, []byte("private-g108-invalid-window"))
				args[3] = filepath.Join(dir, "private-g108-unreadable")
			case "truncated-candidate":
				put(b, wire[:len(wire)-1])
			}
			var out bytes.Buffer
			writes := 0
			writer := recordWriter64(func(data []byte) (int, error) {
				writes++
				switch c.name {
				case "write-error":
					return 0, io.ErrClosedPipe
				case "short-write":
					return out.Write(data[:len(data)/2])
				default:
					return out.Write(data)
				}
			})
			if code := runOffline65(t, args, writer); code != 1 || writes != 1 {
				t.Fatalf("expected failure and one output attempt, exit=%d writes=%d", code, writes)
			}
			if c.want != "" {
				if msg := requireCLIError82(t, out.Bytes(), c.want); strings.Contains(msg, "private-g108") {
					t.Fatal("private input escaped in error")
				}
			} else if json.Valid(out.Bytes()) {
				t.Fatal("write failure unexpectedly yielded a complete document")
			}
			put(w, window)
			put(b, wire)
			out.Reset()
			if code := runOffline65(t, []string{"--replay-window", w, "--compare-block", b}, &out); code != 0 {
				t.Fatalf("same-process recovery exit=%d %s", code, out.Bytes())
			}
			checkCLIEmptyBlock108(t, out.Bytes(), ref)
			out.Reset()
			if code := runOffline65(t, []string{"--replay-window", w}, &out); code != 0 || !bytes.Equal(out.Bytes(), proof) {
				t.Fatalf("old synthetic replay diverged: exit=%d", code)
			}
			t.Log("failure exit=1; corrected block and old replay exit=0")
		})
	}
}

var emptyBodies108 = flag.String("g108-r04-bodies", "", "pipe-separated pinned R04 negative empty bodies")

func TestCompareBlockPinnedCLI108(t *testing.T) {
	supplied := false
	flag.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "g108-r04-bodies" })
	if !supplied {
		t.Skip("R04 negative archive acceptance requires -g108-r04-bodies and -g107-r03-inputs")
	}
	files := strings.Split(*emptyBodies108, "|")
	r03 := strings.Split(*headerInputs107, "|")
	if len(files) != 2 || len(r03) != 6 {
		t.Fatal("supply both negative bodies and the pinned R03 inputs")
	}
	proof := readHeaderInput107(t, r03[1], "563452d09d5617d8174ea3d825774127acc61d543dc487040cdfc83633372f76", 1787)
	refs := bridgeHeaders107(t, proof, 2)
	for i, c := range []struct {
		height int64
		point  string
		body   string
		header string
		root   string
	}{
		{73859599, "before", "94f77f64f8a01d65e2a09459153981d8c0b7fdc118402f3656df7e600a03622f",
			"45a87ab34ac5aa8f18069ea0bd46fe21ab064a553de832f44402402a432fa8c3",
			"d55b1ed4661e86e2b1cda49cbcee530940f3668c85e1eaea02ebc4737ea234f3"},
		{73859600, "after", "7c641be819258f0611150d3666a7037f353e2c8ffa40013d42958283039f56d6",
			"2107226a54a9342bcafc273f8ca2775baf301f7756ef257ec70d29df2ac709d5",
			"2ce9cafee9712de722e572f6d4d155858bc8598356d260f129c4c73da6cf5e18"},
	} {
		t.Run(fmt.Sprint(c.height), func(t *testing.T) {
			wire := readHeaderInput107(t, files[i], c.body, 109)
			rawWire := readHeaderInput107(t, r03[2+i], c.header, 105)
			var b core.Block
			if proto.Unmarshal(wire, &b) != nil || len(b.Transactions) != 0 || len(b.GetBlockHeader().GetWitnessSignature()) != 0 {
				t.Fatal("pinned vector must be a locally wrapped unsigned negative empty body")
			}
			raw := b.GetBlockHeader().GetRawData()
			encoded, err := proto.Marshal(raw)
			if err != nil || !bytes.Equal(encoded, rawWire) || raw.GetNumber() != c.height ||
				hex.EncodeToString(raw.GetTxTrieRoot()) != c.root || bytes.Equal(raw.GetTxTrieRoot(), make([]byte, 32)) {
				t.Fatal("pinned empty body did not preserve the same nonzero-root header")
			}
			status, out := compareHeaderProcess107(t, "--replay-window", r03[0], "--compare-header", r03[2+i])
			if status != 0 {
				t.Fatalf("the original header alone must match: exit=%d", status)
			}
			checkCLIHeader107(t, out, c.point, refs[i])
			status, out = compareHeaderProcess107(t, "--replay-window", r03[0], "--compare-block", files[i])
			if status != 1 {
				t.Fatalf("the corresponding empty body must be refused: exit=%d", status)
			}
			requireCLIError82(t, out, "candidate block transaction root does not match the recorded header")
			t.Logf("offline negative only: height=%d id=%s header root=%s, empty root=%064x",
				c.height, refs[i].ID, c.root, 0)
		})
	}
}
