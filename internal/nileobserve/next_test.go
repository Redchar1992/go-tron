package nileobserve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func sixReads74(t *testing.T, first, second *core.BlockHeaderRaw, start time.Time) []byte {
	t.Helper()
	g := encodedHeader(t, genesisHeader())
	a, b := encodedHeader(t, first), encodedHeader(t, second)
	lower, common := first.Number, a
	if second.Number < lower {
		lower, common = second.Number, b
	}
	origins := [...]string{grid, grid, ex, ex, grid, ex}
	path := fmt.Sprintf("%s%d", atPath, lower)
	paths := [...]string{genesisPath, solidPath, genesisPath, solidPath, path, path}
	payloads := [...][]byte{g, a, g, b, common, common}
	var reads [6]map[string]any
	for i := range reads {
		reads[i] = map[string]any{
			"origin": origins[i], "request": paths[i], "received_at": start.Add(time.Duration(i+1) * time.Nanosecond),
			"response": json.RawMessage(payloads[i]),
		}
	}
	return marshal58(t, map[string]any{
		"format": recordingFormat, "scope": scope, "started_at": start,
		"finished_at": start.Add(8 * time.Nanosecond), "reads": reads,
		"comparison": map[string]any{"common_height": -1, "delta": -999}, // never an authority
	})
}

func headerChain74(t *testing.T) [6]*core.BlockHeaderRaw {
	t.Helper()
	var chain [6]*core.BlockHeaderRaw
	for i := range chain {
		chain[i] = testHeader(100+int64(i), -30*time.Second+time.Duration(i)*3*time.Second, byte(i+1))
		if i != 0 {
			id, err := block.IDFromHeaderRaw(chain[i-1])
			if err != nil {
				t.Fatal(err)
			}
			chain[i].ParentHash = id
		}
	}
	return chain
}

func compare74(t *testing.T, old, later []byte) (*Handover, error) {
	t.Helper()
	for i, data := range [][]byte{old, later} {
		if _, err := Replay(bytes.NewReader(data)); err != nil {
			t.Fatalf("batch %d must be independently replayable: %v", i+1, err)
		}
	}
	return ReplayNext(bytes.NewReader(old), bytes.NewReader(later))
}

func TestNextHandoverRegressionHiddenByCommon74(t *testing.T) {
	h := headerChain74(t)
	before := sixReads74(t, h[0], h[1], observed)
	later := sixReads74(t, h[0], h[0], observed.Add(9*time.Second))
	a, ae := Replay(bytes.NewReader(before))
	b, be := Replay(bytes.NewReader(later))
	if ae != nil || be != nil || a.ComparedHeight != b.ComparedHeight ||
		a.Reference[1].Solid.Height != b.Reference[1].Solid.Height+1 {
		t.Fatalf("bad regression control: old=%+v new=%+v errors=%v/%v", a, b, ae, be)
	}
	out, err := compare74(t, before, later)
	if out != nil || err == nil || err.Error() != "source 2 solid across batches: height regressed" {
		t.Fatalf("hidden rollback accepted: %+v err=%v", out, err)
	}
	t.Logf("same common=%d, source 2 %d->%d: %v", a.ComparedHeight, a.Reference[1].Solid.Height, b.Reference[1].Solid.Height, err)
}

func TestNextHandoverCrossBatchConflicts74(t *testing.T) {
	for _, name := range []string{"same-source-same-height", "cross-source-same-height",
		"cross-source-time", "cross-source-time-reverse-heights", "direct-parent", "direct-parent-reverse-heights"} {
		t.Run(name, func(t *testing.T) {
			h := headerChain74(t)
			oldLow, oldHigh, newLow, newHigh := h[0], h[2], h[3], h[5]
			var want string
			switch name {
			case "same-source-same-height":
				newLow = testHeader(100, -30*time.Second, 79)
				want = "source 1 solid across batches: same-height header conflict"
			case "cross-source-same-height":
				newLow = testHeader(102, -24*time.Second, 79)
				want = "earlier source 2 solid vs later source 1 solid: same-height header conflict"
			case "cross-source-time":
				newLow.Timestamp = oldHigh.Timestamp
				want = "earlier source 2 solid vs later source 1 solid: block timestamps are not strictly increasing with height"
			case "cross-source-time-reverse-heights":
				oldHigh, newLow = h[4], h[1]
				newLow.Timestamp = oldHigh.Timestamp + 1
				want = "earlier source 2 solid vs later source 1 solid: block timestamps are not strictly increasing with height"
			case "direct-parent":
				newLow.ParentHash[31] ^= 1
				want = "earlier source 2 solid vs later source 1 solid: direct parent does not match the adjacent header"
			case "direct-parent-reverse-heights":
				newLow = h[1]
				newLow.TxTrieRoot[0] ^= 1
				want = "earlier source 2 solid vs later source 1 solid: direct parent does not match the adjacent header"
			}
			old := sixReads74(t, oldLow, oldHigh, observed)
			later := sixReads74(t, newLow, newHigh, observed.Add(time.Second))
			out, err := compare74(t, old, later)
			if out != nil || err == nil || err.Error() != want {
				t.Fatalf("want %q, got report=%+v err=%v", want, out, err)
			}
			t.Log(err)
		})
	}
}

func TestNextHandoverProgressAndBounds74(t *testing.T) {
	h := headerChain74(t)
	far := testHeader(math.MaxInt64, -10*time.Second, 61)
	start := observed
	nextStart := start.Add(9 * time.Nanosecond) // strictly 1ns after earlier finish
	for _, c := range []struct {
		name                    string
		a, b, x, y              *core.BlockHeaderRaw
		firstDelta, secondDelta int64
		commonDelta             int64
		wantGap                 *unobservedRange
	}{
		{"held-not-advanced", h[0], h[2], h[0], h[2], 0, 0, 0, nil},
		{"only-second-advanced", h[0], h[2], h[0], h[5], 0, 3, 0, nil},
		{"overlapping-heights", h[0], h[2], h[1], h[3], 1, 1, 1, nil},
		{"verified-adjacent", h[0], h[2], h[3], h[5], 3, 3, 3, nil},
		{"common-source-changes", h[0], h[2], h[5], h[3], 5, 1, 3, nil},
		{"gap-not-the-earlier-internal-hole", h[0], h[2], h[5], h[5], 5, 3, 5, &unobservedRange{103, 104, 2}},
		{"huge-static-gap", h[0], h[2], far, far, math.MaxInt64 - 100, math.MaxInt64 - 102, math.MaxInt64 - 100,
			&unobservedRange{103, math.MaxInt64 - 1, math.MaxInt64 - 103}},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := sixReads74(t, c.a, c.b, start)
			later := sixReads74(t, c.x, c.y, nextStart)
			out, err := compare74(t, old, later)
			if err != nil || out == nil || out.Ready || out.Schema != "gotron.nile.handover.v1" ||
				out.Mode != "replay-next" || out.Network != "nile" || out.Scope != scope ||
				out.Sources[0].Origin != grid || out.Sources[1].Origin != ex ||
				!out.EarlierBatch.StartedAt.Equal(start) || !out.EarlierBatch.FinishedAt.Equal(start.Add(8*time.Nanosecond)) ||
				!out.LaterBatch.StartedAt.Equal(nextStart) || !out.LaterBatch.FinishedAt.Equal(nextStart.Add(8*time.Nanosecond)) {
				t.Fatalf("unexpected report: %+v err=%v", out, err)
			}
			lowOld, lowNew := c.a, c.x
			if c.b.Number < lowOld.Number {
				lowOld = c.b
			}
			if c.y.Number < lowNew.Number {
				lowNew = c.y
			}
			for i, pair := range [][2]*core.BlockHeaderRaw{
				{c.a, c.x}, {c.b, c.y}, {lowOld, lowNew},
			} {
				check := out.Common
				if i < len(out.Sources) {
					check = out.Sources[i].handoverProgress
				}
				delta := []int64{c.firstDelta, c.secondDelta, c.commonDelta}[i]
				status := "advanced"
				if delta == 0 {
					status = "unchanged"
				}
				for j, side := range []Header{check.Before, check.After} {
					raw := encodedHeader(t, pair[j])
					id, height, ms := checkRawHeader64(t, raw, raw)
					if side.Height != height || side.ID != id || side.TimestampMS != ms {
						t.Errorf("unexpected header %d/%d: %+v", i, j, side)
					}
				}
				if check.Delta != delta || check.Status != status {
					t.Fatalf("wrong progress %+v", check)
				}
			}
			got := out.UnobservedBetweenBatches
			if (got == nil) != (c.wantGap == nil) || got != nil && *got != *c.wantGap {
				t.Fatalf("wrong unobserved interval: %+v want %+v", got, c.wantGap)
			}
			t.Logf("deltas=%d/%d common=%d interval=%+v", c.firstDelta, c.secondDelta, c.commonDelta, got)
		})
	}
}

func TestNextHandoverRecordingFaultsAndRecovery74(t *testing.T) {
	h := headerChain74(t)
	old := sixReads74(t, h[0], h[2], observed)
	later := sixReads74(t, h[3], h[5], observed.Add(time.Second))
	tampered := bytes.Replace(later, []byte(fmt.Sprintf(`"timestamp":%d`, h[3].Timestamp)),
		[]byte(fmt.Sprintf(`"timestamp":%d`, h[3].Timestamp+1)), 1)
	if bytes.Equal(tampered, later) {
		t.Fatal("tampered recording must differ")
	}
	const badOrder = "later recording must start after the earlier recording finished"
	for _, c := range []struct {
		name, want    string
		before, after []byte
	}{
		{"reversed", badOrder, later, old},
		{"overlap-one-nanosecond", badOrder, old, sixReads74(t, h[3], h[5], observed.Add(7*time.Nanosecond))},
		{"touching", badOrder, old, sixReads74(t, h[3], h[5], observed.Add(8*time.Nanosecond))},
		{"later-tamper", "later recording: source 1 solid: declared blockID does not match raw header", old, tampered},
		{"earlier-tamper", "earlier recording: source 1 solid: declared blockID does not match raw header", tampered, later},
		{"summary-not-recording", "later recording: unsupported recording format or scope", old,
			[]byte(`{"format":"gotron.nile.observation.v1","scope":"external_headers_only"}`)},
		{"restore", "", old, later},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ReplayNext(bytes.NewReader(c.before), bytes.NewReader(c.after))
			if c.want == "" {
				if err != nil || got == nil || got.Common.After.Height != 103 {
					t.Fatalf("restore=%+v err=%v", got, err)
				}
				return
			}
			if got != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("report=%+v err=%v, want %q", got, err, c.want)
			}
		})
	}
}
