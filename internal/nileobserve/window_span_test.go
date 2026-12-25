package nileobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"testing"
	"time"
)

const windowSpanDiagnostic106 = "window capture span exceeds recording deadline"

func captureTime106(t *testing.T, raw []byte) headerRecording {
	t.Helper()
	var doc headerRecording
	if err := json.Unmarshal(raw, &doc); err != nil || doc.StartedAt.IsZero() || doc.FinishedAt.IsZero() {
		t.Fatalf("invalid synthetic capture: %v", err)
	}
	return doc
}

func shiftCapture106(t *testing.T, raw []byte, finish time.Time) []byte {
	t.Helper()
	doc := captureTime106(t, raw)
	offset := finish.Sub(doc.FinishedAt)
	shift := func(at time.Time) time.Time { return at.Add(offset).In(finish.Location()) }
	doc.StartedAt, doc.FinishedAt = shift(doc.StartedAt), shift(doc.FinishedAt)
	for i := range doc.Reads {
		doc.Reads[i].ReceivedAt = shift(doc.Reads[i].ReceivedAt)
	}
	return marshal58(t, doc)
}

func windowValue106(t *testing.T, data []byte) windowRecording {
	t.Helper()
	var doc windowRecording
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func recomputeWindowProof106(t *testing.T, doc windowRecording) []byte {
	t.Helper()
	if _, err := Replay(bytes.NewReader(doc.EarlierRecording)); err != nil {
		t.Fatalf("earlier capture must be valid: %v", err)
	}
	if _, err := Replay(bytes.NewReader(doc.LaterRecording)); err != nil {
		t.Fatalf("later capture must be valid: %v", err)
	}
	middle := make([][]byte, len(doc.Supplements))
	for i, raw := range doc.Supplements {
		middle[i] = raw
	}
	verified, err := runBridge99(doc.EarlierRecording, doc.LaterRecording, middle)
	if err != nil {
		t.Fatalf("the independent historical bridge must accept these captures: %v", err)
	}
	return verified
}

func TestReplayWindowSpanCounterexample106(t *testing.T) {
	original, originalProof, _ := windowFixture105(t, 2)
	doc := windowValue106(t, original)
	first := captureTime106(t, doc.EarlierRecording)
	last := len(doc.Supplements) - 1
	before := captureTime106(t, doc.Supplements[last])
	finish := first.StartedAt.Add(windowRecordingDeadline + time.Nanosecond)
	doc.Supplements[last] = shiftCapture106(t, doc.Supplements[last], finish)
	after := captureTime106(t, doc.Supplements[last])
	shift := after.FinishedAt.Sub(before.FinishedAt)
	if shift <= 0 || after.StartedAt.Sub(before.StartedAt) != shift {
		t.Fatal("capture was not shifted as a whole")
	}
	for i, row := range after.Reads {
		if row.ReceivedAt.Sub(before.Reads[i].ReceivedAt) != shift {
			t.Fatal("receipt was not shifted by the same amount")
		}
	}
	doc.Verification = recomputeWindowProof106(t, doc)
	t.Logf("first started_at=%s; supplement old=%s..%s new=%s..%s; shift=%s; span=%s; historical bridge accepted",
		first.StartedAt.Format(time.RFC3339Nano), before.StartedAt.Format(time.RFC3339Nano),
		before.FinishedAt.Format(time.RFC3339Nano), after.StartedAt.Format(time.RFC3339Nano),
		after.FinishedAt.Format(time.RFC3339Nano), shift, after.FinishedAt.Sub(first.StartedAt))
	for _, r := range after.Reads {
		t.Logf("shifted %s receipt=%s", r.Origin, r.ReceivedAt.Format(time.RFC3339Nano))
	}
	got, err := ReplayWindow(bytes.NewReader(marshal58(t, doc)))
	t.Logf("ReplayWindow returned %d bytes, matches independent proof=%t, err=%v", len(got), bytes.Equal(got, doc.Verification), err)
	if got != nil {
		t.Logf("synthetic replay output=%s", got)
	}
	if recovered, replayErr := ReplayWindow(bytes.NewReader(original)); replayErr != nil || !bytes.Equal(recovered, originalProof) {
		t.Fatalf("unshifted control failed: %v", replayErr)
	}
	t.Log("unshifted original restores the expected bridge")
	if got != nil || err == nil || err.Error() != windowSpanDiagnostic106 {
		t.Fatalf("wanted no result and the span diagnostic; bytes=%d err=%v", len(got), err)
	}
}

const archiveBudget106 = 108 * time.Second

func endingWindow106(t *testing.T, original []byte, end time.Time) windowRecording {
	t.Helper()
	doc := windowValue106(t, original)
	if n := len(doc.Supplements); n != 0 {
		doc.Supplements[n-1] = shiftCapture106(t, doc.Supplements[n-1], end)
	} else {
		doc.LaterRecording = shiftCapture106(t, doc.LaterRecording, end)
	}
	return doc
}

func exchangeWindow106(t *testing.T, doc windowRecording) (*windowExchange103, [][]byte) {
	t.Helper()
	supplements := make([][]byte, len(doc.Supplements))
	for i, raw := range doc.Supplements {
		supplements[i] = raw
	}
	return newWindowExchange103(t, doc.EarlierRecording, doc.LaterRecording, supplements), supplements
}

func requireWindowError106(t *testing.T, got []byte, err error, want string) {
	t.Helper()
	if got != nil || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("wanted no result and error containing %q; bytes=%d err=%v", want, len(got), err)
	}
	t.Logf("bytes=%d error=%v", len(got), err)
}

func TestReplayWindowSpanBoundaries106(t *testing.T) {
	for _, links := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("%d-supplements", links-1), func(t *testing.T) {
			original, expected, _ := windowFixture105(t, links)
			first := captureTime106(t, windowValue106(t, original).EarlierRecording)
			for _, c := range []struct {
				name   string
				offset time.Duration
				zone   *time.Location
			}{
				{"minus-1ns", -time.Nanosecond, time.UTC},
				{"exact-different-zone", 0, time.FixedZone("test", 5*3600+30*60)},
				{"plus-1ns", time.Nanosecond, time.UTC},
			} {
				t.Run(c.name, func(t *testing.T) {
					span := archiveBudget106 + c.offset
					end := first.StartedAt.Add(span).In(c.zone)
					doc := endingWindow106(t, original, end)
					doc.Verification = recomputeWindowProof106(t, doc)
					// ReplayBridge's independent result remains valid even outside
					// the single-window deadline. Only the wrapper may reject it.
					replay, replayErr := ReplayWindow(bytes.NewReader(marshal58(t, doc)))
					x, inputs := exchangeWindow106(t, doc)
					record, recordErr := recordWindow(t.Context(), x, x.now)
					wantReads := 12 + 2*len(inputs)
					x.closed(wantReads) // here only the final finish, not any receipt, exceeds the bound
					if c.offset > 0 {
						requireWindowError106(t, replay, replayErr, windowSpanDiagnostic106)
						requireWindowError106(t, record, recordErr, windowSpanDiagnostic106)
					} else {
						if replayErr != nil || !bytes.Equal(replay, doc.Verification) || recordErr != nil {
							t.Fatalf("within-bound capture rejected: replay=%v record=%v", replayErr, recordErr)
						}
						verified := verifyWindow103(t, record, doc.EarlierRecording, doc.LaterRecording, inputs)
						check, err := ReplayWindow(bytes.NewReader(record))
						if err != nil || !bytes.Equal(bytes.TrimSpace(check), bytes.TrimSpace(verified.Verification)) {
							t.Fatalf("recorded boundary window did not replay: %v", err)
						}
					}
					if got, err := ReplayWindow(bytes.NewReader(original)); err != nil || !bytes.Equal(got, expected) {
						t.Fatalf("original did not restore: %v", err)
					}
					t.Logf("archive span=%s end=%s, injected reads=%d (each closed once); original replays", span, end.Format(time.RFC3339Nano), wantReads)
				})
			}
		})
	}
}

func TestReplayWindowSpanChronologyAndProof106(t *testing.T) {
	original, expected, _ := windowFixture105(t, 2)
	first := captureTime106(t, windowValue106(t, original).EarlierRecording)
	t.Run("earlier-claimed-finish", func(t *testing.T) {
		doc := endingWindow106(t, original, first.StartedAt.Add(archiveBudget106+time.Nanosecond))
		// The supplied proof still claims the original, in-budget finish.
		got, err := ReplayWindow(bytes.NewReader(marshal58(t, doc)))
		requireWindowError106(t, got, err, windowSpanDiagnostic106)
	})
	t.Run("later-claimed-finish", func(t *testing.T) {
		late := endingWindow106(t, original, first.StartedAt.Add(archiveBudget106+time.Nanosecond))
		doc := windowValue106(t, original)
		doc.Verification = recomputeWindowProof106(t, late)
		got, err := ReplayWindow(bytes.NewReader(marshal58(t, doc)))
		requireWindowError106(t, got, err, "verification does not match the recomputed bridge")
	})
	t.Run("reversed-batches", func(t *testing.T) {
		doc := windowValue106(t, original)
		doc.LaterRecording = shiftCapture106(t, doc.LaterRecording, first.StartedAt.Add(-time.Second))
		if _, err := Replay(bytes.NewReader(doc.LaterRecording)); err != nil {
			t.Fatalf("later capture must be valid in isolation: %v", err)
		}
		got, err := ReplayWindow(bytes.NewReader(marshal58(t, doc)))
		requireWindowError106(t, got, err, "later recording must start after")
		x, _ := exchangeWindow106(t, doc)
		record, err := recordWindow(t.Context(), x, x.now)
		requireWindowError106(t, record, err, "later recording must start after")
		x.closed(12)
	})
	t.Run("supplement-receipt-before-start", func(t *testing.T) {
		doc := windowValue106(t, original)
		supplement := captureTime106(t, doc.Supplements[0])
		supplement.Reads[0].ReceivedAt = supplement.StartedAt.Add(-time.Nanosecond)
		doc.Supplements[0] = marshal58(t, supplement)
		got, err := ReplayWindow(bytes.NewReader(marshal58(t, doc)))
		requireWindowError106(t, got, err, "invalid captured read time/order")
		x, _ := exchangeWindow106(t, doc)
		record, err := recordWindow(t.Context(), x, x.now)
		requireWindowError106(t, record, err, "invalid receipt time/order")
		x.closed(13)
	})
	if got, err := ReplayWindow(bytes.NewReader(original)); err != nil || !bytes.Equal(got, expected) {
		t.Fatalf("original did not restore: %v", err)
	}
	t.Log("original proof and captures restored")
}

func TestRecordWindowSpanStopsEarly106(t *testing.T) {
	original, expected, _ := windowFixture105(t, 4)
	doc := windowValue106(t, original)
	// A six-read capture samples eight instants: start, six receipts, finish.
	for _, c := range []struct {
		name  string
		tick  int
		reads int
	}{
		{"first-receipt", 1, 1},
		{"second-capture-start", 8, 6},
		{"first-supplement-start", 16, 12},
		{"first-supplement-receipt", 17, 13},
	} {
		t.Run(c.name, func(t *testing.T) {
			x, _ := exchangeWindow106(t, doc)
			shift := x.times[0].Add(archiveBudget106 + time.Nanosecond).Sub(x.times[c.tick])
			for i := c.tick; i < len(x.times); i++ {
				x.times[i] = x.times[i].Add(shift)
			}
			got, err := recordWindow(t.Context(), x, x.now)
			requireWindowError106(t, got, err, windowSpanDiagnostic106)
			x.closed(c.reads)
			t.Logf("stopped after %d injected reads, all bodies closed exactly once", c.reads)
			retry, _ := exchangeWindow106(t, doc)
			got, err = recordWindow(t.Context(), retry, retry.now)
			if err != nil {
				t.Fatalf("restored capture failed: %v", err)
			}
			retry.closed(18)
			if replay, err := ReplayWindow(bytes.NewReader(got)); err != nil || !bytes.Equal(replay, expected) {
				t.Fatalf("restored capture did not replay: %v", err)
			}
		})
	}
}

func TestRecordWindowSpanCallerContext106(t *testing.T) {
	original, expected, _ := windowFixture105(t, 2)
	doc := windowValue106(t, original)
	t.Run("already-expired", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		x, _ := exchangeWindow106(t, doc)
		got, err := recordWindow(ctx, x, x.now)
		if got != nil || !errors.Is(err, context.DeadlineExceeded) || x.ticks != 0 {
			t.Fatalf("expired caller: bytes=%d ticks=%d error=%v", len(got), x.ticks, err)
		}
		x.closed(0)
		t.Log("expired caller stopped before any clock sample or read")
	})
	t.Run("cancel-with-clock-jump", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		x, _ := exchangeWindow106(t, doc)
		x.parent, _ = ctx.Deadline()
		const receipt = 17 // first supplement, first body received
		x.times[receipt] = x.times[0].Add(archiveBudget106 + time.Nanosecond)
		x.onClock = func(i int) {
			if i == receipt {
				cancel()
			}
		}
		got, err := recordWindow(ctx, x, x.now)
		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("shorter caller cancellation should remain distinguishable: bytes=%d err=%v", len(got), err)
		}
		x.closed(13)
		t.Log("caller cancellation wins over a simultaneous wall-clock overrun, no further read")
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	x, _ := exchangeWindow106(t, doc)
	x.parent, _ = ctx.Deadline()
	record, err := recordWindow(ctx, x, x.now)
	if err != nil {
		t.Fatal(err)
	}
	x.closed(14)
	if got, err := ReplayWindow(bytes.NewReader(record)); err != nil || !bytes.Equal(got, expected) {
		t.Fatalf("restored capture with shorter deadline did not replay: %v", err)
	}
}

var r01Inputs106 = flag.String("g106-r01-inputs", "", "pipe-separated pinned R01 window and independent bridge files")

func TestReplayWindowSpanPinned106(t *testing.T) {
	supplied := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "g106-r01-inputs" {
			supplied = true
		}
	})
	if !supplied {
		t.Skip("pinned R01 archival acceptance is explicitly selected")
	}
	paths := strings.Split(*r01Inputs106, "|")
	if len(paths) != 2 || paths[0] == "" || paths[1] == "" {
		t.Fatal("supply the pinned R01 window and independent bridge in that order")
	}
	window := readPinned65(t, paths[0], "485d80905f73ee57dcafc9770d2ef8b723b478308947d5ccebd1f527ce927427")
	expected := readPinned65(t, paths[1], "f8bb9c183e157df2df24f8fd30b77690514cfe1d410e4d901a4bfa9b88c46e5e")
	got, err := ReplayWindow(bytes.NewReader(window))
	if err != nil || !bytes.Equal(got, expected) {
		t.Fatalf("R01 did not match the independently saved bridge byte-for-byte: %v", err)
	}
	var bridge historicalBridge
	if json.Unmarshal(got, &bridge) != nil || bridge.Mode != "replay-bridge" || bridge.Scope != "external_headers_only" ||
		bridge.Ready || !bridge.HistoricalLinksVerified || bridge.Links != 2 || len(bridge.Headers) != 3 || len(bridge.Supplements) != 1 {
		t.Fatal("R01 is not the expected two-link external historical bridge")
	}
	for i, h := range bridge.Headers {
		if h.Height != 73858766+int64(i) || (i != 0 && (h.Parent != bridge.Headers[i-1].ID || h.TimestampMS <= bridge.Headers[i-1].TimestampMS)) {
			t.Fatalf("R01 header %d does not preserve full parent linkage and ascending time", i+1)
		}
		t.Logf("R01 height=%d id=%s parent=%s ms=%d", h.Height, h.ID, h.Parent, h.TimestampMS)
	}
	s := bridge.Supplements[0]
	elapsed := s.FinishedAt.Sub(bridge.EarlierBatch.StartedAt)
	if s.Header != bridge.Headers[1] || elapsed != 12164782*time.Microsecond {
		t.Fatalf("R01 supplement or archive elapsed changed: %s", elapsed)
	}
	t.Logf("R01 %d bytes byte-identical, archive span=%s, links=%d, scope=%s ready=%t",
		len(got), elapsed, bridge.Links, bridge.Scope, bridge.Ready)
}
