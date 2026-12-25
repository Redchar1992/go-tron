package nileobserve

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

const ageLimitNS116 = int64(180_000_000_000)

var ageInputs116 = flag.String("g116-age-inputs", "", "R01 window|R01 bridge|R03 window|R03 bridge")

type windowAges116 struct {
	ages [2][4]int64
	span time.Duration
}

func windowAgeEvidence116(t *testing.T, doc windowRecording) windowAges116 {
	t.Helper()
	var m windowAges116
	var start, finish time.Time
	for i, raw := range [...]json.RawMessage{doc.EarlierRecording, doc.LaterRecording} {
		cap := captureTime106(t, raw)
		if i == 0 {
			start = cap.StartedAt
		}
		finish = cap.FinishedAt
		if len(cap.Reads) != 6 {
			t.Fatal("expected six raw observations per batch")
		}
		for j, read := range [...]int{1, 3, 4, 5} {
			var timestampMS int64
			if json.Unmarshal(cap.Reads[read].Response.BlockHeader.RawData["timestamp"], &timestampMS) != nil || timestampMS <= 0 {
				t.Fatal("missing native timestamp")
			}
			m.ages[i][j] = finish.UnixNano() - timestampMS*1_000_000
		}
	}
	if n := len(doc.Supplements); n != 0 {
		finish = captureTime106(t, doc.Supplements[n-1]).FinishedAt
	}
	m.span = finish.Sub(start)
	return m
}

func shiftedAgeWindow116(t *testing.T, original []byte, shift time.Duration, zone *time.Location) windowRecording {
	t.Helper()
	doc := windowValue106(t, original)
	move := func(raw json.RawMessage) json.RawMessage {
		a := captureTime106(t, raw)
		shifted := shiftCapture106(t, raw, a.FinishedAt.Add(shift).In(zone))
		b := captureTime106(t, shifted)
		if b.StartedAt.Sub(a.StartedAt) != shift || b.FinishedAt.Sub(a.FinishedAt) != shift ||
			a.Format != b.Format || a.Scope != b.Scope || len(a.Reads) != len(b.Reads) {
			t.Fatal("capture was not translated as a whole")
		}
		for i, r := range a.Reads {
			s := b.Reads[i]
			if s.ReceivedAt.Sub(r.ReceivedAt) != shift || s.Origin != r.Origin || s.Request != r.Request ||
				!bytes.Equal(marshal58(t, s.Response), marshal58(t, r.Response)) {
				t.Fatalf("translated capture changed the head, request, order, or relative receipt time at read %d", i+1)
			}
		}
		return shifted
	}
	doc.EarlierRecording = move(doc.EarlierRecording)
	doc.LaterRecording = move(doc.LaterRecording)
	for i := range doc.Supplements {
		doc.Supplements[i] = move(doc.Supplements[i])
	}
	doc.Verification = recomputeWindowProof106(t, doc)
	return doc
}

func checkAgeProof116(t *testing.T, original, shifted []byte) {
	t.Helper()
	var old, next historicalBridge
	if json.Unmarshal(original, &old) != nil || json.Unmarshal(shifted, &next) != nil ||
		!slices.Equal(old.Headers, next.Headers) || old.Sources != next.Sources || old.Links != next.Links ||
		next.Mode != "replay-bridge" || next.Scope != "external_headers_only" || next.Ready || !next.HistoricalLinksVerified {
		t.Fatal("independent bridge rejected the translation's historical contract")
	}
}

type ageCompare116 struct {
	name string
	run  func(io.Reader, io.Reader) ([]byte, error)
}

var ageComparisons116 = [...]ageCompare116{{"header", CompareWindowHeader}, {"block", CompareWindowBlock}}

func checkAgeComparisonOrder116(t *testing.T, input []byte, diagnostic string) {
	t.Helper()
	for _, c := range ageComparisons116 {
		reads := 0
		candidate := readerFunc107(func([]byte) (int, error) {
			reads++
			return 0, errors.New("unexpected candidate read")
		})
		got, err := c.run(bytes.NewReader(input), candidate)
		t.Logf("comparison=%s candidate_reads=%d result_bytes=%d err=%v", c.name, reads, len(got), err)
		if got != nil || err == nil || err.Error() != diagnostic || reads != 0 {
			t.Errorf("stale window must fail %s comparison before the candidate", c.name)
		}
	}
}

func checkWindowAgeEdges116(t *testing.T, original, expected []byte, ages windowAges116, atLimit time.Duration, batch string) {
	t.Helper()
	if proof := recomputeWindowProof106(t, windowValue106(t, original)); !bytes.Equal(proof, expected) {
		t.Fatal("unshifted independent bridge differs from the original expected bytes")
	}
	if got, err := ReplayWindow(bytes.NewReader(original)); err != nil || !bytes.Equal(got, expected) {
		t.Fatalf("original window did not replay to the expected bridge: %v", err)
	}
	t.Logf("original bridge=%d bytes SHA-256=%x ages_ns=%v span_ns=%d", len(expected), sha256.Sum256(expected), ages.ages, ages.span.Nanoseconds())
	pin := sha256.Sum256(original)
	for _, c := range []struct {
		name  string
		delta time.Duration
		zone  *time.Location
	}{
		{"minus-1ns", -time.Nanosecond, time.UTC},
		{"exact", 0, time.UTC},
		{"exact-zone", 0, time.FixedZone("G116", (5*60+30)*60)},
		{"plus-1ns", time.Nanosecond, time.UTC},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				got, err := ReplayWindow(bytes.NewReader(original))
				if err != nil || !bytes.Equal(got, expected) || sha256.Sum256(original) != pin {
					t.Errorf("unchanged original failed after the variant: %v", err)
				} else {
					t.Log("original bytes unchanged; original bridge restored")
				}
			}()
			shift := atLimit + c.delta
			doc := shiftedAgeWindow116(t, original, shift, c.zone)
			checkAgeProof116(t, expected, doc.Verification)
			seen := windowAgeEvidence116(t, doc)
			want := ages
			for i := range want.ages {
				for j := range want.ages[i] {
					want.ages[i][j] += shift.Nanoseconds()
				}
			}
			if seen != want {
				t.Fatalf("age/span difference from the independent clock expectation: got %+v want %+v", seen, want)
			}
			first := slices.Max(seen.ages[0][:])
			second := slices.Max(seen.ages[1][:])
			stale := ""
			if first > ageLimitNS116 {
				stale = "earlier_recording"
			} else if second > ageLimitNS116 {
				stale = "later_recording"
			}
			if (c.delta > 0 && (stale != batch || (first > ageLimitNS116 && second > ageLimitNS116))) ||
				(c.delta <= 0 && (stale != "" || max(first, second) != ageLimitNS116+c.delta.Nanoseconds())) {
				t.Fatalf("wrong batch/limit isolation at %s: %s (%d, %d)", c.name, stale, first, second)
			}
			t.Logf("shift_ns=%d zone=%s earlier_finished=%s later_finished=%s ages_ns=%v limit_ns=%d span_ns=%d historical_bridge_bytes=%d",
				shift.Nanoseconds(), c.zone, captureTime106(t, doc.EarlierRecording).FinishedAt.Format(time.RFC3339Nano),
				captureTime106(t, doc.LaterRecording).FinishedAt.Format(time.RFC3339Nano), seen.ages, ageLimitNS116, seen.span.Nanoseconds(), len(doc.Verification))
			input := marshal58(t, doc)
			got, err := ReplayWindow(bytes.NewReader(input))
			t.Logf("window replay bytes=%d equal_historical_bridge=%t err=%v", len(got), bytes.Equal(got, doc.Verification), err)
			if stale == "" {
				if err != nil || !bytes.Equal(got, doc.Verification) {
					t.Fatalf("within-limit window must return the independent result: %v", err)
				}
				return
			}
			wantError := stale + ": header is stale"
			if got != nil || err == nil || err.Error() != wantError {
				t.Errorf("expected %q and zero window output; got %d bytes, err=%v", wantError, len(got), err)
				return
			}
			checkAgeComparisonOrder116(t, input, wantError)
		})
	}
}

func TestReplayWindowAge116(t *testing.T) {
	supplied := false
	flag.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "g116-age-inputs" })
	if supplied {
		paths := strings.Split(*ageInputs116, "|")
		if len(paths) != 4 || slices.Contains(paths, "") {
			t.Fatal("expected all four pinned G116 files in R01 window|bridge, R03 window|bridge order")
		}
		for i, c := range []struct {
			name, windowSHA, bridgeSHA, batch string
			atLimit                           time.Duration
			ages                              windowAges116
		}{
			{
				"R01", "485d80905f73ee57dcafc9770d2ef8b723b478308947d5ccebd1f527ce927427", "f8bb9c183e157df2df24f8fd30b77690514cfe1d410e4d901a4bfa9b88c46e5e",
				"earlier_recording", 115_268_466_000,
				windowAges116{[2][4]int64{{64_731_534_000, 58_731_534_000, 64_731_534_000, 64_731_534_000}, {64_027_859_000, 58_027_859_000, 64_027_859_000, 64_027_859_000}}, 12_164_782_000},
			},
			{
				"R03", "73649ffb4bea76cf7de205ff4f590f3f1b3ffa3a283b49dfb1b07fef989d52da", "563452d09d5617d8174ea3d825774127acc61d543dc487040cdfc83633372f76",
				"later_recording", 114_968_285_000,
				windowAges116{[2][4]int64{{62_788_317_000, 56_788_317_000, 62_788_317_000, 62_788_317_000}, {65_031_715_000, 59_031_715_000, 65_031_715_000, 65_031_715_000}}, 10_991_474_000},
			},
		} {
			t.Run(c.name, func(t *testing.T) {
				window := readPinned65(t, paths[2*i], c.windowSHA)
				bridge := readPinned65(t, paths[2*i+1], c.bridgeSHA)
				if got := windowAgeEvidence116(t, windowValue106(t, window)); got != c.ages {
					t.Fatalf("archive clock evidence differs from frozen controller values: got %+v want %+v", got, c.ages)
				}
				checkWindowAgeEdges116(t, window, bridge, c.ages, c.atLimit, c.batch)
			})
		}
	}
	t.Run("synthetic", func(t *testing.T) {
		window, empty, _, _ := syntheticBlockWindow108(t)
		original := windowValue106(t, window)
		bridge := recomputeWindowProof106(t, original)
		ages := windowAgeEvidence116(t, original)
		first, second := slices.Max(ages.ages[0][:]), slices.Max(ages.ages[1][:])
		if first == second {
			t.Fatal("synthetic fixture needs a distinct oldest batch")
		}
		batch := "earlier_recording"
		if second > first {
			batch = "later_recording"
		}
		atLimit := time.Duration(ageLimitNS116 - max(first, second))
		checkWindowAgeEdges116(t, window, bridge, ages, atLimit, batch)
		t.Run("comparison-recovery", func(t *testing.T) {
			wires := [...][]byte{nativeHeader107(t, empty.GetBlockHeader().GetRawData()), nativeHeader107(t, empty)}
			var expected [2][]byte
			for i, c := range ageComparisons116 {
				var err error
				expected[i], err = c.run(bytes.NewReader(window), bytes.NewReader(wires[i]))
				if err != nil || len(expected[i]) == 0 {
					t.Fatalf("original %s comparison could not succeed: %v", c.name, err)
				}
			}
			stale := shiftedAgeWindow116(t, window, atLimit+time.Nanosecond, time.UTC)
			checkAgeComparisonOrder116(t, marshal58(t, stale), batch+": header is stale")
			for i, c := range ageComparisons116 {
				got, err := c.run(bytes.NewReader(window), bytes.NewReader(wires[i]))
				if err != nil || !bytes.Equal(got, expected[i]) {
					t.Errorf("original %s comparison was not restored byte-for-byte: %v", c.name, err)
				}
			}
		})
		t.Run("old-error-priority", func(t *testing.T) {
			doc := shiftedAgeWindow116(t, window, atLimit+time.Nanosecond, time.UTC)
			doc.Verification = json.RawMessage("{}")
			got, err := ReplayWindow(bytes.NewReader(marshal58(t, doc)))
			requireWindowError106(t, got, err, "window verification does not match the recomputed bridge")
			start := captureTime106(t, doc.EarlierRecording).StartedAt
			last := len(doc.Supplements) - 1
			doc.Supplements[last] = shiftCapture106(t, doc.Supplements[last], start.Add(108*time.Second+time.Nanosecond))
			doc.Verification = recomputeWindowProof106(t, doc)
			got, err = ReplayWindow(bytes.NewReader(marshal58(t, doc)))
			requireWindowError106(t, got, err, windowSpanDiagnostic106)
		})
	})
}
