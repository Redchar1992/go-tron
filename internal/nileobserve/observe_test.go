package nileobserve

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var observed = time.Date(2026, 12, 23, 7, 40, 21, 214021809, time.UTC)

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func encodedHeader(t *testing.T, h *core.BlockHeaderRaw) []byte {
	t.Helper()
	id, err := block.IDFromHeaderRaw(h)
	if err != nil {
		t.Fatal(err)
	}
	raw := map[string]any{
		"txTrieRoot": hex.EncodeToString(h.TxTrieRoot), "parentHash": hex.EncodeToString(h.ParentHash),
		"witness_address": hex.EncodeToString(h.WitnessAddress),
	}
	if h.Number > 0 {
		raw["number"], raw["timestamp"], raw["version"] = h.Number, h.Timestamp, h.Version
	}
	b, err := json.Marshal(map[string]any{"blockID": hex.EncodeToString(id), "block_header": map[string]any{"raw_data": raw}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func genesisHeader() *core.BlockHeaderRaw {
	return &core.BlockHeaderRaw{
		TxTrieRoot:     unhex("6556a96828248d6b89cfd0487d4cef82b134b5544dc428c8a218beb2db85ab24"),
		ParentHash:     unhex("e58f33f9baf9305dc6f82b9f1934ea8f0ade2defb951258d50167028c780351f"),
		WitnessAddress: []byte("A new system must allow existing systems to be linked together without requiring any central control or coordination"),
	}
}

func testHeader(n int64, offset time.Duration, tag byte) *core.BlockHeaderRaw {
	return &core.BlockHeaderRaw{
		Number: n, Timestamp: observed.Add(offset).UnixMilli(), Version: 41,
		TxTrieRoot: bytes.Repeat([]byte{tag}, 32), WitnessAddress: append([]byte{0x41}, make([]byte, 20)...),
		ParentHash: unhex(fmt.Sprintf("%016x%s", n-1, strings.Repeat("01", 24))),
	}
}

func responses(t *testing.T) [][]byte {
	t.Helper()
	g := encodedHeader(t, genesisHeader())
	lo := encodedHeader(t, testHeader(100, -20*time.Second, 1))
	hi := encodedHeader(t, testHeader(102, -14*time.Second, 2))
	return [][]byte{g, lo, g, hi, lo, lo}
}

var urls = [...]string{grid + genesisPath, grid + solidPath, ex + genesisPath, ex + solidPath,
	grid + atPath + "100", ex + atPath + "100"}

type roundTrip func(*http.Request) (*http.Response, error)

func (rt roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func fake(t *testing.T, body [][]byte, status, faultAt int, fault error) (http.RoundTripper, *int) {
	t.Helper()
	n := 0
	return roundTrip(func(r *http.Request) (*http.Response, error) {
		i := n
		n++
		if i >= len(urls) {
			t.Fatalf("unexpected HTTP request %d", i)
		}
		if r.Method != http.MethodGet || r.URL.String() != urls[i] || r.URL.User != nil ||
			r.Body != nil || len(r.Header) != 1 || r.Header.Get("Accept") != "application/json" {
			t.Fatalf("request %d did not match fixed read-only contract", i)
		}
		if d, ok := r.Context().Deadline(); !ok || time.Until(d) > 6*time.Second {
			t.Fatal("request lacks 6s timeout")
		}
		if i == faultAt && fault != nil {
			return nil, fault
		}
		s := http.StatusOK
		if i == faultAt {
			s = status
		}
		return &http.Response{StatusCode: s, Body: io.NopCloser(bytes.NewReader(body[i])),
			Header: http.Header{"Location": []string{"http://untrusted.invalid/"}}}, nil
	}), &n
}

func TestLiveTransportAndRestore(t *testing.T) {
	for _, c := range []struct {
		name, errorText        string
		faultAt, status, calls int
		err                    error
	}{
		{"valid", "", -1, 200, 6, nil},
		{"redirect", "unexpected HTTP status 302", 0, 302, 1, nil},
		{"status", "unexpected HTTP status 429", 2, 429, 3, nil},
		{"timeout", "HTTP request timed out", 4, 200, 5, context.DeadlineExceeded},
		{"sanitized", "HTTP request failed", 1, 200, 2, errors.New("upstream private details")},
		{"restored", "", -1, 200, 6, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rt, calls := fake(t, responses(t), c.status, c.faultAt, c.err)
			r, err := live(context.Background(), rt, func() time.Time { return observed })
			if *calls != c.calls {
				t.Fatalf("calls=%d want %d", *calls, c.calls)
			}
			if c.errorText != "" {
				if r != nil || err == nil || !strings.HasSuffix(err.Error(), c.errorText) {
					t.Fatalf("observation=%v error=%v", r, err)
				}
				return
			}
			if err != nil || r == nil || r.Mode != "live" || r.Ready ||
				r.ComparedHeight != 100 || r.Reference[1].Solid.Height != 102 ||
				r.ObservedAt != "2026-12-23T07:40:21.214021+00:00" {
				t.Fatalf("observation=%v error=%v", r, err)
			}
		})
	}
}

func TestLiveRejectsUnusableHeaders(t *testing.T) {
	for _, c := range []struct {
		name, want string
		edit       func([][]byte)
	}{
		{"wrong-height", "wrong response height", func(r [][]byte) {
			r[5] = encodedHeader(t, testHeader(101, -17*time.Second, 3))
		}},
		{"genesis", "not Nile block zero", func(r [][]byte) {
			h := genesisHeader()
			h.TxTrieRoot[0] ^= 1
			r[2] = encodedHeader(t, h)
		}},
		{"bad-declared-hash", "declared blockID", func(r [][]byte) {
			r[1] = bytes.Replace(r[1], []byte("1798011601214"), []byte("1798011601215"), 1)
		}},
		{"same-point-disagreement", "sources disagree", func(r [][]byte) {
			r[5] = encodedHeader(t, testHeader(100, -20*time.Second, 9))
		}},
		{"own-declaration-disagreement", "disagrees with its solid header", func(r [][]byte) {
			r[4] = encodedHeader(t, testHeader(100, -20*time.Second, 9))
		}},
		{"adjacent-not-parent", "inconsistent time or direct parent", func(r [][]byte) {
			r[3] = encodedHeader(t, testHeader(101, -17*time.Second, 2))
		}},
		{"stale", "header is stale", func(r [][]byte) {
			r[1] = encodedHeader(t, testHeader(100, -maxAge-time.Second, 1))
			r[4], r[5] = r[1], r[1]
		}},
		{"future", "header is in the future", func(r [][]byte) {
			r[3] = encodedHeader(t, testHeader(102, time.Second, 2))
		}},
		{"response-limit", "input exceeds size limit", func(r [][]byte) {
			r[0] = make([]byte, maxResponse+1)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := responses(t)
			c.edit(b)
			rt, _ := fake(t, b, 200, -1, nil)
			r, err := live(context.Background(), rt, func() time.Time { return observed })
			if r != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("observation=%v error=%v", r, err)
			}
		})
	}
}

func TestReplayRejectsAmbiguousInput(t *testing.T) {
	for _, c := range []struct {
		name, input, message string
	}{
		{"duplicate", "{\"reads\":[],\"reads\":[]}", "duplicate object field"},
		{"extra-json", "{}{}", "trailing JSON data"},
		{"oversize", strings.Repeat(" ", maxRecording+1), "input exceeds size limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := Replay(strings.NewReader(c.input))
			if r != nil || err == nil || err.Error() != c.message {
				t.Fatalf("observation=%v error=%v", r, err)
			}
		})
	}
}

func TestGenesisDefaultFieldsAndDirectChild(t *testing.T) {
	g := encodedHeader(t, genesisHeader())
	got, err := parseHeader(g)
	if err != nil || got.ID != config.NileGenesisID || got.Height != 0 || got.TimestampMS != 0 {
		t.Fatalf("genesis=%+v error=%v", got, err)
	}
	b := responses(t)
	h := testHeader(101, -17*time.Second, 2)
	lo, err := parseHeader(b[1])
	if err != nil {
		t.Fatal(err)
	}
	h.ParentHash = unhex(lo.ID)
	b[3] = encodedHeader(t, h)
	rt, _ := fake(t, b, 200, -1, nil)
	r, err := live(context.Background(), rt, func() time.Time { return observed })
	if err != nil || r.ComparedHeight != 100 {
		t.Fatalf("observation=%v error=%v", r, err)
	}
}
