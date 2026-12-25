package nileobserve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Optional local archival evidence; ordinary package tests need no separate recording.
var recording58 = flag.String("g58-recording", "", "optional pinned historical header recording for the receipt-time regression")

const digest58 = "5c32e71817b0de3c80ad0a601f6ae032707783abfc846033dd15fb776dcd66c3"

var commonTime58 = time.UnixMilli(1798011552000).UTC()

func marshal58(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func parseRecording58(t *testing.T, raw []byte) (map[string]json.RawMessage, []map[string]json.RawMessage) {
	t.Helper()
	var m map[string]json.RawMessage
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(m["reads"], &rows); err != nil || len(rows) != 6 {
		t.Fatalf("read rows=%d err=%v", len(rows), err)
	}
	return m, rows
}

// Keep the original header bodies, sources, request order, and finish. Vary
// timestamps in memory and check that every untouched JSON value survives.
func changeReceipts58(t *testing.T, original []byte, start time.Time, changed map[int]time.Time) []byte {
	t.Helper()
	m, r := parseRecording58(t, original)
	if !start.IsZero() {
		m["started_at"] = marshal58(t, start)
	}
	for i, at := range changed {
		r[i]["received_at"] = marshal58(t, at)
	}
	m["reads"] = marshal58(t, r)
	out := marshal58(t, m)
	oldM, oldRows := parseRecording58(t, original)
	newM, newRows := parseRecording58(t, out)
	same := func(a, b []byte) bool {
		var left, right bytes.Buffer
		return json.Compact(&left, a) == nil && json.Compact(&right, b) == nil && bytes.Equal(left.Bytes(), right.Bytes())
	}
	for k, old := range oldM {
		if k != "reads" && (k != "started_at" || start.IsZero()) && !same(old, newM[k]) {
			t.Fatalf("unexpected recording change: %s", k)
		}
	}
	for i, old := range oldRows {
		for k, v := range old {
			_, changedTime := changed[i]
			if (k != "received_at" || !changedTime) && !same(v, newRows[i][k]) {
				t.Fatalf("unexpected recording change: row %d %s", i+1, k)
			}
		}
	}
	return out
}

func checkObservation58(t *testing.T, got *Observation, err error, mode, finish string, common, higher int64) {
	t.Helper()
	if got != nil {
		t.Logf("mode=%s scope=%s ready=%t compared=%d solid=%d/%d observed=%s",
			got.Mode, got.Scope, got.Ready, got.ComparedHeight, got.Reference[0].Solid.Height, got.Reference[1].Solid.Height, got.ObservedAt)
	}
	if err != nil || got == nil || got.Schema != "gotron.nile.observation.v1" || got.Network != "nile" ||
		got.Scope != "external_headers_only" || got.Mode != mode || got.Ready || got.ObservedAt != finish ||
		got.ComparedHeight != common || got.Reference[0].Solid.Height != common || got.Reference[1].Solid.Height != higher ||
		got.Reference[0].Checked.Height != common || got.Reference[0].Checked != got.Reference[1].Checked {
		t.Errorf("wrong observation: %+v; error=%v", got, err)
	}
}

func TestPinnedReplayReceiptTime58(t *testing.T) {
	if *recording58 == "" {
		t.Skip("optional pinned recording not supplied")
	}
	f, err := os.Open(*recording58)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxRecording+1))
	if err != nil || len(raw) > maxRecording || fmt.Sprintf("%x", sha256.Sum256(raw)) != digest58 {
		t.Fatal("historical fixture is unreadable, oversized or does not match the independent SHA-256")
	}
	T := commonTime58
	zone := time.FixedZone("test UTC+05:45", 5*3600+45*60)
	for _, c := range []struct {
		name string
		edit map[int]time.Time
		err  string
	}{
		{"original", nil, ""},
		{"source-one-early-microsecond", map[int]time.Time{0: T.Add(-time.Second), 1: T.Add(-time.Microsecond)}, "header is in the future relative to the recording"},
		{"source-one-equal-offset", map[int]time.Time{0: T.Add(-time.Second), 1: T.In(zone)}, ""},
		{"source-two-early-nanosecond", map[int]time.Time{0: T.Add(-time.Second), 1: T, 2: T.Add(5 * time.Second), 3: T.Add(6*time.Second - time.Nanosecond)}, "header is in the future relative to the recording"},
		{"source-two-equal-offset", map[int]time.Time{0: T.Add(-time.Second), 1: T, 2: T.Add(5 * time.Second), 3: T.Add(6 * time.Second).In(zone)}, ""},
		{"reverse-read-order", map[int]time.Time{2: T.Add(-time.Second)}, "invalid captured read time/order"},
		{"read-after-finish", map[int]time.Time{5: T.Add(10 * time.Second)}, "invalid captured read time/order"},
		{"restored-original", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			input := raw
			if c.edit != nil {
				input = changeReceipts58(t, raw, T.Add(-2*time.Second), c.edit)
			}
			got, err := Replay(bytes.NewReader(input))
			t.Logf("fixture=%s accepted=%t err=%v", digest58, got != nil, err)
			if c.err != "" {
				if got != nil || err == nil || !strings.Contains(err.Error(), c.err) {
					t.Errorf("want no observation and %q, got %+v err=%v", c.err, got, err)
				}
				return
			}
			checkObservation58(t, got, err, "replay", "2026-12-23T07:40:21.214021+00:00", 73819931, 73819933)
		})
	}
}

func TestSyntheticReplayReceiptTime58(t *testing.T) {
	body := responses(t)
	at := time.UnixMilli(observed.Add(-20 * time.Second).UnixMilli()).UTC()
	start := at.Add(-time.Second)
	finish := at.Add(10 * time.Second)
	receipts := []time.Time{start, at, at.Add(time.Second), at.Add(6 * time.Second), at.Add(8 * time.Second), at.Add(9 * time.Second)}
	var rows []map[string]any
	for i, origin := range []string{grid, grid, ex, ex, grid, ex} {
		rows = append(rows, map[string]any{
			"origin": origin, "request": strings.TrimPrefix(urls[i], origin),
			"received_at": receipts[i], "response": json.RawMessage(body[i]),
		})
	}
	input := marshal58(t, map[string]any{
		"format": "nile-headers.v1", "scope": scope,
		"started_at": start, "finished_at": finish, "reads": rows,
	})
	t.Run("equal", func(t *testing.T) {
		got, err := Replay(bytes.NewReader(input))
		checkObservation58(t, got, err, "replay", finish.Format("2006-01-02T15:04:05.999999-07:00"), 100, 102)
	})
	t.Run("early", func(t *testing.T) {
		variant := changeReceipts58(t, input, time.Time{}, map[int]time.Time{1: at.Add(-time.Nanosecond)})
		got, err := Replay(bytes.NewReader(variant))
		if got != nil || err == nil || err.Error() != "header is in the future relative to the recording" {
			t.Errorf("want refusal at the synthetic read, got %+v err=%v", got, err)
		}
	})
}

type timedBody58 struct {
	*bytes.Reader
	onEOF, onClose func()
}

func (r *timedBody58) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.onEOF()
	}
	return n, err
}
func (r *timedBody58) Close() error {
	r.onClose()
	return nil
}

func TestLiveReceiptTime58(t *testing.T) {
	T := commonTime58
	g := encodedHeader(t, genesisHeader())
	lo := testHeader(100, 0, 1)
	lo.Timestamp = T.UnixMilli()
	hi := testHeader(102, 0, 2)
	hi.Timestamp = T.Add(2 * time.Second).UnixMilli()
	lower, higher := encodedHeader(t, lo), encodedHeader(t, hi)
	bodies := [][]byte{g, lower, g, higher, lower, lower}
	zone := time.FixedZone("test UTC-03:30", -(3*3600 + 30*60))
	for _, c := range []struct {
		name   string
		edit   map[int]time.Time
		finish time.Time
		calls  int
		want   string
	}{
		{"capture-equal-at-complete-body", map[int]time.Time{1: T.In(zone)}, T.Add(5 * time.Second), 6, ""},
		{"source-one-early", map[int]time.Time{1: T.Add(-time.Microsecond)}, T.Add(5 * time.Second), 2, "header is in the future"},
		{"source-two-early", map[int]time.Time{3: T.Add(2*time.Second - time.Nanosecond)}, T.Add(5 * time.Second), 4, "header is in the future"},
		{"rollback-before-first-receive", map[int]time.Time{0: T.Add(-3 * time.Second)}, T.Add(5 * time.Second), 1, "invalid live read time/order"},
		{"rollback-between-receives", map[int]time.Time{2: T.Add(-time.Nanosecond)}, T.Add(5 * time.Second), 3, "invalid live read time/order"},
		{"rollback-at-finish", nil, T.Add(4*time.Second - time.Nanosecond), 6, "invalid live read time/order"},
		{"finish-age-equal", nil, T.Add(3 * time.Minute), 6, ""},
		{"finish-age-stale", nil, T.Add(3*time.Minute + time.Nanosecond), 6, "header is stale"},
		{"restored", nil, T.Add(5 * time.Second), 6, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			receipts := []time.Time{T.Add(-time.Second), T, T.Add(time.Second), T.Add(2 * time.Second), T.Add(3 * time.Second), T.Add(4 * time.Second)}
			for i, at := range c.edit {
				receipts[i] = at
			}
			clock := T.Add(-2 * time.Second)
			calls, consumed, closed := 0, 0, 0
			rt := roundTrip(func(r *http.Request) (*http.Response, error) {
				i := calls
				calls++
				if i >= len(urls) || r.Method != http.MethodGet || r.URL.String() != urls[i] || r.URL.User != nil ||
					r.Body != nil || len(r.Header) != 1 || r.Header.Get("Accept") != "application/json" {
					t.Fatalf("unexpected in-memory request %d", i+1)
				}
				// HTTP headers are returned before the whole body is read.
				clock = receipts[i].Add(-200 * time.Millisecond)
				rb := &timedBody58{Reader: bytes.NewReader(bodies[i]), onEOF: func() {
					consumed++
					clock = receipts[i]
				}, onClose: func() {
					closed++
					if i == len(urls)-1 {
						clock = c.finish
					}
				}}
				return &http.Response{StatusCode: http.StatusOK, Body: rb}, nil
			})
			got, err := live(context.Background(), rt, func() time.Time { return clock })
			t.Logf("synthetic accepted=%t calls=%d bodiesComplete=%d closed=%d err=%v", got != nil, calls, consumed, closed, err)
			if calls != c.calls || consumed != calls || closed != calls {
				t.Errorf("calls=%d complete=%d closed=%d; expected %d reads and no retry", calls, consumed, closed, c.calls)
			}
			if c.want != "" {
				if got != nil || err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("want no observation and %q, got %+v err=%v", c.want, got, err)
				}
				return
			}
			checkObservation58(t, got, err, "live", c.finish.UTC().Format("2006-01-02T15:04:05.999999-07:00"), 100, 102)
		})
	}
}
