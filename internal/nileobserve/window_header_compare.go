package nileobserve

import (
	"bytes"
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

const maxCandidateHeader = 4 << 10

var (
	errInvalidCandidateHeader = errors.New("invalid canonical BlockHeaderRaw")
	errNoWindowCommonPoint    = errors.New("candidate height is not a window common point")
	errWindowHeaderConflict   = errors.New("candidate header conflicts with the recorded common point")
	errWindowCommonEvidence   = errors.New("cannot verify the window common-point headers")
)

type windowHeaderComparison struct {
	Schema          string `json:"schema"`
	Mode            string `json:"mode"`
	Network         string `json:"network"`
	Scope           string `json:"scope"`
	Ready           bool   `json:"ready"`
	CommonPoint     string `json:"common_point"`
	Header          Header `json:"header"`
	HistoricalMatch bool   `json:"historical_match"`
}

// CompareWindowHeader compares a canonical native header with both by-height
// replies at a replayed window's before or after common point. A match does
// not establish provenance, signature validity, block execution or finality.
func CompareWindowHeader(window, candidate io.Reader) ([]byte, error) {
	input, proof, err := replayHeaderComparisonWindow(window)
	if err != nil {
		return nil, err
	}
	raw, err := readCandidateHeader(candidate)
	if err != nil {
		return nil, err
	}

	common, point, err := matchWindowCommonHeader(input, proof, raw)
	if err != nil {
		return nil, err
	}

	out, err := json.Marshal(windowHeaderComparison{
		Schema: "gotron.nile.window_header_comparison.v1", Mode: "compare-window-header",
		Network: "nile", Scope: scope, Ready: false, CommonPoint: point, Header: common, HistoricalMatch: true,
	})
	if err != nil {
		return nil, errors.New("cannot encode window header comparison")
	}
	return append(out, '\n'), nil
}

func replayHeaderComparisonWindow(window io.Reader) ([]byte, []byte, error) {
	if nilGapDependency(window) {
		return nil, nil, errors.New("window recording is unavailable")
	}
	input, err := limited(window, maxWindowRecording)
	if err != nil {
		return nil, nil, fmt.Errorf("window recording: %w", err)
	}
	proof, err := ReplayWindow(bytes.NewReader(input))
	if err != nil {
		return nil, nil, err
	}
	return input, proof, nil
}

func matchWindowCommonHeader(input, proof []byte, raw *core.BlockHeaderRaw) (Header, string, error) {
	// ReplayBridge's recomputed endpoints are exactly the two common
	// points. Its interior headers are historical supplements, not points.
	var bridge historicalBridge
	if json.Unmarshal(proof, &bridge) != nil || len(bridge.Headers) < 2 {
		return Header{}, "", errWindowCommonEvidence
	}
	before, after := bridge.Headers[0], bridge.Headers[len(bridge.Headers)-1]
	common, point, batch := before, "before", "earlier_recording"
	switch raw.Number {
	case before.Height:
	case after.Height:
		common, point, batch = after, "after", "later_recording"
	default:
		return Header{}, "", errNoWindowCommonPoint
	}
	id, err := block.IDFromHeaderRaw(raw)
	if err != nil {
		return Header{}, "", errInvalidCandidateHeader
	}
	got := Header{Height: raw.Number, ID: hex.EncodeToString(id),
		Parent: hex.EncodeToString(raw.ParentHash), TimestampMS: raw.Timestamp}
	if got != common {
		return Header{}, "", errWindowHeaderConflict
	}

	// Use the raw by-height rechecks from this same, fully verified input.
	// Do not use either source's solid response or the embedded proof.
	original, err := object(input)
	if err != nil {
		return Header{}, "", errWindowCommonEvidence
	}
	recording, err := object(original[batch])
	if err != nil {
		return Header{}, "", errWindowCommonEvidence
	}
	reads, err := exactWindowArray(recording["reads"], 6)
	if err != nil {
		return Header{}, "", errWindowCommonEvidence
	}
	path := atPath + strconv.FormatInt(common.Height, 10)
	for i, origin := range [...]string{grid, ex} {
		// The final two reads are the individually verified height rechecks.
		row, err := object(reads[4+i])
		if err != nil {
			return Header{}, "", errWindowCommonEvidence
		}
		o, oerr := field[string](row, "origin", false)
		p, perr := field[string](row, "request", false)
		var recorded core.BlockHeaderRaw
		h, herr := parseHeaderInto(row["response"], nil, &recorded)
		if oerr != nil || perr != nil || o != origin || p != path || herr != nil || h != common {
			return Header{}, "", errWindowCommonEvidence
		}
		if !proto.Equal(raw, &recorded) {
			return Header{}, "", errWindowHeaderConflict
		}
	}

	return common, point, nil
}

func readCandidateHeader(r io.Reader) (*core.BlockHeaderRaw, error) {
	if nilGapDependency(r) {
		return nil, errInvalidCandidateHeader
	}
	data, err := limited(r, maxCandidateHeader)
	if err != nil {
		return nil, fmt.Errorf("candidate header: %w", err)
	}
	var raw core.BlockHeaderRaw
	// Require the native header fields, not an enclosing message (which
	// can coincidentally use the same protobuf tag for one of its fields).
	if len(data) == 0 || proto.Unmarshal(data, &raw) != nil || len(raw.ProtoReflect().GetUnknown()) != 0 ||
		!hasCandidateHeaderFields(&raw) {
		return nil, errInvalidCandidateHeader
	}
	// Singular fields, normal field order, minimal varints, and omitted
	// default values must already be in the deterministic native encoding.
	canonical, err := (proto.MarshalOptions{Deterministic: true}).Marshal(&raw)
	if err != nil || !bytes.Equal(canonical, data) {
		return nil, errInvalidCandidateHeader
	}
	return &raw, nil
}

func hasCandidateHeaderFields(raw *core.BlockHeaderRaw) bool {
	return raw != nil && raw.Number >= 0 && len(raw.TxTrieRoot) == block.HashLen &&
		len(raw.ParentHash) == block.HashLen && len(raw.WitnessAddress) != 0
}
