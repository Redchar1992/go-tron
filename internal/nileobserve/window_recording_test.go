package nileobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
)

var windowInputs103 = flag.String("g103-inputs", "", "pipe-separated offline R58 A/B and R51 A/B/H1/H2/H3 (omit to use synthetic windows)")

type windowRow103 struct {
	Origin     string          `json:"origin"`
	Request    string          `json:"request"`
	ReceivedAt time.Time       `json:"received_at"`
	Response   json.RawMessage `json:"response"`
}

type windowPlan103 struct {
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt time.Time      `json:"finished_at"`
	Reads      []windowRow103 `json:"reads"`
}

func planWindow103(t *testing.T, data []byte, want int) windowPlan103 {
	t.Helper()
	var plan windowPlan103
	if json.Unmarshal(data, &plan) != nil || len(plan.Reads) != want {
		t.Fatal("invalid injected recording plan")
	}
	return plan
}

type windowBody103 struct {
	reader *bytes.Reader
	onEOF  func()
	done   bool
	closed int
}

func (b *windowBody103) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if err == io.EOF && !b.done {
		b.done = true
		if b.onEOF != nil {
			b.onEOF()
		}
	}
	return n, err
}
func (b *windowBody103) Close() error { b.closed++; return nil }

type windowExchange103 struct {
	t       *testing.T
	rows    []windowRow103
	times   []time.Time
	calls   []string
	bodies  []*windowBody103
	ticks   int
	mutate  func(int, *http.Request, *http.Response)
	onEOF   func(int)
	onClock func(int)
	parent  time.Time
}

func newWindowExchange103(t *testing.T, first, second []byte, supplements [][]byte) *windowExchange103 {
	t.Helper()
	x := &windowExchange103{t: t}
	plans := []windowPlan103{planWindow103(t, first, 6), planWindow103(t, second, 6)}
	for _, data := range supplements {
		plans = append(plans, planWindow103(t, data, 2))
	}
	for _, plan := range plans {
		x.times = append(x.times, plan.StartedAt)
		for _, row := range plan.Reads {
			x.rows = append(x.rows, row)
			x.times = append(x.times, row.ReceivedAt)
		}
		x.times = append(x.times, plan.FinishedAt)
	}
	return x
}

func (x *windowExchange103) RoundTrip(req *http.Request) (*http.Response, error) {
	i := len(x.calls)
	if i >= len(x.rows) {
		x.t.Fatalf("unexpected request %d", i+1)
	}
	x.calls = append(x.calls, req.URL.String())
	want := x.rows[i]
	if req.Method != http.MethodGet || req.URL.String() != want.Origin+want.Request ||
		req.URL.User != nil || req.Body != nil || len(req.Header) != 1 || req.Header.Get("Accept") != "application/json" {
		x.t.Fatalf("wrong fixed request at %d", i+1)
	}
	deadline, ok := req.Context().Deadline()
	if !ok || time.Until(deadline) > 6*time.Second || (!x.parent.IsZero() && deadline.After(x.parent)) {
		x.t.Fatal("request deadline exceeded the per-read or caller budget")
	}
	for _, body := range x.bodies {
		if body.closed != 1 {
			x.t.Fatal("previous body was not closed before next read")
		}
	}
	body := &windowBody103{reader: bytes.NewReader(want.Response)}
	if x.onEOF != nil {
		body.onEOF = func() { x.onEOF(i) }
	}
	x.bodies = append(x.bodies, body)
	res := &http.Response{StatusCode: http.StatusOK, Body: body, ContentLength: int64(len(want.Response)), Request: req}
	if x.mutate != nil {
		x.mutate(i, req, res)
	}
	return res, nil
}

func (x *windowExchange103) now() time.Time {
	i := x.ticks
	x.ticks++
	if i >= len(x.times) {
		x.t.Fatal("unexpected clock sample")
	}
	if x.onClock != nil {
		x.onClock(i)
	}
	return x.times[i]
}

func (x *windowExchange103) closed(want int) {
	x.t.Helper()
	if len(x.calls) != want || len(x.bodies) != want {
		x.t.Fatalf("calls=%d bodies=%d want=%d", len(x.calls), len(x.bodies), want)
	}
	for _, body := range x.bodies {
		if body.closed != 1 {
			x.t.Fatal("body not closed exactly once")
		}
	}
}

func verifyWindow103(t *testing.T, data, earlier, later []byte, supplemental [][]byte) windowRecording {
	t.Helper()
	var out windowRecording
	if len(data) == 0 || len(data) > maxWindowRecording || data[len(data)-1] != '\n' || json.Unmarshal(data, &out) != nil ||
		out.Schema != "gotron.nile.recorded_window.v1" || out.Mode != "record-window" || out.Network != "nile" ||
		out.Scope != scope || out.Ready || len(out.Supplements) != len(supplemental) {
		t.Fatalf("invalid window envelope: %s", data)
	}
	expectedDocs := append([][]byte{earlier, later}, supplemental...)
	actualDocs := append([]json.RawMessage{out.EarlierRecording, out.LaterRecording}, out.Supplements...)
	for i, expected := range expectedDocs {
		count := 2
		if i < 2 {
			count = 6
		}
		want, got := planWindow103(t, expected, count), planWindow103(t, actualDocs[i], count)
		if !want.StartedAt.Equal(got.StartedAt) || !want.FinishedAt.Equal(got.FinishedAt) {
			t.Fatalf("window %d capture times changed", i)
		}
		for j, row := range got.Reads {
			ref := want.Reads[j]
			if row.Origin != ref.Origin || row.Request != ref.Request || !row.ReceivedAt.Equal(ref.ReceivedAt) {
				t.Fatalf("window %d row %d source, request or instant changed", i, j)
			}
			id, height, ms := checkRawHeader64(t, row.Response, ref.Response)
			t.Logf("window=%d row=%d height=%d id=%s ms=%d received=%s", i, j+1, height, id, ms, row.ReceivedAt.Format(time.RFC3339Nano))
		}
	}
	first, err := Replay(bytes.NewReader(out.EarlierRecording))
	if err != nil {
		t.Fatal(err)
	}
	last, err := Replay(bytes.NewReader(out.LaterRecording))
	if err != nil {
		t.Fatal(err)
	}
	originalFirst, err := Replay(bytes.NewReader(earlier))
	if err != nil {
		t.Fatal(err)
	}
	originalLast, err := Replay(bytes.NewReader(later))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, originalFirst) || !reflect.DeepEqual(last, originalLast) || first.Ready || last.Ready {
		t.Fatal("replayed original recordings changed")
	}
	handover, err := ReplayNext(bytes.NewReader(out.EarlierRecording), bytes.NewReader(out.LaterRecording))
	if err != nil {
		t.Fatal(err)
	}
	readers := make([]io.Reader, len(out.Supplements))
	for i, doc := range out.Supplements {
		readers[i] = bytes.NewReader(doc)
	}
	verified, err := ReplayBridge(bytes.NewReader(out.EarlierRecording), bytes.NewReader(out.LaterRecording), readers)
	if err != nil || !bytes.Equal(bytes.TrimSpace(verified), bytes.TrimSpace(out.Verification)) {
		t.Fatalf("extracted bridge did not replay: %v", err)
	}
	var history historicalBridge
	if json.Unmarshal(out.Verification, &history) != nil || history.Ready || !history.HistoricalLinksVerified ||
		history.Links != handover.Common.Delta || len(history.Headers) != int(handover.Common.Delta)+1 ||
		history.Headers[0] != handover.Common.Before ||
		history.Headers[len(history.Headers)-1] != handover.Common.After {
		t.Fatal("window verification does not match both common points")
	}
	for i := 1; i < len(history.Headers); i++ {
		if history.Headers[i].Height != history.Headers[i-1].Height+1 ||
			history.Headers[i].Parent != history.Headers[i-1].ID ||
			history.Headers[i].TimestampMS <= history.Headers[i-1].TimestampMS {
			t.Fatal("noncontiguous verified header link")
		}
	}
	t.Logf("window common=%d->%d links=%d separate-supplements=%d ready=%t",
		first.ComparedHeight, last.ComparedHeight, history.Links, len(out.Supplements), out.Ready)
	return out
}

type windowFixture103 struct {
	name        string
	a, b        []byte
	extra       [][]byte
	calls       int
	first, last int64
}

func TestWindowPinnedInputs103(t *testing.T) {
	// An explicitly supplied empty value is still a request for pinned inputs.
	explicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "g103-inputs" {
			explicit = true
		}
	})
	var fixtures []windowFixture103
	if explicit {
		fixtures = pinnedWindowFixtures103(t, *windowInputs103)
	} else {
		a, b, h, extra := bridgeFixture99(t)
		adjacent := sixReads74(t, h[1], h[3], observed.Add(time.Second))
		fixtures = []windowFixture103{
			{"synthetic-adjacent", a, adjacent, nil, 12, h[0].Number, h[1].Number},
			{"synthetic-four-links", a, b, extra, 18, h[0].Number, h[4].Number},
		}
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			checkWindowFixture103(t, fixture)
		})
	}
}

func pinnedWindowFixtures103(t *testing.T, value string) []windowFixture103 {
	t.Helper()
	if value == "" {
		t.Fatal("explicit -g103-inputs requires seven nonempty fixture paths")
	}
	paths := strings.Split(value, "|")
	if len(paths) != 7 {
		t.Fatal("exactly seven fixture inputs required")
	}
	for i, path := range paths {
		if path == "" {
			t.Fatalf("fixture input %d is empty", i+1)
		}
	}
	digests := []string{
		"6613e4508aad3d595746a26713a39e8745cd8e920ceb6cc91cbf34fe7f6259e9",
		"6e87d28408a3f2a1d96199704fe5b9dabe318bde5d993854d07718ca93e04df4",
		"c16f12b11104d6370e8c76a7834ce47d453279cd07260d70bbe36f77662da1a3",
		"debbcf24bc28930b5dfa8229ee739fc0860c009286d739366c0a31e35ffbbf7f",
		"523c2cbf4796c6d0bf12840e4b13ad1302e60e092e4691838344837cedc7b7bc",
		"f3842b23c56a7b0c5bd4d8c0e6401a41a5713121112bce3ac02e083dc65dc887",
		"15006a49d27bbaeedb9f7e53ebeda974031e98046ca2faaf1383bb4c60ad7b2f",
	}
	inputs := make([][]byte, 7)
	for i := range inputs {
		inputs[i] = readPinned65(t, paths[i], digests[i])
	}
	return []windowFixture103{
		{"r58-adjacent", inputs[0], inputs[1], nil, 12, 73853771, 73853772},
		{"r51-four-links", inputs[2], inputs[3], inputs[4:], 18, 73851062, 73851066},
	}
}

func checkWindowFixture103(t *testing.T, c windowFixture103) {
	t.Helper()
	firstCopy, lastCopy := bytes.Clone(c.a), bytes.Clone(c.b)
	x := newWindowExchange103(t, c.a, c.b, c.extra)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	x.parent, _ = ctx.Deadline()
	data, err := recordWindow(ctx, x, x.now)
	if err != nil {
		t.Fatalf("injected fixture window: %v", err)
	}
	x.closed(c.calls)
	for _, body := range x.bodies {
		if !body.done {
			t.Fatal("successful read did not reach EOF")
		}
	}
	if x.ticks != len(x.times) {
		t.Fatalf("clock samples=%d want=%d", x.ticks, len(x.times))
	}
	out := verifyWindow103(t, data, c.a, c.b, c.extra)
	a, _ := Replay(bytes.NewReader(out.EarlierRecording))
	b, _ := Replay(bytes.NewReader(out.LaterRecording))
	if a.ComparedHeight != c.first || b.ComparedHeight != c.last ||
		!bytes.Equal(c.a, firstCopy) || !bytes.Equal(c.b, lastCopy) {
		t.Fatal("fixture common heights or original bytes changed")
	}
	t.Logf("fixture=%s fake-GETs=%d closed=%d original-batches=2 history-supplements=%d",
		c.name, len(x.calls), len(x.bodies), len(out.Supplements))
}

func TestWindowFailuresAndRecovery103(t *testing.T) {
	for _, c := range []struct {
		name, want string
		calls      int
	}{
		{"handover-same-height-conflict", "same-height header conflict", 12},
		{"source-regression", "height regressed", 12},
		{"unchanged-common", "must advance", 12},
		{"over-four-links", "one and four", 12},
		{"second-batch-wrong-source", "unexpected HTTP response source or request", 7},
		{"supplement-disagreement", "sources disagree", 14},
		{"cancel-during-read", "context canceled", 3},
		{"deadline-before-publish", "context deadline exceeded", 12},
	} {
		t.Run(c.name, func(t *testing.T) {
			goodA, goodB, h, goodSupp := bridgeFixture99(t)
			a, b, supp := goodA, goodB, goodSupp
			switch c.name {
			case "handover-same-height-conflict":
				changed := proto.CloneOf(h[2])
				changed.TxTrieRoot[0] ^= 1
				b = sixReads74(t, changed, h[5], observed.Add(time.Second))
				supp = nil
			case "source-regression":
				b = sixReads74(t, h[0], h[0], observed.Add(time.Second))
				supp = nil
			case "unchanged-common":
				a = sixReads74(t, h[0], h[0], observed)
				b = sixReads74(t, h[0], h[0], observed.Add(time.Second))
				supp = nil
			case "over-four-links":
				a = sixReads74(t, h[0], h[0], observed)
				b = sixReads74(t, h[5], h[5], observed.Add(time.Second))
				supp = nil
			case "supplement-disagreement":
				changed := proto.CloneOf(h[1])
				changed.TxTrieRoot[0] ^= 1
				supp = append([][]byte(nil), goodSupp...)
				supp[0] = heightRecord99(t, h[1], changed, observed.Add(2*time.Second))
			}
			if _, err := Replay(bytes.NewReader(a)); err != nil {
				t.Fatalf("first batch must independently replay: %v", err)
			}
			if _, err := Replay(bytes.NewReader(b)); err != nil {
				t.Fatalf("second batch must independently replay: %v", err)
			}
			x := newWindowExchange103(t, a, b, supp)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.name == "second-batch-wrong-source" {
				x.mutate = func(i int, req *http.Request, res *http.Response) {
					if i == 6 {
						clone := req.Clone(req.Context())
						clone.URL, _ = url.Parse("https://private103.invalid/hidden")
						res.Request = clone
					}
				}
			}
			if c.name == "cancel-during-read" {
				x.onEOF = func(i int) {
					if i == 2 {
						cancel()
					}
				}
			}
			if c.name == "deadline-before-publish" {
				cancel()
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(t.Context(), 25*time.Millisecond)
				defer stop()
				x.onClock = func(i int) {
					if i == 15 {
						<-ctx.Done()
					}
				}
			}
			data, err := recordWindow(ctx, x, x.now)
			x.closed(c.calls)
			if data != nil || err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "private103") {
				t.Fatalf("failure=%s bytes=%d calls=%d err=%v", c.name, len(data), len(x.calls), err)
			}
			if c.name == "deadline-before-publish" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected deadline expiration, got %v", err)
			}
			t.Logf("synthetic %s: calls=%d output=%d err=%v", c.name, len(x.calls), len(data), err)
			good := newWindowExchange103(t, goodA, goodB, goodSupp)
			data, err = recordWindow(t.Context(), good, good.now)
			if err != nil {
				t.Fatalf("same-process recovery: %v", err)
			}
			good.closed(18)
			verifyWindow103(t, data, goodA, goodB, goodSupp)
			t.Logf("synthetic %s restored: calls=18", c.name)
		})
	}
}
