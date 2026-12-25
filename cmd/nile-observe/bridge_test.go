package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func cliHeader99(t *testing.T, h *core.BlockHeaderRaw) ([]byte, []byte) {
	t.Helper()
	wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(wire)
	binary.BigEndian.PutUint64(id[:8], uint64(h.Number))
	raw := map[string]any{
		"parentHash": hex.EncodeToString(h.ParentHash), "txTrieRoot": hex.EncodeToString(h.TxTrieRoot),
		"witness_address": hex.EncodeToString(h.WitnessAddress),
	}
	if h.Number > 0 {
		raw["number"], raw["timestamp"], raw["version"] = h.Number, h.Timestamp, h.Version
	}
	response, err := json.Marshal(map[string]any{"blockID": hex.EncodeToString(id[:]),
		"block_header": map[string]any{"raw_data": raw}})
	if err != nil {
		t.Fatal(err)
	}
	return response, id[:]
}

func cliFixture99(t *testing.T) (string, string, string, string) {
	t.Helper()
	const grid99 = "https://nile.trongrid.io"
	const ex99 = "https://api.nileex.io"
	const at99 = "/walletsolidity/getblockbynum?num="
	decode := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	genesis := &core.BlockHeaderRaw{
		TxTrieRoot:     decode("6556a96828248d6b89cfd0487d4cef82b134b5544dc428c8a218beb2db85ab24"),
		ParentHash:     decode("e58f33f9baf9305dc6f82b9f1934ea8f0ade2defb951258d50167028c780351f"),
		WitnessAddress: []byte("A new system must allow existing systems to be linked together without requiring any central control or coordination"),
	}
	gen, _ := cliHeader99(t, genesis)
	base := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	headers := make([][]byte, 3)
	parent := make([]byte, 32)
	binary.BigEndian.PutUint64(parent[:8], 99)
	for i := range headers {
		h := &core.BlockHeaderRaw{Number: 100 + int64(i), Timestamp: base.Add(time.Duration(i) * 3 * time.Second).UnixMilli(),
			Version: 41, ParentHash: parent, TxTrieRoot: bytes.Repeat([]byte{byte(i + 1)}, 32),
			WitnessAddress: append([]byte{0x41}, make([]byte, 20)...)}
		headers[i], parent = cliHeader99(t, h)
	}
	batch := func(index int, start time.Time) []byte {
		path := fmt.Sprintf("%s%d", at99, 100+index)
		sources := []string{grid99, grid99, ex99, ex99, grid99, ex99}
		paths := []string{"/wallet/getblockbynum?num=0", "/walletsolidity/getnowblock", "/wallet/getblockbynum?num=0", "/walletsolidity/getnowblock", path, path}
		payload := [][]byte{gen, headers[index], gen, headers[index], headers[index], headers[index]}
		rows := make([]map[string]any, 6)
		for i := range rows {
			rows[i] = map[string]any{"origin": sources[i], "request": paths[i],
				"received_at": start.Add(time.Duration(i+1) * time.Millisecond), "response": json.RawMessage(payload[i])}
		}
		b, err := json.Marshal(map[string]any{"format": "nile-headers.v1", "scope": "external_headers_only",
			"started_at": start, "finished_at": start.Add(8 * time.Millisecond), "reads": rows})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	aStart := base.Add(10 * time.Second)
	bStart := aStart.Add(time.Second)
	hStart := bStart.Add(time.Second)
	supp, err := json.Marshal(map[string]any{"format": "nile-height.v1", "scope": "external_headers_only",
		"started_at": hStart, "finished_at": hStart.Add(3 * time.Millisecond),
		"reads": []map[string]any{
			{"origin": grid99, "request": at99 + "101", "received_at": hStart.Add(time.Millisecond), "response": json.RawMessage(headers[1])},
			{"origin": ex99, "request": at99 + "101", "received_at": hStart.Add(2 * time.Millisecond), "response": json.RawMessage(headers[1])},
		}})
	if err != nil {
		t.Fatal(err)
	}
	gapA := batch(0, aStart)
	var obj map[string]any
	if err = json.Unmarshal(gapA, &obj); err != nil {
		t.Fatal(err)
	}
	rows := obj["reads"].([]any)
	rows[3].(map[string]any)["response"] = json.RawMessage(headers[2])
	gapA, err = json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	put := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if e := os.WriteFile(p, b, 0600); e != nil {
			t.Fatal(e)
		}
		return p
	}
	return put("a.json", batch(0, aStart)), put("b.json", batch(2, bStart)), put("h.json", supp), put("gap-a.json", gapA)
}

func TestBridgeCLIUsageAndRecovery99(t *testing.T) {
	a, b, h, gapA := cliFixture99(t)
	valid := []string{"--replay", a, "--next", b, "--bridge", h}
	var out bytes.Buffer
	if code := runOffline65(t, valid, &out); code != 0 {
		t.Fatalf("bridge exit=%d: %s", code, out.String())
	}
	var result struct {
		Schema  string `json:"schema"`
		Mode    string `json:"mode"`
		Scope   string `json:"scope"`
		Ready   bool   `json:"ready"`
		Links   int    `json:"links"`
		Headers []struct {
			Height int64 `json:"height"`
		} `json:"headers"`
	}
	if json.Unmarshal(out.Bytes(), &result) != nil || result.Mode != "replay-bridge" || result.Scope != "external_headers_only" ||
		result.Ready || result.Links != 2 || len(result.Headers) != 3 || result.Headers[0].Height != 100 || result.Headers[2].Height != 102 {
		t.Fatalf("bad synthetic bridge: %s", out.String())
	}
	t.Logf("synthetic CLI two-link result, exit=0, heights=100..102, ready=%t", result.Ready)
	for _, tc := range []struct {
		name string
		args []string
		exit int
	}{
		{"bridge-alone", []string{"--bridge", h}, 2},
		{"wrong-order", []string{"--replay", a, "--bridge", h, "--next", b}, 2},
		{"gap-mixed", []string{"--replay", a, "--next", b, "--bridge", h, "--gap", h}, 2},
		{"live-mixed", []string{"--live", "--replay", a, "--next", b, "--bridge", h}, 2},
		{"repeat-bridge", []string{"--replay", a, "--next", b, "--bridge", h, "--bridge", h}, 2},
		{"flag-as-file", []string{"--replay", a, "--next", b, "--bridge", "--live"}, 2},
		{"missing", []string{"--replay", a, "--next", b, "--bridge"}, 1},
		{"count-before-file-open", []string{"--replay", a, "--next", b, "--bridge", "private/missing1", "private/missing2"}, 1},
		{"missing-file", []string{"--replay", a, "--next", b, "--bridge", "private/missing"}, 1},
		{"too-many-files", append([]string{"--replay", a, "--next", b, "--bridge"}, make([]string, 16)...), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			code := runOffline65(t, tc.args, &output)
			var body map[string]string
			if code != tc.exit || json.Unmarshal(output.Bytes(), &body) != nil || len(body) != 1 ||
				body["error"] == "" || strings.Contains(output.String(), "private/") {
				t.Fatalf("exit=%d output=%s", code, output.String())
			}
			if tc.name == "count-before-file-open" && !strings.Contains(body["error"], "count does not match") {
				t.Fatalf("opened an unneeded supplement: %s", output.String())
			}
			t.Logf("exit=%d error=%s", code, body["error"])
		})
	}
	for _, name := range []string{"write-error", "short-write", "restore"} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			writes := 0
			w := recordWriter64(func(p []byte) (int, error) {
				writes++
				switch name {
				case "write-error":
					return 0, errors.New("write failed")
				case "short-write":
					return len(p) - 1, nil
				}
				return output.Write(p)
			})
			want := 1
			if name == "restore" {
				want = 0
			}
			if code := runOffline65(t, valid, w); code != want || writes != 1 {
				t.Fatalf("exit=%d writes=%d want=%d", code, writes, want)
			}
		})
	}
	out.Reset()
	if code := runOffline65(t, []string{"--replay", a, "--next", b}, &out); code != 0 || !strings.Contains(out.String(), "\"mode\":\"replay-next\"") {
		t.Fatalf("old next failed: exit=%d %s", code, out.String())
	}
	out.Reset()
	if code := runOffline65(t, []string{"--replay", gapA, "--gap", h}, &out); code != 0 || !strings.Contains(out.String(), "\"mode\":\"replay-gap\"") {
		t.Fatalf("old gap failed: exit=%d %s", code, out.String())
	}
}
