package nileobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
)

var bridgeFixtures101 = flag.String("g101-fixtures", "", "five pipe-separated offline A, B and height fixture paths")

type bridgeExchange101 struct {
	t      *testing.T
	plans  []gapPlan81
	times  []time.Time
	calls  []string
	bodies []*trackedGapBody81
	ticks  int
	mutate func(int, *http.Request, *http.Response) error
	cancel func(int)
}

func newBridgeExchange101(t *testing.T, documents [][]byte) *bridgeExchange101 {
	t.Helper()
	x := &bridgeExchange101{t: t}
	for _, data := range documents {
		p := planFromSupplement81(t, data)
		x.plans = append(x.plans, p)
		x.times = append(x.times, p.StartedAt, p.Reads[0].ReceivedAt, p.Reads[1].ReceivedAt, p.FinishedAt)
	}
	return x
}

func (x *bridgeExchange101) RoundTrip(req *http.Request) (*http.Response, error) {
	i := len(x.calls)
	x.calls = append(x.calls, req.URL.String())
	height, side := i/2, i%2
	if height >= len(x.plans) || x.ticks != height*4+side+1 {
		x.t.Fatalf("unexpected request %d at clock tick %d", i+1, x.ticks)
	}
	want := x.plans[height].Reads[side]
	if req.Method != http.MethodGet || req.URL.String() != want.Origin+want.Request ||
		req.URL.User != nil || req.Body != nil || len(req.Header) != 1 || req.Header.Get("Accept") != "application/json" {
		x.t.Fatalf("wrong request at %d", i+1)
	}
	if d, ok := req.Context().Deadline(); !ok || time.Until(d) > 6*time.Second || req.Context().Err() != nil {
		x.t.Fatal("request context lacks a live bounded deadline")
	}
	for _, body := range x.bodies {
		if body.closed != 1 {
			x.t.Fatal("previous response was not closed")
		}
	}
	body := &trackedGapBody81{Reader: bytes.NewReader(want.Response)}
	x.bodies = append(x.bodies, body)
	response := &http.Response{StatusCode: http.StatusOK, Body: body, Request: req}
	if x.cancel != nil {
		x.cancel(i)
	}
	if x.mutate != nil {
		if err := x.mutate(i, req, response); err != nil {
			return response, err
		}
	}
	return response, nil
}

func (x *bridgeExchange101) now() time.Time {
	i := x.ticks
	x.ticks++
	if i >= len(x.times) {
		x.t.Fatal("unexpected time sample")
	}
	if i%4 == 1 || i%4 == 2 {
		if len(x.bodies) == 0 || !x.bodies[len(x.bodies)-1].eof {
			x.t.Fatal("clock sampled before full body")
		}
	}
	return x.times[i]
}

func (x *bridgeExchange101) closed(want int) {
	x.t.Helper()
	if len(x.calls) != want || len(x.bodies) != want {
		x.t.Fatalf("calls=%d bodies=%d want=%d", len(x.calls), len(x.bodies), want)
	}
	for _, body := range x.bodies {
		if body.closed != 1 {
			x.t.Fatal("body was not closed exactly once")
		}
	}
}

func bundle101(t *testing.T, b []byte) bridgeRecordingBundle {
	t.Helper()
	var out bridgeRecordingBundle
	if len(b) == 0 || len(b) > maxRecording || b[len(b)-1] != '\n' || json.Unmarshal(b, &out) != nil ||
		out.Schema != "gotron.nile.bridge_recording.v1" || out.Mode != "record-bridge" ||
		out.Network != "nile" || out.Scope != scope || out.Ready {
		t.Fatalf("invalid bridge recording bundle: %s", b)
	}
	return out
}

func verifyBundle101(t *testing.T, out bridgeRecordingBundle, earlier, later []byte, plans []gapPlan81) *historicalBridge {
	t.Helper()
	if len(out.Supplements) != len(plans) {
		t.Fatal("wrong supplement count")
	}
	readers := make([]io.Reader, len(plans))
	for i, data := range out.Supplements {
		got := planFromSupplement81(t, data)
		p := plans[i]
		if !got.StartedAt.Equal(p.StartedAt) || !got.FinishedAt.Equal(p.FinishedAt) {
			t.Fatalf("window %d changed", i)
		}
		for j, row := range got.Reads {
			want := p.Reads[j]
			if row.Origin != want.Origin || row.Request != want.Request || !row.ReceivedAt.Equal(want.ReceivedAt) {
				t.Fatalf("source or actual reception changed at %d/%d", i, j)
			}
			id, height, ms := checkRawHeader64(t, row.Response, want.Response)
			t.Logf("supplement=%d source=%d origin=%s request=%s height=%d id=%s ms=%d received=%s", i+1, j+1, row.Origin, row.Request, height, id, ms, row.ReceivedAt.Format(time.RFC3339Nano))
		}
		readers[i] = bytes.NewReader(data)
	}
	verified, err := ReplayBridge(bytes.NewReader(earlier), bytes.NewReader(later), readers)
	if err != nil || !bytes.Equal(bytes.TrimSpace(verified), bytes.TrimSpace(out.Verification)) {
		t.Fatalf("independent bridge replay failed: %v", err)
	}
	var history historicalBridge
	if json.Unmarshal(out.Verification, &history) != nil || history.Ready || !history.HistoricalLinksVerified ||
		history.Links != int64(len(plans)+1) {
		t.Fatal("wrong verified link result")
	}
	return &history
}

func TestRecordBridgeRealFixtures101(t *testing.T) {
	if *bridgeFixtures101 == "" {
		t.Skip("supply five offline fixtures with -g101-fixtures")
	}
	paths := strings.Split(*bridgeFixtures101, "|")
	if len(paths) != 5 {
		t.Fatal("exactly five offline inputs required")
	}
	digests := []string{
		"c16f12b11104d6370e8c76a7834ce47d453279cd07260d70bbe36f77662da1a3",
		"debbcf24bc28930b5dfa8229ee739fc0860c009286d739366c0a31e35ffbbf7f",
		"523c2cbf4796c6d0bf12840e4b13ad1302e60e092e4691838344837cedc7b7bc",
		"f3842b23c56a7b0c5bd4d8c0e6401a41a5713121112bce3ac02e083dc65dc887",
		"15006a49d27bbaeedb9f7e53ebeda974031e98046ca2faaf1383bb4c60ad7b2f",
	}
	inputs := make([][]byte, 5)
	for i := range inputs {
		inputs[i] = readPinned65(t, paths[i], digests[i])
	}
	earlyCopy, laterCopy := bytes.Clone(inputs[0]), bytes.Clone(inputs[1])
	x := newBridgeExchange101(t, inputs[2:])
	out, err := recordHistoricalBridge(t.Context(), inputs[0], inputs[1], x, x.now)
	if err != nil || x.ticks != 12 {
		t.Fatalf("real fixture capture: calls=%d ticks=%d error=%v", len(x.calls), x.ticks, err)
	}
	x.closed(6)
	bundle := bundle101(t, out)
	history := verifyBundle101(t, bundle, inputs[0], inputs[1], x.plans)
	if len(history.Headers) != 5 || history.Headers[0].Height != 73851062 || history.Headers[4].Height != 73851066 {
		t.Fatal("unexpected raw sample heights")
	}
	_, firstRows := parseRecording58(t, inputs[0])
	_, lastRows := parseRecording58(t, inputs[1])
	for _, endpoint := range []struct {
		index int
		rows  []map[string]json.RawMessage
	}{
		{0, firstRows}, {4, lastRows},
	} {
		id, height, ms := checkRawHeader64(t, endpoint.rows[4]["response"], endpoint.rows[5]["response"])
		want := Header{Height: height, ID: id, TimestampMS: ms, Parent: parent65(t, endpoint.rows[4]["response"])}
		if history.Headers[endpoint.index] != want {
			t.Fatalf("endpoint %d differs from independent full-ID oracle", endpoint.index)
		}
	}
	for i, plan := range x.plans {
		id, height, ms := checkRawHeader64(t, plan.Reads[0].Response, plan.Reads[1].Response)
		want := Header{Height: height, ID: id, TimestampMS: ms, Parent: parent65(t, plan.Reads[0].Response)}
		if history.Headers[i+1] != want {
			t.Fatalf("supplement %d differs from independent full-ID oracle", i+1)
		}
	}
	for i, h := range history.Headers {
		if i > 0 && (h.Height != history.Headers[i-1].Height+1 || h.Parent != history.Headers[i-1].ID ||
			h.TimestampMS-history.Headers[i-1].TimestampMS != 3000) {
			t.Fatal("fixture link mismatch")
		}
		t.Logf("fixture height=%d id=%s parent=%s ms=%d", h.Height, h.ID, h.Parent, h.TimestampMS)
	}
	if !bytes.Equal(inputs[0], earlyCopy) || !bytes.Equal(inputs[1], laterCopy) {
		t.Fatal("raw originals changed")
	}
	t.Logf("real archive inputs only: fake transport calls=%d links=%d ready=%t", len(x.calls), history.Links, bundle.Ready)
	t.Logf("sanitized captured bundle=%s", bytes.TrimSpace(out))
}

func TestRecordBridgeAdjacentAndPreflight101(t *testing.T) {
	h := headerChain74(t)
	a := sixReads74(t, h[0], h[0], observed)
	next := sixReads74(t, h[1], h[1], observed.Add(time.Second))
	calls := 0
	rt := roundTrip(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("private transport") })
	never := func() time.Time { t.Fatal("no clock expected"); return time.Time{} }
	out, err := recordHistoricalBridge(t.Context(), a, next, rt, never)
	if err != nil || calls != 0 {
		t.Fatalf("adjacent: calls=%d err=%v", calls, err)
	}
	bundle := bundle101(t, out)
	history := verifyBundle101(t, bundle, a, next, nil)
	if history.Links != 1 || len(bundle.Supplements) != 0 {
		t.Fatal("adjacent must need no supplemental read")
	}
	held := sixReads74(t, h[0], h[0], observed.Add(time.Second))
	far := sixReads74(t, h[5], h[5], observed.Add(time.Second))
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct {
		name, want    string
		ctx           context.Context
		first, second []byte
	}{
		{"bad-first", "earlier recording", t.Context(), []byte("private-input"), next},
		{"bad-second", "later recording", t.Context(), a, []byte("private-input")},
		{"held", "must advance", t.Context(), a, held},
		{"too-wide", "four-link limit", t.Context(), a, far},
		{"cancelled", "context canceled", cancelled, a, next},
		{"oversized", "input exceeds size limit", t.Context(), bytes.Repeat([]byte(" "), maxRecording+1), next},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls = 0
			data, err := recordHistoricalBridge(c.ctx, c.first, c.second, rt, never)
			if data != nil || err == nil || !strings.Contains(err.Error(), c.want) || calls != 0 ||
				strings.Contains(err.Error(), "private") {
				t.Fatalf("data=%d calls=%d err=%v", len(data), calls, err)
			}
			t.Logf("preflight calls=%d output=%d err=%v", calls, len(data), err)
		})
	}
}

func TestRecordBridgeFailuresAndRecovery101(t *testing.T) {
	for _, c := range []struct {
		name, want string
		calls      int
	}{
		{"seen-height-conflict", "same-height header conflict", 3},
		{"source-disagreement", "sources disagree", 2},
		{"self-consistent-broken-parent", "direct parent does not match", 1},
		{"wrong-height", "wrong header height", 1},
		{"future-header", "header is in the future", 1},
		{"wrong-request-metadata", "unexpected HTTP response source or request", 1},
		{"clock-backward", "invalid receipt time/order", 1},
		{"overlap-window", "must start after", 2},
		{"timeout-midway", "HTTP request timed out", 2},
		{"cancel-midway", "context canceled", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b, h, supp := bridgeFixture99(t)
			x := newBridgeExchange101(t, supp)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch c.name {
			case "seen-height-conflict":
				y := proto.CloneOf(h[2])
				y.TxTrieRoot[0] ^= 1
				x.plans[1].Reads[0].Response = encodedHeader(t, y)
			case "source-disagreement":
				y := proto.CloneOf(h[1])
				y.TxTrieRoot[0] ^= 1
				x.plans[0].Reads[1].Response = encodedHeader(t, y)
			case "self-consistent-broken-parent":
				y := proto.CloneOf(h[1])
				y.ParentHash[31] ^= 1
				raw := encodedHeader(t, y)
				check, e := parseHeader(raw)
				if e != nil || check.ID != independentID99(t, y) {
					t.Fatal("broken parent must be self-consistent")
				}
				x.plans[0].Reads[0].Response = raw
			case "wrong-height":
				x.plans[0].Reads[0].Response = encodedHeader(t, h[2])
			case "future-header":
				y := proto.CloneOf(h[1])
				y.Timestamp = observed.Add(5 * time.Second).UnixMilli()
				x.plans[0].Reads[0].Response = encodedHeader(t, y)
			case "wrong-request-metadata":
				x.mutate = func(_ int, req *http.Request, res *http.Response) error {
					clone := req.Clone(req.Context())
					clone.URL = nil
					res.Request = clone
					return nil
				}
			case "clock-backward":
				x.times[1] = x.times[0].Add(-time.Nanosecond)
			case "overlap-window":
				x.times[4] = x.times[3]
			case "timeout-midway":
				x.mutate = func(i int, _ *http.Request, _ *http.Response) error {
					if i == 1 {
						return context.DeadlineExceeded
					}
					return nil
				}
			case "cancel-midway":
				x.cancel = func(i int) {
					if i == 0 {
						cancel()
					}
				}
			}
			data, err := recordHistoricalBridge(ctx, a, b, x, x.now)
			x.closed(c.calls)
			if data != nil || err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("failure %s bytes=%d calls=%d err=%v", c.name, len(data), len(x.calls), err)
			}
			t.Logf("synthetic %s: calls=%d output=%d err=%v", c.name, len(x.calls), len(data), err)
			good := newBridgeExchange101(t, supp)
			data, err = recordHistoricalBridge(t.Context(), a, b, good, good.now)
			if err != nil {
				t.Fatalf("same-process recovery: %v", err)
			}
			good.closed(6)
			verifyBundle101(t, bundle101(t, data), a, b, good.plans)
			t.Logf("synthetic %s restored: calls=6 links=4", c.name)
		})
	}
}

func TestRecordBridgeStripsUnrelatedData101(t *testing.T) {
	a, b, _, supp := bridgeFixture99(t)
	x := newBridgeExchange101(t, supp)
	m := jsonObject65(t, x.plans[0].Reads[0].Response)
	m["transactions"] = marshal58(t, []string{"private-transaction-marker"})
	m["witness_signature"] = marshal58(t, "private-signature-marker")
	x.plans[0].Reads[0].Response = marshal58(t, m)
	data, err := recordHistoricalBridge(t.Context(), a, b, x, x.now)
	if err != nil {
		t.Fatal(err)
	}
	x.closed(6)
	if bytes.Contains(data, []byte("private-transaction-marker")) || bytes.Contains(data, []byte("private-signature-marker")) {
		t.Fatal("response leaked unrelated fields")
	}
	verifyBundle101(t, bundle101(t, data), a, b, x.plans)
}

func TestRecordBridgeFiles101(t *testing.T) {
	a, b, _, supp := bridgeFixture99(t)
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	if err := os.WriteFile(first, a, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, b, 0600); err != nil {
		t.Fatal(err)
	}
	x := newBridgeExchange101(t, supp)
	out, err := recordBridgeFiles(t.Context(), first, second, x, x.now)
	if err != nil {
		t.Fatal(err)
	}
	x.closed(6)
	verifyBundle101(t, bundle101(t, out), a, b, x.plans)
	noCall := newBridgeExchange101(t, supp)
	out, err = recordBridgeFiles(t.Context(), first, filepath.Join(dir, "private-missing"), noCall, noCall.now)
	if out != nil || err == nil || len(noCall.calls) != 0 || strings.Contains(err.Error(), "private-missing") {
		t.Fatalf("missing file must be redacted and precede network: bytes=%d calls=%d err=%v", len(out), len(noCall.calls), err)
	}
}

func TestRecordBridgeRespectsCallerDeadline101(t *testing.T) {
	a, b, _, supp := bridgeFixture99(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("test context has no deadline")
	}
	x := newBridgeExchange101(t, supp)
	x.mutate = func(_ int, req *http.Request, _ *http.Response) error {
		actual, ok := req.Context().Deadline()
		if !ok || actual.After(deadline) {
			t.Fatal("request extended the caller's deadline")
		}
		return nil
	}
	data, err := recordHistoricalBridge(ctx, a, b, x, x.now)
	if err != nil {
		t.Fatal(err)
	}
	x.closed(6)
	verifyBundle101(t, bundle101(t, data), a, b, x.plans)
}
