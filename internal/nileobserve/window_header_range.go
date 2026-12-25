package nileobserve

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

var (
	errRangeWindow            = errors.New("cannot verify window for header range")
	errRangeCount             = errors.New("candidate count does not match window header range")
	errRangeCandidateRead     = errors.New("cannot read candidate header within the size limit")
	errRangeCandidateHeight   = errors.New("candidate height does not match the expected position")
	errRangeCandidateParent   = errors.New("candidate parent does not match the previous header")
	errRangeCandidateTime     = errors.New("candidate timestamp does not increase")
	errRangeCandidateConflict = errors.New("candidate differs from the recorded header")
)

type windowHeaderRangeEntry struct {
	Role   string `json:"role"`
	Header Header `json:"header"`
}

type windowHeaderRangeComparison struct {
	Schema          string                   `json:"schema"`
	Mode            string                   `json:"mode"`
	Network         string                   `json:"network"`
	Scope           string                   `json:"scope"`
	Ready           bool                     `json:"ready"`
	Links           int64                    `json:"links"`
	Headers         []windowHeaderRangeEntry `json:"headers"`
	HistoricalMatch bool                     `json:"historical_match"`
}

// CompareWindowHeaderRange checks the ordered native header at every height of
// a replayed window, including both common points and all supplements. It is
// an offline historical comparison, not proof of provenance, execution or finality.
func CompareWindowHeaderRange(window io.Reader, candidates []io.Reader) ([]byte, error) {
	input, proof, err := replayHeaderComparisonWindow(window)
	if err != nil {
		return nil, errRangeWindow
	}
	var bridge historicalBridge
	if json.Unmarshal(proof, &bridge) != nil {
		return nil, errRangeWindow
	}
	n := len(bridge.Headers)
	if n < 2 || n > 5 || bridge.Links != int64(n-1) || len(bridge.Supplements) != n-2 {
		return nil, errRangeWindow
	}
	if len(candidates) != n {
		return nil, fmt.Errorf("%w: expected %d, got %d", errRangeCount, n, len(candidates))
	}
	var supplements []json.RawMessage
	if n > 2 {
		original, err := object(input)
		if err != nil {
			return nil, errRangeWindow
		}
		supplements, err = exactWindowArray(original["supplements"], n-2)
		if err != nil {
			return nil, errRangeWindow
		}
	}
	out := windowHeaderRangeComparison{
		Schema: "gotron.nile.window_header_range.v1", Mode: "compare-window-header-range",
		Network: "nile", Scope: scope, Ready: false, Links: bridge.Links,
		Headers: make([]windowHeaderRangeEntry, n), HistoricalMatch: true,
	}
	var previous Header
	for i, reader := range candidates {
		want := bridge.Headers[i]
		fail := func(err error) ([]byte, error) {
			return nil, fmt.Errorf("candidate %d (expected height %d): %w", i+1, want.Height, err)
		}
		raw, err := readCandidateHeader(reader)
		if errors.Is(err, errInvalidCandidateHeader) {
			return fail(errInvalidCandidateHeader)
		}
		if err != nil {
			return fail(errRangeCandidateRead)
		}
		if raw.Number != want.Height {
			return fail(errRangeCandidateHeight)
		}
		parent := hex.EncodeToString(raw.ParentHash)
		if i > 0 {
			if parent != previous.ID {
				return fail(errRangeCandidateParent)
			}
			if raw.Timestamp <= previous.TimestampMS {
				return fail(errRangeCandidateTime)
			}
		}
		role := "supplement"
		switch i {
		case 0, n - 1:
			role = "before"
			if i != 0 {
				role = "after"
			}
			got, point, err := matchWindowCommonHeader(input, proof, raw)
			if errors.Is(err, errWindowHeaderConflict) {
				return fail(errRangeCandidateConflict)
			}
			if err != nil || point != role || got != want {
				return nil, errRangeWindow
			}
		default:
			id, err := block.IDFromHeaderRaw(raw)
			if err != nil {
				return fail(errInvalidCandidateHeader)
			}
			if (Header{Height: raw.Number, ID: hex.EncodeToString(id), Parent: parent, TimestampMS: raw.Timestamp}) != want {
				return fail(errRangeCandidateConflict)
			}
			if err := matchRangeSupplement(supplements[i-1], want, raw); err != nil {
				if errors.Is(err, errRangeCandidateConflict) {
					return fail(errRangeCandidateConflict)
				}
				return nil, errRangeWindow
			}
		}
		out.Headers[i] = windowHeaderRangeEntry{Role: role, Header: want}
		previous = want
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, errors.New("cannot encode window header range comparison")
	}
	return append(data, '\n'), nil
}

// Compare the complete native fields against both by-height responses in the
// original, replay-checked supplement. The bridge's summaries are not the
// response bytes, and an individual source's solid head cannot stand in here.
func matchRangeSupplement(input []byte, want Header, candidate *core.BlockHeaderRaw) error {
	m, err := object(input)
	if err != nil {
		return errRangeWindow
	}
	rows, err := exactWindowArray(m["reads"], 2)
	if err != nil {
		return errRangeWindow
	}
	path := atPath + strconv.FormatInt(want.Height, 10)
	for i, origin := range [...]string{grid, ex} {
		row, err := object(rows[i])
		if err != nil {
			return errRangeWindow
		}
		o, oerr := field[string](row, "origin", false)
		p, perr := field[string](row, "request", false)
		var raw core.BlockHeaderRaw
		h, herr := parseHeaderInto(row["response"], nil, &raw)
		if oerr != nil || perr != nil || herr != nil || o != origin || p != path || h != want {
			return errRangeWindow
		}
		if !proto.Equal(candidate, &raw) {
			return errRangeCandidateConflict
		}
	}
	return nil
}
