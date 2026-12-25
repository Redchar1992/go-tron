package nileobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"time"
)

const (
	gapRecordingFormat   = "nile-height.v1"
	gapRecordingDeadline = 6 * time.Second
)

// recordHistoricalGap prepares one separately timed two-source supplement.
// It never changes the original recording or treats the supplement as a live
// observation. The injected transport (including its bodies) must honor the
// request context; there is no default transport or caller-selected endpoint.
func recordHistoricalGap(ctx context.Context, original []byte, transport http.RoundTripper, now func() time.Time) ([]byte, error) {
	if nilGapDependency(ctx) || nilGapDependency(transport) || now == nil {
		return nil, errors.New("supplement requires a context, injected transport and clock")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	if len(original) > maxRecording {
		return nil, errors.New("original recording exceeds size limit")
	}
	original = bytes.Clone(original) // Bind both passes to the same original bytes.
	var oldWindow captureWindow
	old, err := replay(bytes.NewReader(original), &oldWindow)
	if err != nil {
		return nil, fmt.Errorf("original recording: %w", err)
	}
	lower, upper := old.Reference[0].Solid, old.Reference[1].Solid
	if lower.Height > upper.Height {
		lower, upper = upper, lower
	}
	// Replay proved positive heights. Use subtraction before adding one.
	if upper.Height-lower.Height != 2 {
		return nil, errors.New("not applicable: original heads do not bound exactly one missing height")
	}
	height := lower.Height + 1
	path := atPath + strconv.FormatInt(height, 10)

	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	start := now().UTC()
	if start.IsZero() || !start.After(oldWindow.FinishedAt) {
		return nil, errors.New("supplement must start after the original recording finished")
	}
	record := headerRecording{Format: gapRecordingFormat, Scope: scope, StartedAt: start}
	var middle Header
	prev := start
	for i, origin := range [...]string{grid, ex} {
		received, err := readGapRecordingResponse(ctx, transport, now, origin+path)
		if err != nil {
			return nil, fmt.Errorf("supplement read %d: %w", i+1, err)
		}
		if received.at.IsZero() || received.at.Before(prev) {
			return nil, fmt.Errorf("supplement read %d: invalid receipt time/order", i+1)
		}
		var recorded recordedHeader
		seen, err := parseHeaderWithRecord(received.body, &recorded)
		if err != nil {
			return nil, fmt.Errorf("supplement read %d: %w", i+1, err)
		}
		if seen.Height != height {
			return nil, fmt.Errorf("supplement read %d: wrong header height", i+1)
		}
		if time.UnixMilli(seen.TimestampMS).After(received.at) {
			return nil, fmt.Errorf("supplement read %d: %w", i+1, errHeaderFuture)
		}
		if i == 0 {
			// Reject contradictions already established by the first source,
			// rather than spending a second request on a broken link.
			if seen.Parent != lower.ID || upper.Parent != seen.ID {
				return nil, errors.New("supplement read 1: parent link conflicts with original recording")
			}
			if seen.TimestampMS <= lower.TimestampMS || seen.TimestampMS >= upper.TimestampMS {
				return nil, errors.New("supplement read 1: historical link timestamps are not strictly increasing")
			}
			middle = seen
		} else if seen != middle {
			return nil, errors.New("supplement sources disagree on the full header")
		}
		prev = received.at
		record.Reads = append(record.Reads, recordedRead{
			Origin: origin, Request: path, ReceivedAt: received.at, Response: recorded,
		})
	}
	record.FinishedAt = now().UTC()
	if record.FinishedAt.IsZero() || record.FinishedAt.Before(prev) {
		return nil, errors.New("invalid supplement finished_at")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, errors.New("cannot encode height supplement")
	}
	if len(data)+1 > maxRecording {
		return nil, errors.New("height supplement exceeds size limit")
	}
	data = append(data, '\n')
	verified, err := ReplayGap(bytes.NewReader(original), bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("supplement validation: %w", err)
	}
	if verified.Ready || !verified.HistoricalLinksVerified || verified.MissingHeight != height {
		return nil, errors.New("supplement did not verify the planned historical link")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	return data, nil
}

func readGapRecordingResponse(ctx context.Context, transport http.RoundTripper, now func() time.Time, target string) (receivedBody, error) {
	ctx, cancel := context.WithTimeout(ctx, gapRecordingDeadline)
	defer cancel()
	if err := gapContextError(ctx); err != nil {
		return receivedBody{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return receivedBody{}, errors.New("invalid HTTP request")
	}
	req.Header.Set("Accept", "application/json")
	// One RoundTrip, not a Client with redirects, cookies or fallbacks.
	res, err := transport.RoundTrip(req)
	if res != nil && res.Body != nil {
		defer res.Body.Close()
	}
	if failed := gapContextError(ctx); failed != nil {
		return receivedBody{}, failed
	}
	switch {
	case isTimeout(err):
		return receivedBody{}, errors.New("HTTP request timed out")
	case err != nil:
		return receivedBody{}, errors.New("HTTP request failed")
	case res == nil || res.Body == nil:
		return receivedBody{}, errors.New("missing HTTP response or body")
	case res.StatusCode != http.StatusOK:
		return receivedBody{}, fmt.Errorf("unexpected HTTP status %d", res.StatusCode)
	}
	// Metadata is optional for a RoundTripper, not an attestation. If it
	// exists, it must not contradict the fixed origin and exact request.
	matches := func(r *http.Request) bool {
		return r.Method == http.MethodGet && r.URL != nil && r.URL.String() == target
	}
	if !matches(req) || (res.Request != nil && !matches(res.Request)) {
		return receivedBody{}, errors.New("unexpected HTTP response source or request")
	}
	if res.ContentLength > maxResponse {
		return receivedBody{}, errors.New("input exceeds size limit")
	}
	body, err := limited(res.Body, maxResponse)
	if failed := gapContextError(ctx); failed != nil {
		return receivedBody{}, failed
	}
	if err != nil {
		return receivedBody{}, err
	}
	if res.ContentLength > 0 && int64(len(body)) != res.ContentLength {
		return receivedBody{}, errors.New("incomplete HTTP response body")
	}
	at := now().UTC()
	if err := gapContextError(ctx); err != nil {
		return receivedBody{}, err
	}
	return receivedBody{body: body, at: at}, nil
}

func gapContextError(ctx context.Context) error {
	err := ctx.Err()
	if err == nil || err == context.DeadlineExceeded {
		return err
	}
	return context.Canceled
}

// Interfaces containing a typed nil are not usable dependencies either.
func nilGapDependency(v any) bool {
	if v == nil {
		return true
	}
	switch x := reflect.ValueOf(v); x.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return x.IsNil()
	default:
		return false
	}
}
