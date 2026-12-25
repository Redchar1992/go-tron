package nileobserve

import (
	"errors"
	"fmt"
	"io"
	"time"
)

type captureWindow struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

type gapReceipt struct {
	Origin     string    `json:"origin"`
	Request    string    `json:"request"`
	ReceivedAt time.Time `json:"received_at"`
}

// HistoricalGap reports two separately recorded batches and verifies only the
// header links. It is not an observation or a claim of synchronization.
type HistoricalGap struct {
	Schema                  string `json:"schema"`
	Network                 string `json:"network"`
	Mode                    string `json:"mode"`
	Scope                   string `json:"scope"`
	Ready                   bool   `json:"ready"`
	MissingHeight           int64  `json:"missing_height"`
	LaterHeader             Header `json:"later_header"`
	HistoricalLinksVerified bool   `json:"historical_links_verified"`
	OriginalBatch           struct {
		captureWindow
		Reference [2]reference `json:"reference"`
	} `json:"original_batch"`
	LaterBatch struct {
		captureWindow
		Reads [2]gapReceipt `json:"reads"`
	} `json:"later_batch"`
}

// ReplayGap verifies a single missing height using a later, two-source capture.
// It never contacts an endpoint and does not modify the original replay.
func ReplayGap(original, later io.Reader) (*HistoricalGap, error) {
	var oldWindow captureWindow
	old, err := replay(original, &oldWindow)
	if err != nil {
		return nil, fmt.Errorf("original recording: %w", err)
	}
	lower, upper := old.Reference[0].Solid, old.Reference[1].Solid
	if lower.Height > upper.Height {
		lower, upper = upper, lower
	}
	// Both validated heights are positive and sorted: subtraction is safe,
	// and lower+1 is safe after the difference check.
	if upper.Height-lower.Height != 2 {
		return nil, errors.New("not applicable: original heads do not bound exactly one missing height")
	}
	height := lower.Height + 1

	parsed, err := readHeightSupplement(later, height, oldWindow.FinishedAt)
	if err != nil {
		return nil, err
	}
	middle := parsed.header
	if middle.Parent != lower.ID {
		return nil, errors.New("supplement parent does not match the original lower header")
	}
	if upper.Parent != middle.ID {
		return nil, errors.New("original upper parent does not match the supplement header")
	}
	if middle.TimestampMS <= lower.TimestampMS || middle.TimestampMS >= upper.TimestampMS {
		return nil, errors.New("historical link timestamps are not strictly increasing")
	}

	out := &HistoricalGap{
		Schema: "gotron.nile.historical_gap.v1", Network: "nile", Mode: "replay-gap", Scope: scope,
		Ready: false, MissingHeight: height, LaterHeader: middle, HistoricalLinksVerified: true,
	}
	out.OriginalBatch.captureWindow = oldWindow
	out.OriginalBatch.Reference = old.Reference
	out.LaterBatch.captureWindow = parsed.window
	out.LaterBatch.Reads = parsed.reads
	return out, nil
}
