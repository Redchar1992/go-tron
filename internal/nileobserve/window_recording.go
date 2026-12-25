package nileobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	windowRecordingDeadline = 108 * time.Second
	maxWindowRecording      = 4 << 20
)

var errWindowCaptureSpan = errors.New("window capture span exceeds recording deadline")

// Check wall-clock instants from the archive, independently of the
// monotonic context deadline used for the actual requests.
func checkWindowCaptureSpan(start, finish time.Time) error {
	if finish.UTC().Sub(start.UTC()) > windowRecordingDeadline {
		return errWindowCaptureSpan
	}
	return nil
}

// verified is the locally recomputed ReplayBridge result, not the window's
// supplied verification. Its capture bounds have already passed replay.
func checkReplayedWindowSpan(verified []byte) error {
	var bridge historicalBridge
	if err := json.Unmarshal(verified, &bridge); err != nil {
		return errors.New("cannot read recomputed window span")
	}
	finish := bridge.LaterBatch.FinishedAt
	if n := len(bridge.Supplements); n > 0 {
		finish = bridge.Supplements[n-1].FinishedAt
	}
	return checkWindowCaptureSpan(bridge.EarlierBatch.StartedAt, finish)
}

type windowRecording struct {
	Schema           string            `json:"schema"`
	Mode             string            `json:"mode"`
	Network          string            `json:"network"`
	Scope            string            `json:"scope"`
	Ready            bool              `json:"ready"`
	EarlierRecording json.RawMessage   `json:"earlier_recording"`
	LaterRecording   json.RawMessage   `json:"later_recording"`
	Supplements      []json.RawMessage `json:"supplements"`
	Verification     json.RawMessage   `json:"verification"`
}

// LiveWindowRecording explicitly records two external observations and their
// bounded historical links. It neither operates a node nor establishes finality.
func LiveWindowRecording(ctx context.Context) ([]byte, error) {
	if nilGapDependency(ctx) {
		return nil, errors.New("window recording requires a context")
	}
	transport := liveTransport()
	defer transport.CloseIdleConnections()
	return recordWindow(ctx, transport, time.Now)
}

// recordWindow performs at most two six-read recordings and six historical
// reads under one deadline. The injected transport must honor request contexts.
func recordWindow(ctx context.Context, transport http.RoundTripper, now func() time.Time) ([]byte, error) {
	if nilGapDependency(ctx) || nilGapDependency(transport) || now == nil {
		return nil, errors.New("window recording requires a context, injected transport and clock")
	}
	ctx, cancel := context.WithTimeout(ctx, windowRecordingDeadline)
	defer cancel()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	// Stop as soon as a sampled instant exceeds the archive budget, without
	// replacing any recorded times or extending any request deadline.
	ctx, stopSpan := context.WithCancelCause(ctx)
	defer stopSpan(nil)
	var started time.Time
	boundedNow := func() time.Time {
		at := now()
		if started.IsZero() {
			started = at
		} else if err := checkWindowCaptureSpan(started, at); err != nil {
			stopSpan(err)
		}
		return at
	}
	stageError := func(stage string, err error) error {
		if context.Cause(ctx) == errWindowCaptureSpan {
			return errWindowCaptureSpan
		}
		return fmt.Errorf("%s: %w", stage, err)
	}
	earlier, err := recordLiveHeaders(ctx, transport, boundedNow)
	if err != nil {
		return nil, stageError("earlier recording", err)
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	later, err := recordLiveHeaders(ctx, transport, boundedNow)
	if err != nil {
		return nil, stageError("later recording", err)
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}

	first, err := Replay(bytes.NewReader(earlier))
	if err != nil {
		return nil, fmt.Errorf("earlier replay: %w", err)
	}
	second, err := Replay(bytes.NewReader(later))
	if err != nil {
		return nil, fmt.Errorf("later replay: %w", err)
	}
	handover, err := ReplayNext(bytes.NewReader(earlier), bytes.NewReader(later))
	if err != nil {
		return nil, fmt.Errorf("window handover: %w", err)
	}
	if first.Ready || second.Ready || first.ComparedHeight != handover.Common.Before.Height ||
		second.ComparedHeight != handover.Common.After.Height {
		return nil, errors.New("window common points do not match the recorded batches")
	}
	for i := range handover.Sources {
		if handover.Sources[i].Origin != first.Reference[i].Provider ||
			handover.Sources[i].Origin != second.Reference[i].Provider ||
			handover.Sources[i].Before != first.Reference[i].Solid ||
			handover.Sources[i].After != second.Reference[i].Solid {
			return nil, errors.New("window sources do not match the recorded batches")
		}
	}
	if handover.Common.Delta < 1 || handover.Common.Delta > 4 {
		return nil, errors.New("window common height must advance between one and four links")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}

	recordedBridge, err := recordHistoricalBridge(ctx, earlier, later, transport, boundedNow)
	if err != nil {
		return nil, stageError("window historical bridge", err)
	}
	var bridge bridgeRecordingBundle
	if json.Unmarshal(recordedBridge, &bridge) != nil || bridge.Mode != "record-bridge" ||
		bridge.Network != "nile" || bridge.Scope != scope || bridge.Ready ||
		len(bridge.Supplements) != int(handover.Common.Delta-1) {
		return nil, errors.New("invalid window historical bridge result")
	}
	readers := make([]io.Reader, len(bridge.Supplements))
	for i, supplement := range bridge.Supplements {
		readers[i] = bytes.NewReader(supplement)
	}
	verified, err := ReplayBridge(bytes.NewReader(earlier), bytes.NewReader(later), readers)
	if err != nil {
		return nil, fmt.Errorf("window bridge replay: %w", err)
	}
	if !bytes.Equal(bytes.TrimSpace(verified), bytes.TrimSpace(bridge.Verification)) {
		return nil, errors.New("window bridge replay does not match the historical result")
	}
	if err := checkReplayedWindowSpan(verified); err != nil {
		return nil, err
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	window := windowRecording{
		Schema: "gotron.nile.recorded_window.v1", Mode: "record-window", Network: "nile",
		Scope: scope, Ready: false, EarlierRecording: json.RawMessage(earlier),
		LaterRecording: json.RawMessage(later), Supplements: bridge.Supplements,
		Verification: json.RawMessage(verified),
	}
	data, err := json.Marshal(window)
	if err != nil {
		return nil, errors.New("cannot encode window recording")
	}
	if len(data)+1 > maxWindowRecording {
		return nil, errors.New("window recording exceeds size limit")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
