package nileobserve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"
)

// LiveGapRecording prepares a separate two-source, single-height supplement
// for an earlier six-read recording. It does not replay or record live heads
// again, write files, or certify synchronization.
func LiveGapRecording(ctx context.Context, path string) ([]byte, error) {
	transport := liveTransport()
	defer transport.CloseIdleConnections()
	return recordGapFile(ctx, path, transport, time.Now)
}

func recordGapFile(ctx context.Context, path string, transport http.RoundTripper, now func() time.Time) ([]byte, error) {
	if nilGapDependency(ctx) {
		return nil, errors.New("supplement requires a context")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	original, err := readGapOriginal(path)
	if err != nil {
		return nil, err
	}
	return recordHistoricalGap(ctx, original, transport, now)
}

func readGapOriginal(path string) ([]byte, error) {
	// Reject nonregular paths before opening, then check the opened file
	// itself. Do not include any caller-supplied path in a public error.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("supplement requires a readable regular recording")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open original recording")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("supplement requires a readable regular recording")
	}
	if opened.Size() > maxRecording {
		return nil, errors.New("original recording exceeds size limit")
	}
	data, err := limited(f, maxRecording)
	if err != nil {
		return nil, fmt.Errorf("original recording: %w", err)
	}
	return data, nil
}
