package nileobserve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var useGapArchives81 = flag.Bool("g81-archives", false, "verify G81's pinned local archive inputs")

type gapPlan81 struct {
	captureWindow
	Reads []struct {
		gapReceipt
		Response json.RawMessage `json:"response"`
	} `json:"reads"`
}

func planFromSupplement81(t *testing.T, data []byte) gapPlan81 {
	t.Helper()
	var plan gapPlan81
	if err := json.Unmarshal(data, &plan); err != nil || len(plan.Reads) != 2 {
		t.Fatalf("invalid test plan: %v", err)
	}
	return plan
}

type trackedGapBody81 struct {
	io.Reader
	eof    bool
	closed int
}

func (b *trackedGapBody81) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.eof = err == io.EOF
	return n, err
}

func (b *trackedGapBody81) Close() error {
	b.closed++
	return nil
}

type gapExchange81 struct {
	t       *testing.T
	plan    gapPlan81
	times   [4]time.Time
	calls   []string
	bodies  []*trackedGapBody81
	ticks   int
	mutate  func(int, *http.Request, *http.Response, *trackedGapBody81) error
	onClock func(int)
}

func newGapExchange81(t *testing.T, plan gapPlan81) *gapExchange81 {
	t.Helper()
	return &gapExchange81{
		t: t, plan: plan,
		times: [4]time.Time{plan.StartedAt, plan.Reads[0].ReceivedAt, plan.Reads[1].ReceivedAt, plan.FinishedAt},
	}
}

func (x *gapExchange81) RoundTrip(req *http.Request) (*http.Response, error) {
	i := len(x.calls)
	x.calls = append(x.calls, req.URL.String())
	if i >= len(x.plan.Reads) || x.ticks != i+1 {
		x.t.Fatalf("unexpected request %d at clock tick %d", i+1, x.ticks)
	}
	want := x.plan.Reads[i]
	if req.Method != http.MethodGet || req.URL.String() != want.Origin+want.Request ||
		req.URL.User != nil || req.Body != nil || len(req.Header) != 1 || req.Header.Get("Accept") != "application/json" {
		x.t.Fatalf("wrong fixed request %d", i+1)
	}
	if d, ok := req.Context().Deadline(); !ok || time.Until(d) > 6*time.Second || req.Context().Err() != nil {
		x.t.Fatal("request was not live and bounded by deadline")
	}
	for _, b := range x.bodies {
		if b.closed != 1 {
			x.t.Fatal("next source started before closing the previous body")
		}
	}
	x.t.Logf("request %d %s %s", i+1, req.Method, req.URL)
	body := &trackedGapBody81{Reader: bytes.NewReader(want.Response)}
	x.bodies = append(x.bodies, body)
	res := &http.Response{StatusCode: 200, Body: body, Request: req}
	if x.mutate != nil {
		return res, x.mutate(i, req, res, body)
	}
	return res, nil
}

func (x *gapExchange81) now() time.Time {
	i := x.ticks
	x.ticks++
	if i >= len(x.times) {
		x.t.Fatal("unexpected clock sample")
	}
	if i > 0 {
		latest := min(i, 2)
		if len(x.bodies) != latest || !x.bodies[latest-1].eof {
			x.t.Fatalf("clock tick %d before complete response", i)
		}
	}
	if x.onClock != nil {
		x.onClock(i)
	}
	return x.times[i]
}

func (x *gapExchange81) checkClosed(want int) {
	x.t.Helper()
	if len(x.calls) != want || len(x.bodies) != want {
		x.t.Fatalf("requests=%d bodies=%d want %d", len(x.calls), len(x.bodies), want)
	}
	for _, b := range x.bodies {
		if b.closed != 1 {
			x.t.Fatal("response body not closed exactly once")
		}
	}
}

func checkedGapRecording81(t *testing.T, original []byte, x *gapExchange81) ([]byte, *HistoricalGap) {
	t.Helper()
	before := sha256.Sum256(original)
	got, err := recordHistoricalGap(t.Context(), original, x, x.now)
	if err != nil || len(got) == 0 || len(got) > maxRecording || got[len(got)-1] != '\n' || x.ticks != 4 {
		t.Fatalf("bad generated supplement: bytes=%d calls=%d ticks=%d err=%v", len(got), len(x.calls), x.ticks, err)
	}
	x.checkClosed(2)
	out := planFromSupplement81(t, got)
	top := jsonObject65(t, got)
	if len(top) != 5 || string(top["format"]) != "\"nile-height.v1\"" ||
		string(top["scope"]) != "\"external_headers_only\"" ||
		!out.StartedAt.Equal(x.times[0]) || !out.FinishedAt.Equal(x.times[3]) {
		t.Fatal("changed supplement envelope")
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(top["reads"], &rows); err != nil || len(rows) != 2 {
		t.Fatal("invalid generated read rows", err)
	}
	for i, row := range out.Reads {
		if len(rows[i]) != 4 || row.Origin != x.plan.Reads[i].Origin ||
			row.Request != x.plan.Reads[i].Request || !row.ReceivedAt.Equal(x.times[i+1]) {
			t.Fatalf("invalid recorded source or time at row %d", i+1)
		}
		id, height, ms := checkRawHeader64(t, row.Response, x.plan.Reads[i].Response)
		t.Logf("receipt %d height=%d id=%s block-ms=%d at=%s", i+1, height, id, ms, row.ReceivedAt.Format(time.RFC3339Nano))
	}
	replay, err := ReplayGap(bytes.NewReader(original), bytes.NewReader(got))
	if err != nil || !replay.HistoricalLinksVerified || replay.Ready || replay.Mode != "replay-gap" {
		t.Fatalf("bad independent replay: err=%v", err)
	}
	second, err := ReplayGap(bytes.NewReader(original), bytes.NewReader(got))
	if err != nil || !bytes.Equal(marshal58(t, replay), marshal58(t, second)) ||
		before != sha256.Sum256(original) {
		t.Fatal("replay changed or original bytes were modified")
	}
	return got, replay
}

func TestGapRecordingArchives81(t *testing.T) {
	if !*useGapArchives81 {
		t.Skip("pass -g81-archives to verify pinned local archives")
	}
	const home = "/Users/tron/Documents/nile-control/evidence"
	for _, c := range []struct {
		name, archiveDigest, supplement, supplementDigest string
		height                                            int64
	}{
		{"r18", "77b3ad8ecd1017b2efdcb7241758857e2beeea61adeb3906ba1533b9b515e970", "nile-gap-73836871.json", "8f6784e342cd1e8c38bfc6a6754f00c43b844473056d51f23b7e31ab5902086a", 73836871},
		{"r31", "407e7b6afb236123e91b01b17dbd16029ff41c33b5bc641e804b22267bbb72de", "nile-gap-73842017.json", "690edf6511c180117f5d65ac7c147bb0f5c77196a3229c02f673df3d81366a7d", 73842017},
	} {
		t.Run(c.name, func(t *testing.T) {
			original := readPinned65(t, filepath.Join(home, "nile-go-record-20261224-"+c.name+".json"), c.archiveDigest)
			supplement := readPinned65(t, filepath.Join(home, c.supplement), c.supplementDigest)
			plan := planFromSupplement81(t, supplement)
			// Only each response is returned by the transport. The record envelope
			// and request/receipt fields must be built independently by the library.
			x := newGapExchange81(t, plan)
			_, got := checkedGapRecording81(t, original, x)
			want, err := ReplayGap(bytes.NewReader(original), bytes.NewReader(supplement))
			if err != nil || got.MissingHeight != c.height || !bytes.Equal(marshal58(t, got), marshal58(t, want)) {
				t.Fatalf("generated historical links differ: %v", err)
			}
			_, oldRows := parseRecording58(t, original)
			lowID, low, loMS := checkRawHeader64(t, oldRows[1]["response"], oldRows[1]["response"])
			midID, mid, midMS := checkRawHeader64(t, plan.Reads[0].Response, plan.Reads[0].Response)
			highID, high, hiMS := checkRawHeader64(t, oldRows[3]["response"], oldRows[3]["response"])
			if low+1 != mid || mid+1 != high || mid != c.height || midMS-loMS != 3000 || hiMS-midMS != 3000 ||
				parent65(t, plan.Reads[0].Response) != lowID || parent65(t, oldRows[3]["response"]) != midID {
				t.Fatal("archived complete ID/parent or time delta disagrees")
			}
			if c.name == "r31" {
				links := readPinned65(t, filepath.Join(home, "nile-go-record-20261224-r31-links.json"),
					"485887deaf8be12bdfd741573dbc9d2375831e311ac6c3ec24cabe7c504096ea")
				var archived HistoricalGap
				if json.Unmarshal(links, &archived) != nil || !bytes.Equal(marshal58(t, got), marshal58(t, archived)) {
					t.Fatal("archived R31 link result disagrees")
				}
			}
			t.Logf("three independent full IDs %s -> %s -> %s; intervals %d/%d ms; ready=false", lowID, midID, highID, midMS-loMS, hiMS-midMS)
		})
	}
	t.Run("r24-adjacent", func(t *testing.T) {
		original := readPinned65(t, filepath.Join(home, "nile-go-record-20261224-r24.json"),
			"872675cdcefb9d8dc745e030753d1e7f40c5ded09f15e7fef48e210e6b08f2dd")
		never := func() time.Time { t.Fatal("inapplicable batch read the clock"); return time.Time{} }
		rejectGapBeforeRead81(t, t.Context(), original, never, "not applicable")
	})
}

func rejectGapBeforeRead81(t *testing.T, ctx context.Context, original []byte, now func() time.Time, want string) {
	t.Helper()
	before := sha256.Sum256(original)
	calls := 0
	rt := roundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("private transport failure81")
	})
	data, err := recordHistoricalGap(ctx, original, rt, now)
	if data != nil || err == nil || !strings.Contains(err.Error(), want) || calls != 0 ||
		sha256.Sum256(original) != before || strings.Contains(err.Error(), "private") {
		t.Fatalf("preflight: evidence=%d calls=%d err=%v, want %q", len(data), calls, err, want)
	}
	t.Logf("preflight calls=%d evidence=%d error=%v", calls, len(data), err)
}

func TestGapRecordingPreflight81(t *testing.T) {
	original, supplement := gapFixture65(t, 2, -27*time.Second, false)
	plan := planFromSupplement81(t, supplement)
	oldWindow := captureWindow{}
	if _, err := replay(bytes.NewReader(original), &oldWindow); err != nil {
		t.Fatal(err)
	}
	never := func() time.Time { t.Fatal("preflight sampled an unused time"); return time.Time{} }
	for _, dist := range []int64{0, 1, 3, math.MaxInt64 - 100} {
		t.Run(fmt.Sprintf("distance-%d", dist), func(t *testing.T) {
			old, _ := gapFixture65(t, dist, -27*time.Second, false)
			rejectGapBeforeRead81(t, t.Context(), old, never, "not applicable")
		})
	}
	t.Run("bad-original", func(t *testing.T) {
		doc, rows := parseRecording58(t, original)
		top := jsonObject65(t, rows[1]["response"])
		top["blockID"] = marshal58(t, strings.Repeat("b0", 32))
		rows[1]["response"] = marshal58(t, top)
		doc["reads"] = marshal58(t, rows)
		rejectGapBeforeRead81(t, t.Context(), marshal58(t, doc), never, "original recording")
	})
	t.Run("repeated-original-source", func(t *testing.T) {
		doc, rows := parseRecording58(t, original)
		rows[3]["origin"] = marshal58(t, grid)
		doc["reads"] = marshal58(t, rows)
		rejectGapBeforeRead81(t, t.Context(), marshal58(t, doc), never, "captured source")
	})
	t.Run("nil-or-too-large-original", func(t *testing.T) {
		rejectGapBeforeRead81(t, t.Context(), nil, never, "original recording")
		rejectGapBeforeRead81(t, t.Context(), make([]byte, maxRecording+1), never, "size limit")
	})
	t.Run("start-at-or-before-finish", func(t *testing.T) {
		for _, at := range []time.Time{time.Time{}, oldWindow.FinishedAt, oldWindow.FinishedAt.Add(-time.Nanosecond)} {
			rejectGapBeforeRead81(t, t.Context(), original, func() time.Time { return at }, "must start after")
		}
	})
	t.Run("cancelled-before-reading", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		rejectGapBeforeRead81(t, ctx, original, never, "context canceled")
	})
	t.Run("required-dependencies", func(t *testing.T) {
		x := newGapExchange81(t, plan)
		var typedNil *gapExchange81
		for _, c := range []struct {
			ctx context.Context
			rt  http.RoundTripper
			now func() time.Time
		}{
			{nil, x, never}, {t.Context(), nil, never}, {t.Context(), typedNil, never}, {t.Context(), x, nil},
		} {
			data, err := recordHistoricalGap(c.ctx, original, c.rt, c.now)
			if data != nil || err == nil || !strings.Contains(err.Error(), "requires a context") {
				t.Fatal("missing dependency accepted")
			}
		}
		x.checkClosed(0)
		t.Log("nil context, nil or typed-nil transport, and nil clock: 0 calls")
	})
}

type oversizedGapReader81 struct{}

func (oversizedGapReader81) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type brokenGapReader81 struct{}

func (brokenGapReader81) Read([]byte) (int, error) {
	return 0, errors.New("private body reader diagnostic81")
}

func modifiedGapRaw81(t *testing.T, original []byte, change func(*core.BlockHeaderRaw)) []byte {
	t.Helper()
	h := new(core.BlockHeaderRaw)
	if _, err := parseHeaderInto(original, nil, h); err != nil {
		t.Fatal("cannot prepare a synthetic fault", err)
	}
	change(h)
	return encodedHeader(t, h)
}

func TestGapRecordingFaultsAndRecovery81(t *testing.T) {
	original, supplement := gapFixture65(t, 2, -27*time.Second, true)
	plan := planFromSupplement81(t, supplement)
	for _, c := range []struct {
		name  string
		calls int
		want  string
		setup func(*testing.T, *gapExchange81)
	}{
		{"wrong-height", 1, "wrong header height", func(t *testing.T, x *gapExchange81) {
			x.plan.Reads[0].Response = encodedHeader(t, testHeader(103, -25*time.Second, 10))
		}},
		{"raw-altered-with-old-id", 1, "declared blockID", func(t *testing.T, x *gapExchange81) {
			doc := jsonObject65(t, x.plan.Reads[0].Response)
			header := jsonObject65(t, doc["block_header"])
			raw := jsonObject65(t, header["raw_data"])
			raw["version"] = marshal58(t, 8)
			header["raw_data"] = marshal58(t, raw)
			doc["block_header"] = marshal58(t, header)
			x.plan.Reads[0].Response = marshal58(t, doc)
		}},
		{"rehash-broken-lower-parent", 1, "parent link", func(t *testing.T, x *gapExchange81) {
			x.plan.Reads[0].Response = modifiedGapRaw81(t, x.plan.Reads[0].Response, func(h *core.BlockHeaderRaw) {
				h.ParentHash[31] ^= 1
			})
		}},
		{"rehash-broken-upper-parent", 1, "parent link", func(t *testing.T, x *gapExchange81) {
			x.plan.Reads[0].Response = modifiedGapRaw81(t, x.plan.Reads[0].Response, func(h *core.BlockHeaderRaw) {
				h.TxTrieRoot[31] ^= 1
			})
		}},
		{"disagreement", 2, "sources disagree", func(t *testing.T, x *gapExchange81) {
			x.plan.Reads[1].Response = modifiedGapRaw81(t, x.plan.Reads[1].Response, func(h *core.BlockHeaderRaw) {
				h.Version++
			})
		}},
		{"receipt-clock-backward", 2, "receipt time/order", func(_ *testing.T, x *gapExchange81) {
			x.times[2] = x.times[1].Add(-time.Nanosecond)
		}},
		{"finish-clock-backward", 2, "finished_at", func(_ *testing.T, x *gapExchange81) {
			x.times[3] = x.times[2].Add(-time.Nanosecond)
		}},
		{"future-header", 1, "in the future", func(t *testing.T, x *gapExchange81) {
			x.plan.Reads[0].Response = modifiedGapRaw81(t, x.plan.Reads[0].Response, func(h *core.BlockHeaderRaw) {
				h.Timestamp = x.times[1].Add(time.Millisecond).UnixMilli()
			})
		}},
		{"redirect", 1, "HTTP status 302", func(_ *testing.T, x *gapExchange81) {
			x.mutate = func(_ int, _ *http.Request, r *http.Response, _ *trackedGapBody81) error {
				r.StatusCode = http.StatusFound
				r.Header = http.Header{"Location": {"https://private.invalid/diagnostic"}}
				return nil
			}
		}},
		{"repeated-response-source", 2, "response source or request", func(_ *testing.T, x *gapExchange81) {
			x.mutate = func(i int, _ *http.Request, r *http.Response, _ *trackedGapBody81) error {
				if i == 1 {
					r.Request, _ = http.NewRequest(http.MethodGet, x.calls[0], nil)
				}
				return nil
			}
		}},
		{"second-read-fails", 2, "input read failed", func(_ *testing.T, x *gapExchange81) {
			x.mutate = func(i int, _ *http.Request, _ *http.Response, b *trackedGapBody81) error {
				if i == 1 {
					b.Reader = brokenGapReader81{}
				}
				return nil
			}
		}},
		{"transport-failure", 1, "HTTP request failed", func(_ *testing.T, x *gapExchange81) {
			x.mutate = func(int, *http.Request, *http.Response, *trackedGapBody81) error {
				return errors.New("private transport diagnostic81")
			}
		}},
		{"transport-timeout", 1, "HTTP request timed out", func(_ *testing.T, x *gapExchange81) {
			x.mutate = func(int, *http.Request, *http.Response, *trackedGapBody81) error {
				return fmt.Errorf("private deadline81: %w", context.DeadlineExceeded)
			}
		}},
		{"response-too-large", 1, "input exceeds size limit", func(_ *testing.T, x *gapExchange81) {
			x.mutate = func(_ int, _ *http.Request, _ *http.Response, b *trackedGapBody81) error {
				b.Reader = io.LimitReader(oversizedGapReader81{}, maxResponse+1)
				return nil
			}
		}},
		{"truncated-response", 1, "incomplete HTTP response body", func(_ *testing.T, x *gapExchange81) {
			x.mutate = func(i int, _ *http.Request, r *http.Response, _ *trackedGapBody81) error {
				r.ContentLength = int64(len(x.plan.Reads[i].Response) + 1)
				return nil
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newGapExchange81(t, planFromSupplement81(t, supplement))
			c.setup(t, x)
			data, err := recordHistoricalGap(t.Context(), original, x, x.now)
			x.checkClosed(c.calls)
			if data != nil || err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("bad rejection: evidence=%d err=%v want=%q", len(data), err, c.want)
			}
			t.Logf("rejected calls=%d closed=%d partial=%d error=%v", len(x.calls), len(x.bodies), len(data), err)
		})
	}
	t.Run("invalid-link-timestamps", func(t *testing.T) {
		badOld, badSupplement := gapFixture65(t, 2, -33*time.Second, false)
		x := newGapExchange81(t, planFromSupplement81(t, badSupplement))
		data, err := recordHistoricalGap(t.Context(), badOld, x, x.now)
		x.checkClosed(1)
		if data != nil || err == nil || !strings.Contains(err.Error(), "timestamps are not strictly increasing") {
			t.Fatal("invalid link time was accepted", err)
		}
		t.Logf("rejected calls=%d closed=%d partial=%d error=%v", len(x.calls), len(x.bodies), len(data), err)
	})
	t.Run("reversed-heights-recovered-and-redacted", func(t *testing.T) {
		x := newGapExchange81(t, plan)
		// Hold the same exact instant in a different zone and preserve
		// nanosecond capture precision. Ignore only outer/wrapper fields.
		x.times[1] = x.times[1].In(time.FixedZone("same instant", 8*3600))
		x.mutate = func(i int, _ *http.Request, r *http.Response, b *trackedGapBody81) error {
			doc := jsonObject65(t, x.plan.Reads[i].Response)
			top := jsonObject65(t, doc["block_header"])
			top["witness_signature"] = marshal58(t, "private-marker81")
			doc["block_header"] = marshal58(t, top)
			doc["transactions"] = marshal58(t, []string{"private-marker81"})
			doc["extra"] = marshal58(t, "private-marker81")
			b.Reader = bytes.NewReader(marshal58(t, doc))
			r.Header = http.Header{"X-Ignored": {"private-marker81"}}
			r.Request = nil // Optional metadata in a plain RoundTripper.
			return nil
		}
		data, got := checkedGapRecording81(t, original, x)
		if bytes.Contains(data, []byte("private-marker81")) || got.MissingHeight != 101 ||
			got.OriginalBatch.Reference[0].Solid.Height != 102 || got.OriginalBatch.Reference[1].Solid.Height != 100 {
			t.Fatal("bad reverse-order recovery or non-header field leaked")
		}
	})
}

func TestGapRecordingCancellation81(t *testing.T) {
	original, supplement := gapFixture65(t, 2, -27*time.Second, false)
	plan := planFromSupplement81(t, supplement)
	t.Run("cancel-after-first-body", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		x := newGapExchange81(t, plan)
		x.onClock = func(i int) {
			if i == 1 {
				cancel()
			}
		}
		data, err := recordHistoricalGap(ctx, original, x, x.now)
		x.checkClosed(1)
		if data != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled result: bytes=%d err=%v", len(data), err)
		}
		t.Logf("cancelled: calls=%d closed=%d partial=%d", len(x.calls), len(x.bodies), len(data))
	})
	t.Run("parent-deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		x := newGapExchange81(t, plan)
		x.mutate = func(_ int, r *http.Request, _ *http.Response, _ *trackedGapBody81) error {
			client, _ := r.Context().Deadline()
			parent, _ := ctx.Deadline()
			if !client.Equal(parent) {
				t.Fatal("did not preserve the earlier parent deadline")
			}
			<-r.Context().Done()
			return r.Context().Err()
		}
		data, err := recordHistoricalGap(ctx, original, x, x.now)
		x.checkClosed(1)
		if data != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timed out result: bytes=%d err=%v", len(data), err)
		}
		t.Logf("deadline: calls=%d closed=%d partial=%d", len(x.calls), len(x.bodies), len(data))
	})
}
