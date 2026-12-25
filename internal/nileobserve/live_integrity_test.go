package nileobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

var liveArchive102 = flag.String("g102-archive", "", "optional pinned offline six-read fixture")

type livePlan102 struct {
	urls   []string
	bodies [][]byte
	times  []time.Time
}

func syntheticLivePlan102(t *testing.T) livePlan102 {
	t.Helper()
	times := make([]time.Time, 8)
	for i := range times {
		times[i] = observed
	}
	return livePlan102{urls: append([]string(nil), urls[:]...), bodies: responses(t), times: times}
}

type liveBody102 struct {
	reader *bytes.Reader
	onEOF  func()
	done   bool
	closed int
}

func (b *liveBody102) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if err == io.EOF && !b.done {
		b.done = true
		if b.onEOF != nil {
			b.onEOF()
		}
	}
	return n, err
}

func (b *liveBody102) Close() error { b.closed++; return nil }

type liveExchange102 struct {
	t      *testing.T
	plan   livePlan102
	fault  string
	cancel context.CancelFunc
	calls  []string
	bodies []*liveBody102
	ticks  int
}

func (x *liveExchange102) RoundTrip(req *http.Request) (*http.Response, error) {
	i := len(x.calls)
	if i >= len(x.plan.urls) {
		x.t.Fatalf("unexpected extra request %d", i+1)
	}
	x.calls = append(x.calls, req.URL.String())
	if req.Method != http.MethodGet || req.URL.String() != x.plan.urls[i] || req.URL.User != nil ||
		req.Body != nil || len(req.Header) != 1 || req.Header.Get("Accept") != "application/json" {
		x.t.Fatalf("wrong fixed request at %d", i+1)
	}
	if d, ok := req.Context().Deadline(); !ok || time.Until(d) > 6*time.Second {
		x.t.Fatal("request lacks bounded deadline")
	}
	for _, previous := range x.bodies {
		if previous.closed != 1 {
			x.t.Fatal("previous body not closed before next read")
		}
	}
	body := &liveBody102{reader: bytes.NewReader(x.plan.bodies[i])}
	if (x.fault == "cancel-during-second-body" && i == 1) || (x.fault == "cancel-during-sixth-body" && i == 5) {
		body.onEOF = x.cancel
	}
	x.bodies = append(x.bodies, body)
	resp := &http.Response{StatusCode: http.StatusOK, Body: body, ContentLength: -1}
	switch {
	case x.fault == "wrong-response-url" && i == 2:
		copyReq := req.Clone(req.Context())
		copyReq.URL, _ = url.Parse("https://private102.invalid/hidden")
		resp.Request = copyReq
	case x.fault == "wrong-response-method" && i == 2:
		copyReq := req.Clone(req.Context())
		copyReq.Method = http.MethodPost
		resp.Request = copyReq
	case x.fault == "short-body-declared-long" && i == 2:
		resp.ContentLength = int64(len(x.plan.bodies[i]) + 7)
	case x.fault == "body-declared-short" && i == 2:
		resp.ContentLength = int64(len(x.plan.bodies[i]) - 7)
	case x.fault == "valid-exact-length":
		resp.ContentLength = int64(len(x.plan.bodies[i]))
		resp.Request = req
	case x.fault == "valid-zero-length":
		resp.ContentLength = 0
	case x.fault == "valid-unknown-length":
		resp.ContentLength = -1
	}
	return resp, nil
}

func (x *liveExchange102) now() time.Time {
	i := x.ticks
	x.ticks++
	if i >= len(x.plan.times) {
		x.t.Fatal("unexpected clock sample")
	}
	if (x.fault == "cancel-at-sixth-receipt" && i == 6) || (x.fault == "cancel-at-finish" && i == 7) {
		x.cancel()
	}
	return x.plan.times[i]
}

type liveOutcome102 struct {
	obs    *Observation
	data   []byte
	err    error
	calls  int
	bodies []*liveBody102
}

func exerciseLive102(t *testing.T, plan livePlan102, mode, fault string) liveOutcome102 {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	x := &liveExchange102{t: t, plan: plan, fault: fault, cancel: cancel}
	if fault == "pre-cancel" {
		cancel()
	}
	var out liveOutcome102
	if mode == "observation" {
		out.obs, out.err = live(ctx, x, x.now)
	} else {
		out.data, out.err = recordLiveHeaders(ctx, x, x.now)
	}
	out.calls, out.bodies = len(x.calls), x.bodies
	t.Logf("mode=%s fault=%s calls=%d observation=%t recording=%d err=%v",
		mode, fault, out.calls, out.obs != nil, len(out.data), out.err)
	for i, b := range out.bodies {
		if b.closed != 1 {
			t.Errorf("body %d closed %d times", i+1, b.closed)
		}
	}
	return out
}

func wantGoodLive102(t *testing.T, out liveOutcome102, mode string, height int64) {
	t.Helper()
	if out.err != nil || out.calls != 6 {
		t.Fatalf("valid mode=%s calls=%d err=%v", mode, out.calls, out.err)
	}
	if mode == "observation" {
		if out.obs == nil || out.obs.Ready || out.obs.Mode != "live" || out.obs.ComparedHeight != height {
			t.Fatalf("bad observation: %+v", out.obs)
		}
		return
	}
	if len(out.data) == 0 || out.data[len(out.data)-1] != '\n' {
		t.Fatal("missing full recording")
	}
	got, err := Replay(bytes.NewReader(out.data))
	if err != nil || got.Ready || got.Mode != "replay" || got.ComparedHeight != height {
		t.Fatalf("recording not replayable: %+v %v", got, err)
	}
	_, rows := parseRecording58(t, out.data)
	if len(rows) != 6 {
		t.Fatal("recording must contain six reads")
	}
}

func TestLiveSixReadIntegrity102(t *testing.T) {
	for _, mode := range []string{"observation", "recording"} {
		for _, c := range []struct {
			name  string
			calls int
		}{
			{"wrong-response-url", 3},
			{"wrong-response-method", 3},
			{"short-body-declared-long", 3},
			{"body-declared-short", 3},
			{"cancel-during-second-body", 2},
			{"cancel-during-sixth-body", 6},
			{"cancel-at-sixth-receipt", 6},
			{"cancel-at-finish", 6},
			{"pre-cancel", 0},
		} {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				plan := syntheticLivePlan102(t)
				bad := exerciseLive102(t, plan, mode, c.name)
				if bad.err == nil && len(bad.data) > 0 {
					replayed, replayErr := Replay(bytes.NewReader(bad.data))
					t.Logf("unexpected recording replayable=%t replay-error=%v", replayed != nil, replayErr)
				}
				good := exerciseLive102(t, plan, mode, "valid-exact-length")
				wantGoodLive102(t, good, mode, 100)
				if bad.obs != nil || bad.data != nil || bad.err == nil || bad.calls != c.calls ||
					(bad.err != nil && strings.Contains(bad.err.Error(), "private102")) {
					t.Errorf("wanted no result, sanitized error and %d calls; got observation=%t bytes=%d calls=%d err=%v",
						c.calls, bad.obs != nil, len(bad.data), bad.calls, bad.err)
				}
			})
		}
	}
}

func TestLiveSixReadValidMetadata102(t *testing.T) {
	for _, mode := range []string{"observation", "recording"} {
		for _, kind := range []string{"valid-exact-length", "valid-zero-length", "valid-unknown-length"} {
			t.Run(mode+"/"+kind, func(t *testing.T) {
				wantGoodLive102(t, exerciseLive102(t, syntheticLivePlan102(t), mode, kind), mode, 100)
			})
		}
	}
}

func TestLiveSixReadPinnedArchive102(t *testing.T) {
	if *liveArchive102 == "" {
		t.Skip("supply one pinned offline archive with -g102-archive")
	}
	archive := readPinned65(t, *liveArchive102, "c16f12b11104d6370e8c76a7834ce47d453279cd07260d70bbe36f77662da1a3")
	untouched := bytes.Clone(archive)
	var original struct {
		StartedAt  time.Time `json:"started_at"`
		FinishedAt time.Time `json:"finished_at"`
		Reads      []struct {
			Origin     string          `json:"origin"`
			Request    string          `json:"request"`
			ReceivedAt time.Time       `json:"received_at"`
			Response   json.RawMessage `json:"response"`
		} `json:"reads"`
	}
	if json.Unmarshal(archive, &original) != nil || len(original.Reads) != 6 {
		t.Fatal("bad pinned archive")
	}
	plan := livePlan102{times: []time.Time{original.StartedAt}}
	for _, row := range original.Reads {
		plan.urls = append(plan.urls, row.Origin+row.Request)
		plan.bodies = append(plan.bodies, bytes.Clone(row.Response))
		plan.times = append(plan.times, row.ReceivedAt)
	}
	plan.times = append(plan.times, original.FinishedAt)
	expected, err := Replay(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"observation", "recording"} {
		t.Run(mode, func(t *testing.T) {
			out := exerciseLive102(t, plan, mode, "valid-exact-length")
			wantGoodLive102(t, out, mode, 73851062)
			if mode == "observation" {
				if out.obs.Reference != expected.Reference {
					t.Fatal("archive observation changed")
				}
			} else {
				replayed, err := Replay(bytes.NewReader(out.data))
				if err != nil || !reflect.DeepEqual(replayed, expected) {
					t.Fatal("archive replay changed", err)
				}
				top, rows := parseRecording58(t, out.data)
				for i, row := range rows {
					var at time.Time
					if json.Unmarshal(row["received_at"], &at) != nil || !at.Equal(original.Reads[i].ReceivedAt) {
						t.Fatal("receipt time changed")
					}
					id, height, ms := checkRawHeader64(t, row["response"], original.Reads[i].Response)
					t.Logf("archive row=%d height=%d id=%s ms=%d received=%s", i+1, height, id, ms, at.Format(time.RFC3339Nano))
				}
				for key, want := range map[string]time.Time{"started_at": original.StartedAt, "finished_at": original.FinishedAt} {
					var got time.Time
					if json.Unmarshal(top[key], &got) != nil || !got.Equal(want) {
						t.Fatalf("%s changed", key)
					}
				}
			}
		})
	}
	if !bytes.Equal(archive, untouched) {
		t.Fatal("raw archive changed")
	}
	t.Logf("archive fixture fake transport only; request paths=%d expected common=%d", len(plan.urls), expected.ComparedHeight)
}
