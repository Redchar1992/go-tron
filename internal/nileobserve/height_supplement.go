package nileobserve

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

// heightSupplement is a single, later, independently rechecked height.
type heightSupplement struct {
	header Header
	window captureWindow
	reads  [2]gapReceipt
}

// readHeightSupplement is shared by the original gap and bridge replays; it
// never trusts a claimed ID or compares a historical header to the live clock.
func readHeightSupplement(in io.Reader, height int64, after time.Time) (*heightSupplement, error) {
	data, err := limited(in, maxRecording)
	if err != nil {
		return nil, fmt.Errorf("supplement: %w", err)
	}
	m, err := object(data)
	if err != nil {
		return nil, fmt.Errorf("supplement: %w", err)
	}
	f, fe := field[string](m, "format", false)
	s, se := field[string](m, "scope", false)
	if fe != nil || se != nil || f != "nile-height.v1" || s != scope {
		return nil, errors.New("unsupported supplement format or scope")
	}
	start, err := field[time.Time](m, "started_at", false)
	if err != nil || !start.After(after) {
		return nil, errors.New("supplement must start after the original recording finished")
	}
	finish, err := field[time.Time](m, "finished_at", false)
	if err != nil || finish.Before(start) {
		return nil, errors.New("invalid supplement finished_at")
	}
	rows, err := field[[]json.RawMessage](m, "reads", false)
	if err != nil || len(rows) != 2 {
		return nil, errors.New("expected two supplement reads")
	}

	var middle Header
	var raw [2]core.BlockHeaderRaw
	var receipts [2]gapReceipt
	prev, path := start, atPath+strconv.FormatInt(height, 10)
	for i, row := range rows {
		m, err := object(row)
		if err != nil {
			return nil, fmt.Errorf("supplement read %d: %w", i+1, err)
		}
		origin, oe := field[string](m, "origin", false)
		request, pe := field[string](m, "request", false)
		if oe != nil || pe != nil || (origin != grid && origin != ex) || request != path ||
			(i == 1 && origin == receipts[0].Origin) {
			return nil, fmt.Errorf("supplement read %d: invalid or duplicate source/request", i+1)
		}
		at, err := field[time.Time](m, "received_at", false)
		if err != nil || at.Before(prev) || at.After(finish) {
			return nil, fmt.Errorf("supplement read %d: invalid captured read time/order", i+1)
		}
		prev = at
		h, err := parseHeaderInto(m["response"], nil, &raw[i])
		if err != nil {
			return nil, fmt.Errorf("supplement read %d: %w", i+1, err)
		}
		if h.Height != height {
			return nil, fmt.Errorf("supplement read %d: wrong header height", i+1)
		}
		if time.UnixMilli(h.TimestampMS).After(at) {
			return nil, fmt.Errorf("supplement read %d: %w", i+1, errHeaderFuture)
		}
		if i == 0 {
			middle = h
		} else if middle != h || !proto.Equal(&raw[0], &raw[1]) {
			return nil, errors.New("supplement sources disagree on the full header")
		}
		receipts[i] = gapReceipt{Origin: origin, Request: request, ReceivedAt: at}
	}
	return &heightSupplement{header: middle, window: captureWindow{StartedAt: start, FinishedAt: finish}, reads: receipts}, nil
}
