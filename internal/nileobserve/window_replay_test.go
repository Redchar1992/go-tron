package nileobserve

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func windowFixture105(t *testing.T, links int) ([]byte, []byte, [6]*core.BlockHeaderRaw) {
	t.Helper()
	a, b, h, supplements := bridgeFixture99(t)
	switch links {
	case 1:
		b, supplements = sixReads74(t, h[1], h[3], observed.Add(time.Second)), nil
	case 2:
		b, supplements = sixReads74(t, h[2], h[4], observed.Add(time.Second)), supplements[:1]
	case 4:
	default:
		t.Fatal("unsupported synthetic link count")
	}
	x := newWindowExchange103(t, a, b, supplements)
	window, err := recordWindow(t.Context(), x, x.now)
	if err != nil {
		t.Fatal(err)
	}
	x.closed(12 + 2*len(supplements))
	expected, err := runBridge99(a, b, supplements)
	if err != nil {
		t.Fatal(err)
	}
	return window, expected, h
}

func TestReplayWindowRecordedFixtures105(t *testing.T) {
	for _, c := range []struct {
		name  string
		links int
	}{
		{"adjacent-no-supplements", 1}, {"one-supplement", 2}, {"three-supplements", 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			window, expected, h := windowFixture105(t, c.links)
			before := bytes.Clone(window)
			got, err := ReplayWindow(bytes.NewReader(window))
			if err != nil || !bytes.Equal(got, expected) || !bytes.Equal(window, before) {
				t.Fatalf("result did not match the old replay or input changed: %v", err)
			}
			result := assertBridge99(t, got, h[:c.links+1])
			t.Logf("synthetic %d -> %d links=%d supplements=%d scope=%s ready=%t",
				result.Headers[0].Height, result.Headers[c.links].Height, result.Links,
				len(result.Supplements), result.Scope, result.Ready)
		})
	}
}

func editWindow105(t *testing.T, raw []byte, edit func(map[string]any)) []byte {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	// Reformat and reorder all objects as JSON, without a float64 round trip.
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func windowMap105(m map[string]any, path ...any) map[string]any {
	var value any = m
	for _, key := range path {
		switch k := key.(type) {
		case string:
			value = value.(map[string]any)[k]
		case int:
			value = value.([]any)[k]
		}
	}
	return value.(map[string]any)
}

func TestReplayWindowSemanticProof105(t *testing.T) {
	window, expected, _ := windowFixture105(t, 2)
	formatted := editWindow105(t, window, func(m map[string]any) {
		batch := windowMap105(m, "verification", "earlier_batch")
		start, err := time.Parse(time.RFC3339Nano, batch["started_at"].(string))
		if err != nil {
			t.Fatal(err)
		}
		batch["started_at"] = start.In(time.FixedZone("equivalent offset", -7*3600)).Format(time.RFC3339Nano)
		// The protobuf default fields may either be omitted or explicitly zero.
		raw := windowMap105(m, "earlier_recording", "reads", 0, "response", "block_header", "raw_data")
		for _, key := range []string{"number", "timestamp", "witness_id", "version"} {
			raw[key] = 0
		}
		raw["accountStateRoot"] = ""
	})
	if bytes.Equal(window, formatted) {
		t.Fatal("semantic control did not change JSON")
	}
	if got, err := ReplayWindow(bytes.NewReader(formatted)); err != nil || !bytes.Equal(got, expected) {
		t.Fatalf("reformatted claim or valid default fields changed replay: %v", err)
	}
}

func TestReplayWindowRejectsAndRestores105(t *testing.T) {
	valid, expected, h := windowFixture105(t, 4)
	edit := func(edit func(map[string]any)) []byte { return editWindow105(t, valid, edit) }
	set := func(value any, path ...any) []byte {
		return edit(func(m map[string]any) { windowMap105(m, path[:len(path)-1]...)[path[len(path)-1].(string)] = value })
	}
	remove := func(path ...any) []byte {
		return edit(func(m map[string]any) { delete(windowMap105(m, path[:len(path)-1]...), path[len(path)-1].(string)) })
	}
	replace := func(old, next string) []byte {
		t.Helper()
		if !bytes.Contains(valid, []byte(old)) {
			t.Fatalf("invalid duplicate/trailing-data fixture for %q", old)
		}
		return bytes.Replace(valid, []byte(old), []byte(next), 1)
	}
	standalone := func(first, second *core.BlockHeaderRaw) json.RawMessage {
		t.Helper()
		m := jsonObject65(t, sixReads74(t, first, second, observed.Add(time.Second)))
		delete(m, "comparison") // Only the canonical recorder's fields.
		b := marshal58(t, m)
		if _, err := Replay(bytes.NewReader(b)); err != nil {
			t.Fatalf("constructed batch must independently replay: %v", err)
		}
		return b
	}
	const secret = "private-g105.invalid/path"
	for _, c := range []struct {
		name string
		want string
		bad  func() []byte
	}{
		{"empty", "expected JSON object", func() []byte { return nil }},
		{"trailing-document", "trailing JSON data", func() []byte { return append(bytes.Clone(valid), []byte("{}")...) }},
		{"trailing-garbage", "trailing JSON data", func() []byte { return append(bytes.Clone(valid), 'x') }},
		{"duplicate-envelope", "duplicate object field", func() []byte { return replace(`"ready":false`, `"ready":false,"re\u0061dy":false`) }},
		{"unknown-envelope", "unexpected or missing object field", func() []byte { return set(secret, "path") }},
		{"missing-envelope", "unexpected or missing object field", func() []byte { return remove("ready") }},
		{"wrong-schema", "invalid window schema", func() []byte { return set("gotron.nile.recorded_window.v2", "schema") }},
		{"wrong-mode", "invalid window mode", func() []byte { return set("live", "mode") }},
		{"wrong-network", "invalid window network", func() []byte { return set("mainnet", "network") }},
		{"wrong-scope", "invalid window scope", func() []byte { return set("local", "scope") }},
		{"ready-true", "window requires ready=false", func() []byte { return set(true, "ready") }},
		{"ready-null", "missing or null ready", func() []byte { return set(nil, "ready") }},
		{"ready-string", "window requires ready=false", func() []byte { return set("false", "ready") }},
		{"external-record-reference", "expected JSON object", func() []byte { return set(secret, "earlier_recording") }},
		{"unknown-record-field", "unexpected or missing object field", func() []byte { return set(secret, "earlier_recording", "path") }},
		{"missing-read-request", "unexpected or missing object field", func() []byte { return remove("later_recording", "reads", 1, "request") }},
		{"duplicate-response", "duplicate object field", func() []byte { return replace(`"blockID":`, `"blockID":"ignored","blockID":`) }},
		{"unknown-response", "unexpected or missing object field", func() []byte { return set(secret, "earlier_recording", "reads", 0, "response", "data") }},
		{"unknown-header-wrapper", "unexpected or missing object field", func() []byte {
			return set(secret, "earlier_recording", "reads", 0, "response", "block_header", "witness_signature")
		}},
		{"null-optional-raw-field", "missing or invalid witness_id", func() []byte {
			return set(nil, "earlier_recording", "reads", 0, "response", "block_header", "raw_data", "witness_id")
		}},
		{"unknown-raw-field", "unsupported raw header field", func() []byte {
			return set(secret, "earlier_recording", "reads", 0, "response", "block_header", "raw_data", "extra")
		}},
		{"wrong-origin", "captured source or request does not match", func() []byte { return set("https://"+secret, "later_recording", "reads", 0, "origin") }},
		{"wrong-request", "captured source or request does not match", func() []byte { return set("/"+secret, "earlier_recording", "reads", 3, "request") }},
		{"receipt-before-start", "invalid captured read time/order", func() []byte { return set(observed.Add(-time.Second), "earlier_recording", "reads", 0, "received_at") }},
		{"batches-overlap", "later recording must start after", func() []byte {
			return edit(func(m map[string]any) {
				windowMap105(m, "later_recording")["started_at"] = windowMap105(m, "earlier_recording")["finished_at"]
			})
		}},
		{"individually-valid-cross-source-conflict", "same-height header conflict", func() []byte {
			fork := proto.CloneOf(h[2])
			fork.TxTrieRoot[0] ^= 1
			return set(standalone(fork, h[5]), "later_recording")
		}},
		{"unchanged-common", "between one and four links", func() []byte { return set(standalone(h[0], h[2]), "later_recording") }},
		{"over-four-links", "between one and four links", func() []byte { return set(standalone(h[5], h[5]), "later_recording") }},
		{"supplements-null", "missing or null supplements", func() []byte { return set(nil, "supplements") }},
		{"supplement-null", "expected JSON object", func() []byte {
			return edit(func(m map[string]any) { m["supplements"].([]any)[0] = nil })
		}},
		{"missing-supplement", "supplement count", func() []byte {
			return edit(func(m map[string]any) { m["supplements"] = m["supplements"].([]any)[:2] })
		}},
		{"reordered-supplements", "invalid or duplicate source/request", func() []byte {
			return edit(func(m map[string]any) { s := m["supplements"].([]any); s[0], s[1] = s[1], s[0] })
		}},
		{"duplicate-supplement", "supplement must start after", func() []byte {
			return edit(func(m map[string]any) { s := m["supplements"].([]any); s[1] = s[0] })
		}},
		{"reversed-supplement-sources", "invalid supplement source order", func() []byte {
			return edit(func(m map[string]any) {
				first := windowMap105(m, "supplements", 0, "reads", 0)
				second := windowMap105(m, "supplements", 0, "reads", 1)
				first["origin"], second["origin"] = second["origin"], first["origin"]
			})
		}},
		{"self-consistent-broken-parent", "direct parent does not match", func() []byte {
			fork := proto.CloneOf(h[1])
			fork.ParentHash[31] ^= 1
			response := json.RawMessage(encodedHeader(t, fork))
			return edit(func(m map[string]any) {
				for i := range 2 {
					windowMap105(m, "supplements", 0, "reads", i)["response"] = response
				}
			})
		}},
		{"claim-only-verified-flag", "verification does not match", func() []byte { return set(false, "verification", "historical_links_verified") }},
		{"claim-only-parent", "verification does not match", func() []byte { return set(strings.Repeat("0", 64), "verification", "headers", 1, "parent") }},
		{"claim-integer-type", "verification does not match", func() []byte { return set(json.Number("4.0"), "verification", "links") }},
		{"claim-null", "verification does not match", func() []byte { return set(nil, "verification", "sources", 0, "height_delta") }},
		{"claim-missing-false-field", "verification does not match", func() []byte { return remove("verification", "ready") }},
		{"claim-unknown-nested-field", "verification does not match", func() []byte { return set(secret, "verification", "headers", 1, "unknown") }},
		{"claim-duplicate-nested-field", "verification does not match", func() []byte { return replace(`"height":100,`, `"height":100,"he\u0069ght":100,`) }},
		{"only-original-window-changed", "verification does not match", func() []byte {
			return edit(func(m map[string]any) {
				capture := windowMap105(m, "earlier_recording")
				finish, err := time.Parse(time.RFC3339Nano, capture["finished_at"].(string))
				if err != nil {
					t.Fatal(err)
				}
				capture["finished_at"] = finish.Add(time.Nanosecond)
				if _, err := Replay(bytes.NewReader(marshal58(t, capture))); err != nil {
					t.Fatalf("change must still be valid as a stand-alone recording: %v", err)
				}
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ReplayWindow(bytes.NewReader(c.bad()))
			if got != nil || err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), secret) {
				t.Fatalf("expected no result and a redacted %q, bytes=%d err=%v", c.want, len(got), err)
			}
			got, restore := ReplayWindow(bytes.NewReader(valid))
			if restore != nil || !bytes.Equal(got, expected) {
				t.Fatalf("same-process recovery failed: %v", restore)
			}
			t.Logf("rejected without result: %v; original window recovered", err)
		})
	}
}

type failedWindowReader105 struct{}

func (failedWindowReader105) Read([]byte) (int, error) {
	return 0, errors.New("private-g105 body read diagnostic")
}

func TestReplayWindowBoundedReader105(t *testing.T) {
	window, expected, _ := windowFixture105(t, 1)
	t.Run("exact-4MiB", func(t *testing.T) {
		pad := strings.NewReader(strings.Repeat(" ", maxWindowRecording-len(window)))
		if got, err := ReplayWindow(io.MultiReader(bytes.NewReader(window), pad)); err != nil || !bytes.Equal(got, expected) {
			t.Fatalf("exact input limit should allow valid trailing whitespace: %v", err)
		}
	})
	t.Run("4MiB-plus-one", func(t *testing.T) {
		pad := strings.NewReader(strings.Repeat(" ", maxWindowRecording-len(window)+1))
		if got, err := ReplayWindow(io.MultiReader(bytes.NewReader(window), pad)); got != nil || err == nil || err.Error() != "input exceeds size limit" {
			t.Fatalf("expected oversize failure: bytes=%d err=%v", len(got), err)
		}
	})
	t.Run("sanitized-read-failure", func(t *testing.T) {
		if got, err := ReplayWindow(failedWindowReader105{}); got != nil || err == nil || err.Error() != "input read failed" {
			t.Fatalf("expected read failure with no response: bytes=%d err=%v", len(got), err)
		}
	})
}
