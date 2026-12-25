package nileobserve

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const recordingFormat = "nile-headers.v1"

type recordedHeader struct {
	BlockID     string `json:"blockID"`
	BlockHeader struct {
		RawData map[string]json.RawMessage `json:"raw_data"`
	} `json:"block_header"`
}

type recordedRead struct {
	Origin     string         `json:"origin"`
	Request    string         `json:"request"`
	ReceivedAt time.Time      `json:"received_at"`
	Response   recordedHeader `json:"response"`
}

type headerRecording struct {
	Format     string         `json:"format"`
	Scope      string         `json:"scope"`
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt time.Time      `json:"finished_at"`
	Reads      []recordedRead `json:"reads"`
}

// LiveHeaderRecording returns one replayable, header-only JSON document from
// the same six validated reads used by Live. No response body is written to disk.
func LiveHeaderRecording(ctx context.Context) ([]byte, error) {
	transport := liveTransport()
	defer transport.CloseIdleConnections()
	return recordLiveHeaders(ctx, transport, time.Now)
}

func recordLiveHeaders(ctx context.Context, transport http.RoundTripper, now func() time.Time) ([]byte, error) {
	// Keep the same overall budget active until the encoded recording is ready.
	ctx, cancel := context.WithTimeout(ctx, liveDeadline)
	defer cancel()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	record := headerRecording{Format: recordingFormat, Scope: scope}
	if _, err := liveObserved(ctx, transport, now, &record); err != nil {
		return nil, err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, errors.New("cannot encode header recording")
	}
	// Include the final newline in the existing Replay input budget.
	if len(data)+1 > maxRecording {
		return nil, errors.New("header recording exceeds size limit")
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
