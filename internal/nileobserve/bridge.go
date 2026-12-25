package nileobserve

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const maxHistoricalBridgeLinks int64 = 16

type bridgeSupplement struct {
	Header Header `json:"header"`
	captureWindow
	Reads [2]gapReceipt `json:"reads"`
}

// historicalBridge is a separate historical check, not a new observation or
// a statement that a local node has run or finalized the linked blocks.
type historicalBridge struct {
	Schema                  string             `json:"schema"`
	Mode                    string             `json:"mode"`
	Network                 string             `json:"network"`
	Scope                   string             `json:"scope"`
	Ready                   bool               `json:"ready"`
	EarlierBatch            captureWindow      `json:"earlier_batch"`
	LaterBatch              captureWindow      `json:"later_batch"`
	Sources                 [2]handoverSource  `json:"sources"`
	Headers                 []Header           `json:"headers"`
	Links                   int64              `json:"links"`
	Supplements             []bridgeSupplement `json:"supplements"`
	HistoricalLinksVerified bool               `json:"historical_links_verified"`
}

// ReplayBridge verifies two recorded common points and separately collected,
// ordered two-source intermediate headers. It never performs network reads.
// No individual source's higher solid is treated as a two-source observation.
func ReplayBridge(earlier, later io.Reader, supplements []io.Reader) ([]byte, error) {
	if earlier == nil || later == nil {
		return nil, errors.New("both recorded batches are required")
	}
	if len(supplements) > int(maxHistoricalBridgeLinks-1) {
		return nil, errors.New("bridge exceeds the supplement limit")
	}
	for _, r := range supplements {
		if r == nil {
			return nil, errors.New("bridge supplement is unavailable")
		}
	}
	handover, err := ReplayNext(earlier, later)
	if err != nil {
		return nil, err
	}
	first, last := handover.Common.Before, handover.Common.After
	// Both headers have already been validated at positive int64 heights.
	if last.Height <= first.Height {
		return nil, errors.New("bridge common height must advance")
	}
	distance := last.Height - first.Height
	if distance > maxHistoricalBridgeLinks {
		return nil, errors.New("bridge exceeds the link limit")
	}
	if int64(len(supplements)) != distance-1 {
		return nil, errors.New("bridge supplement count does not match the open interval")
	}

	result := historicalBridge{
		Schema: "gotron.nile.historical_bridge.v1", Mode: "replay-bridge", Network: "nile", Scope: scope,
		Ready: false, EarlierBatch: handover.EarlierBatch, LaterBatch: handover.LaterBatch,
		Sources: handover.Sources, Links: distance,
		Headers: make([]Header, 0, int(distance)+1), Supplements: make([]bridgeSupplement, 0, len(supplements)),
	}
	result.Headers = append(result.Headers, first)
	previous := first
	after := handover.LaterBatch.FinishedAt
	for i, input := range supplements {
		height := first.Height + int64(i) + 1 // bounded above by the checked last height
		mid, err := readHeightSupplement(input, height, after)
		if err != nil {
			return nil, fmt.Errorf("bridge supplement %d: %w", i+1, err)
		}
		// Check every already observed solid, including a higher single-source
		// head in either original capture. Equality needs the full same ID.
		for j, source := range handover.Sources {
			for _, observed := range [...]Header{source.Before, source.After} {
				if err := compareVisibleHeaders(observed, mid.header); err != nil {
					return nil, fmt.Errorf("bridge supplement %d vs observed source %d: %w", i+1, j+1, err)
				}
			}
		}
		if err := compareVisibleHeaders(previous, mid.header); err != nil {
			return nil, fmt.Errorf("bridge link %d: %w", i+1, err)
		}
		result.Headers = append(result.Headers, mid.header)
		result.Supplements = append(result.Supplements, bridgeSupplement{
			Header: mid.header, captureWindow: mid.window, Reads: mid.reads,
		})
		previous, after = mid.header, mid.window.FinishedAt
	}
	if err := compareVisibleHeaders(previous, last); err != nil {
		return nil, fmt.Errorf("bridge final link: %w", err)
	}
	result.Headers = append(result.Headers, last)
	result.HistoricalLinksVerified = true
	data, err := json.Marshal(result)
	if err != nil {
		return nil, errors.New("cannot encode historical bridge result")
	}
	if len(data)+1 > maxRecording {
		return nil, errors.New("historical bridge result exceeds size limit")
	}
	return append(data, '\n'), nil
}
