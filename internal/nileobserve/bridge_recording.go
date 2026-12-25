package nileobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

const bridgeRecordingDeadline = 36 * time.Second

type bridgeRecordingBundle struct {
	Schema       string            `json:"schema"`
	Mode         string            `json:"mode"`
	Network      string            `json:"network"`
	Scope        string            `json:"scope"`
	Ready        bool              `json:"ready"`
	Supplements  []json.RawMessage `json:"supplements"`
	Verification json.RawMessage   `json:"verification"`
}

// LiveBridgeRecording explicitly prepares separate external historical
// supplements. It does not read new live heads, run a node, or certify finality.
func LiveBridgeRecording(ctx context.Context, earlierPath, laterPath string) ([]byte, error) {
	if nilGapDependency(ctx) {
		return nil, errors.New("bridge recording requires a context")
	}
	transport := liveTransport()
	defer transport.CloseIdleConnections()
	return recordBridgeFiles(ctx, earlierPath, laterPath, transport, time.Now)
}

func recordBridgeFiles(ctx context.Context, earlierPath, laterPath string, transport http.RoundTripper, now func() time.Time) ([]byte, error) {
	if nilGapDependency(ctx) || nilGapDependency(transport) || now == nil {
		return nil, errors.New("bridge recording requires a context, injected transport and clock")
	}
	ctx, cancel := context.WithTimeout(ctx, bridgeRecordingDeadline)
	defer cancel()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	earlier, err := readGapOriginal(earlierPath)
	if err != nil {
		return nil, fmt.Errorf("earlier recording: %w", err)
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	later, err := readGapOriginal(laterPath)
	if err != nil {
		return nil, fmt.Errorf("later recording: %w", err)
	}
	return recordHistoricalBridge(ctx, earlier, later, transport, now)
}

// recordHistoricalBridge derives at most three missing heights from two
// verified common points. The injected RoundTripper must honor the context.
func recordHistoricalBridge(ctx context.Context, earlier, later []byte, transport http.RoundTripper, now func() time.Time) ([]byte, error) {
	if nilGapDependency(ctx) || nilGapDependency(transport) || now == nil {
		return nil, errors.New("bridge recording requires a context, injected transport and clock")
	}
	ctx, cancel := context.WithTimeout(ctx, bridgeRecordingDeadline)
	defer cancel()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	if len(earlier) > maxRecording || len(later) > maxRecording {
		return nil, errors.New("bridge recording input exceeds size limit")
	}
	earlier, later = bytes.Clone(earlier), bytes.Clone(later)
	handover, err := ReplayNext(bytes.NewReader(earlier), bytes.NewReader(later))
	if err != nil {
		return nil, err
	}
	first, last := handover.Common.Before, handover.Common.After
	if last.Height <= first.Height {
		return nil, errors.New("bridge common height must advance")
	}
	distance := last.Height - first.Height
	if distance > 4 {
		return nil, errors.New("bridge recording exceeds the four-link limit")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}

	supplements := make([]json.RawMessage, 0, int(distance-1))
	readers := make([]io.Reader, 0, int(distance-1))
	previous, after, total := first, handover.LaterBatch.FinishedAt, 0
	for height := first.Height + 1; height < last.Height; height++ {
		if err := gapContextError(ctx); err != nil {
			return nil, err
		}
		start := now().UTC()
		if start.IsZero() || !start.After(after) {
			return nil, errors.New("bridge supplement must start after the preceding recording")
		}
		record := headerRecording{Format: gapRecordingFormat, Scope: scope, StartedAt: start}
		path := atPath + strconv.FormatInt(height, 10)
		var raw [2]core.BlockHeaderRaw
		var middle Header
		prev := start
		for i, origin := range [...]string{grid, ex} {
			received, err := readGapRecordingResponse(ctx, transport, now, origin+path)
			if err != nil {
				return nil, fmt.Errorf("bridge height %d source %d: %w", height, i+1, err)
			}
			if received.at.IsZero() || received.at.Before(prev) {
				return nil, fmt.Errorf("bridge height %d source %d: invalid receipt time/order", height, i+1)
			}
			var recorded recordedHeader
			seen, err := parseHeaderInto(received.body, &recorded, &raw[i])
			if err != nil {
				return nil, fmt.Errorf("bridge height %d source %d: %w", height, i+1, err)
			}
			if seen.Height != height {
				return nil, fmt.Errorf("bridge height %d source %d: wrong header height", height, i+1)
			}
			if time.UnixMilli(seen.TimestampMS).After(received.at) {
				return nil, fmt.Errorf("bridge height %d source %d: %w", height, i+1, errHeaderFuture)
			}
			if i != 0 && (middle != seen || !proto.Equal(&raw[0], &raw[1])) {
				return nil, errors.New("bridge supplement sources disagree on the full header")
			}
			// Reject any contradiction visible from this single response
			// before requesting the second source or the next height.
			if err := checkBridgeRecordingHeader(seen, previous, last, handover.Sources); err != nil {
				return nil, fmt.Errorf("bridge height %d source %d: %w", height, i+1, err)
			}
			if i == 0 {
				middle = seen
			}
			prev = received.at
			record.Reads = append(record.Reads, recordedRead{Origin: origin, Request: path,
				ReceivedAt: received.at, Response: recorded})
		}
		record.FinishedAt = now().UTC()
		if record.FinishedAt.IsZero() || record.FinishedAt.Before(prev) {
			return nil, errors.New("invalid bridge supplement finished_at")
		}
		if err := gapContextError(ctx); err != nil {
			return nil, err
		}
		data, err := json.Marshal(record)
		if err != nil {
			return nil, errors.New("cannot encode bridge supplement")
		}
		if len(data)+1 > maxRecording || total+len(data)+1 > maxRecording {
			return nil, errors.New("bridge supplements exceed size limit")
		}
		data = append(data, '\n')
		total += len(data)
		supplements = append(supplements, json.RawMessage(data))
		readers = append(readers, bytes.NewReader(data))
		previous, after = middle, record.FinishedAt
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	verified, err := ReplayBridge(bytes.NewReader(earlier), bytes.NewReader(later), readers)
	if err != nil {
		return nil, fmt.Errorf("bridge validation: %w", err)
	}
	var check struct {
		Ready    bool  `json:"ready"`
		Links    int64 `json:"links"`
		Verified bool  `json:"historical_links_verified"`
	}
	if json.Unmarshal(verified, &check) != nil || check.Ready || !check.Verified || check.Links != distance {
		return nil, errors.New("bridge validation did not verify the planned links")
	}
	bundle := bridgeRecordingBundle{Schema: "gotron.nile.bridge_recording.v1", Mode: "record-bridge",
		Network: "nile", Scope: scope, Ready: false, Supplements: supplements, Verification: json.RawMessage(verified)}
	out, err := json.Marshal(bundle)
	if err != nil {
		return nil, errors.New("cannot encode bridge recording")
	}
	if len(out)+1 > maxRecording {
		return nil, errors.New("bridge recording exceeds size limit")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func checkBridgeRecordingHeader(seen, previous, last Header, sources [2]handoverSource) error {
	if err := compareVisibleHeaders(previous, seen); err != nil {
		return err
	}
	if err := compareVisibleHeaders(seen, last); err != nil {
		return err
	}
	for i, source := range sources {
		for _, observed := range [...]Header{source.Before, source.After} {
			if err := compareVisibleHeaders(observed, seen); err != nil {
				return fmt.Errorf("observed source %d: %w", i+1, err)
			}
		}
	}
	return nil
}
