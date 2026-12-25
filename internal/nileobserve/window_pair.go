package nileobserve

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

type windowPairGap struct {
	MissingDualSourceRanges []unobservedRange `json:"missing_dual_source_ranges"`
	MissingDualSourceCount  int64             `json:"missing_dual_source_count"`
	SingleSourceHeights     []int64           `json:"single_source_heights"`
	UnseenRanges            []unobservedRange `json:"unseen_ranges"`
	UnseenCount             int64             `json:"unseen_count"`
}

type windowPairReplay struct {
	Schema        string            `json:"schema"`
	Mode          string            `json:"mode"`
	Network       string            `json:"network"`
	Scope         string            `json:"scope"`
	Ready         bool              `json:"ready"`
	EarlierWindow captureWindow     `json:"earlier_window"`
	LaterWindow   captureWindow     `json:"later_window"`
	Sources       [2]handoverSource `json:"sources"`
	Common        handoverProgress  `json:"common"`
	Gap           windowPairGap     `json:"gap"`
}

// ReplayWindowPair verifies two recorded windows independently before
// comparing their historical observations. It does not fill any gap, infer
// ancestry across missing headers or attest to origin, sync or finality.
func ReplayWindowPair(earlier, later io.Reader) ([]byte, error) {
	first, err := replayWindowPairInput("earlier", earlier)
	if err != nil {
		return nil, err
	}
	second, err := replayWindowPairInput("later", later)
	if err != nil {
		return nil, err
	}

	out := windowPairReplay{
		Schema: "gotron.nile.window_pair.v1", Mode: "replay-window-pair",
		Network: "nile", Scope: scope, Ready: false,
		EarlierWindow: windowPairCapture(first), LaterWindow: windowPairCapture(second),
	}
	if !out.LaterWindow.StartedAt.After(out.EarlierWindow.FinishedAt) {
		return nil, errors.New("later window must start after the complete earlier window finished")
	}
	for i, source := range first.Sources {
		p, err := compareProgress(source.After, second.Sources[i].Before)
		if err != nil {
			return nil, fmt.Errorf("source %d across windows: %w", i+1, err)
		}
		out.Sources[i] = handoverSource{Origin: source.Origin, handoverProgress: p}
	}
	out.Common, err = compareProgress(first.Headers[len(first.Headers)-1], second.Headers[0])
	if err != nil {
		return nil, fmt.Errorf("common point across windows: %w", err)
	}

	old, next := windowPairVisible(first), windowPairVisible(second)
	for _, a := range old {
		for _, b := range next {
			if err := compareVisibleHeaders(a.header, b.header); err != nil {
				return nil, fmt.Errorf("earlier window height %d vs later window height %d: %w", a.header.Height, b.header.Height, err)
			}
		}
	}
	out.Gap = windowPairGaps(out.Common.Before.Height, out.Common.After.Height, old, next)
	data, err := json.Marshal(out)
	if err != nil {
		return nil, errors.New("cannot encode window pair result")
	}
	if len(data) >= maxRecording { // leave room for the final newline
		return nil, errors.New("window pair result exceeds size limit")
	}
	return append(data, '\n'), nil
}

func replayWindowPairInput(name string, input io.Reader) (historicalBridge, error) {
	var bridge historicalBridge
	data, err := ReplayWindow(input)
	if err != nil {
		return bridge, fmt.Errorf("%s window: %w", name, err)
	}
	if err := json.Unmarshal(data, &bridge); err != nil || len(bridge.Headers) < 2 {
		return historicalBridge{}, fmt.Errorf("%s window: invalid recomputed bridge", name)
	}
	return bridge, nil
}

func windowPairCapture(b historicalBridge) captureWindow {
	finish := b.LaterBatch.FinishedAt
	if n := len(b.Supplements); n != 0 {
		finish = b.Supplements[n-1].FinishedAt
	}
	return captureWindow{StartedAt: b.EarlierBatch.StartedAt, FinishedAt: finish}
}

const windowPairBothSources uint8 = 3

type windowPairHead struct {
	header  Header
	sources uint8
}

func windowPairVisible(b historicalBridge) []windowPairHead {
	out := make([]windowPairHead, 0, len(b.Headers)+2*len(b.Sources))
	// Headers consists of the two common points and the separately
	// two-source-checked supplements. The source solids may be higher.
	for _, h := range b.Headers {
		out = append(out, windowPairHead{h, windowPairBothSources})
	}
	for i, s := range b.Sources {
		bit := uint8(1 << i)
		out = append(out, windowPairHead{s.Before, bit}, windowPairHead{s.After, bit})
	}
	return out
}

func windowPairGaps(before, after int64, captures ...[]windowPairHead) windowPairGap {
	gap := windowPairGap{
		MissingDualSourceRanges: []unobservedRange{},
		SingleSourceHeights:     []int64{},
		UnseenRanges:            []unobservedRange{},
	}
	// The validated boundary heights are positive and nondecreasing.
	// Do not increment the boundary unless there is an open interval.
	if after-before <= 1 {
		return gap
	}
	masks := make(map[int64]uint8)
	for _, window := range captures {
		for _, seen := range window {
			h := seen.header.Height
			if before < h && h < after {
				masks[h] |= seen.sources
			}
		}
	}
	heights := make([]int64, 0, len(masks))
	for h := range masks {
		heights = append(heights, h)
	}
	slices.Sort(heights)
	dual := make([]int64, 0, len(heights))
	for _, h := range heights {
		if masks[h] == windowPairBothSources {
			dual = append(dual, h)
		} else {
			gap.SingleSourceHeights = append(gap.SingleSourceHeights, h)
		}
	}
	gap.MissingDualSourceRanges, gap.MissingDualSourceCount = windowPairRangesExcept(before+1, after-1, dual)
	gap.UnseenRanges, gap.UnseenCount = windowPairRangesExcept(before+1, after-1, heights)
	return gap
}

// skip is sorted, unique, and within the interval. The interval is
// strictly between two valid heights, so no cursor or count can wrap.
func windowPairRangesExcept(first, last int64, skip []int64) ([]unobservedRange, int64) {
	ranges := make([]unobservedRange, 0, len(skip)+1)
	var count int64
	for _, h := range skip {
		if first < h {
			n := h - first
			ranges = append(ranges, unobservedRange{First: first, Last: h - 1, Count: n})
			count += n
		}
		first = h + 1
	}
	if first <= last {
		n := last - first + 1
		ranges = append(ranges, unobservedRange{First: first, Last: last, Count: n})
		count += n
	}
	return ranges, count
}
