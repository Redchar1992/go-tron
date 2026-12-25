package nileobserve

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// ReplayWindow replays the captured headers in a local recorded window and
// returns the recomputed replay-bridge document. This only checks internal
// consistency: it cannot attest to origin, live state, sync or finality.
func ReplayWindow(r io.Reader) ([]byte, error) {
	if nilGapDependency(r) {
		return nil, errors.New("window recording is unavailable")
	}
	data, err := limited(r, maxWindowRecording)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, errors.New("window recording is not valid UTF-8")
	}
	m, err := exactWindowObject(data, "schema", "mode", "network", "scope", "ready",
		"earlier_recording", "later_recording", "supplements", "verification")
	if err != nil {
		return nil, fmt.Errorf("window recording: %w", err)
	}
	for _, tag := range [...]struct{ key, want string }{
		{"schema", "gotron.nile.recorded_window.v1"}, {"mode", "record-window"},
		{"network", "nile"}, {"scope", scope},
	} {
		if got, err := field[string](m, tag.key, false); err != nil || got != tag.want {
			return nil, fmt.Errorf("invalid window %s", tag.key)
		}
	}
	if ready, err := field[bool](m, "ready", false); err != nil || ready {
		return nil, errors.New("window requires ready=false")
	}

	earlier, later := m["earlier_recording"], m["later_recording"]
	for _, name := range [...]string{"earlier_recording", "later_recording"} {
		recording := m[name]
		if err := checkWindowCapture(recording, 6); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if _, err := Replay(bytes.NewReader(recording)); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	handover, err := ReplayNext(bytes.NewReader(earlier), bytes.NewReader(later))
	if err != nil {
		return nil, fmt.Errorf("window handover: %w", err)
	}
	delta := handover.Common.Delta
	if delta < 1 || delta > 4 {
		return nil, errors.New("window common height must advance between one and four links")
	}
	supplements, err := exactWindowArray(m["supplements"], int(delta)-1)
	if err != nil {
		return nil, errors.New("window supplement count does not match the open interval")
	}
	readers := make([]io.Reader, len(supplements))
	for i, supplement := range supplements {
		if err := checkWindowCapture(supplement, 2); err != nil {
			return nil, fmt.Errorf("window supplement %d: %w", i+1, err)
		}
		readers[i] = bytes.NewReader(supplement)
	}
	verified, err := ReplayBridge(bytes.NewReader(earlier), bytes.NewReader(later), readers)
	if err != nil {
		return nil, fmt.Errorf("window bridge: %w", err)
	}
	if err := checkReplayedWindowSpan(verified); err != nil {
		return nil, err
	}
	if !sameWindowProof(m["verification"], verified, "") {
		return nil, errors.New("window verification does not match the recomputed bridge")
	}
	// The handover retains both validated solid headers. Its common header
	// represents both by-height rechecks, which replay already proved equal.
	a, b := handover.Sources[0], handover.Sources[1]
	for _, batch := range [...]struct {
		name       string
		finishedAt time.Time
		headers    [3]Header
	}{
		{"earlier_recording", handover.EarlierBatch.FinishedAt, [3]Header{a.Before, b.Before, handover.Common.Before}},
		{"later_recording", handover.LaterBatch.FinishedAt, [3]Header{a.After, b.After, handover.Common.After}},
	} {
		cutoff := batch.finishedAt.Add(-maxAge)
		for _, header := range batch.headers {
			if time.UnixMilli(header.TimestampMS).Before(cutoff) {
				return nil, fmt.Errorf("%s: header is stale", batch.name)
			}
		}
	}
	return verified, nil
}

// Window documents contain only the recorder's fields. The older replay
// modes intentionally tolerate some peripheral fields; do not tighten them.
func exactWindowObject(raw []byte, required ...string) (map[string]json.RawMessage, error) {
	m, err := object(raw)
	if err != nil {
		return nil, err
	}
	if len(m) != len(required) {
		return nil, errors.New("unexpected or missing object field")
	}
	for _, key := range required {
		value, ok := m[key]
		if !ok || bytes.Equal(value, []byte("null")) {
			return nil, fmt.Errorf("missing or null %s", key)
		}
	}
	return m, nil
}

// Read only the number of items justified by the capture or recomputed proof.
func exactWindowArray(raw []byte, count int) ([]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('[') {
		return nil, errors.New("expected JSON array")
	}
	rows := make([]json.RawMessage, count)
	for i := range rows {
		if !d.More() || d.Decode(&rows[i]) != nil {
			return nil, errors.New("invalid or missing array item")
		}
	}
	if d.More() {
		return nil, errors.New("unexpected array item")
	}
	if end, err := d.Token(); err != nil || end != json.Delim(']') {
		return nil, errors.New("unterminated JSON array")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON data")
	}
	return rows, nil
}

func checkWindowCapture(raw []byte, count int) error {
	if len(raw) > maxRecording {
		return errors.New("input exceeds size limit")
	}
	m, err := exactWindowObject(raw, "format", "scope", "started_at", "finished_at", "reads")
	if err != nil {
		return err
	}
	for _, key := range [...]string{"started_at", "finished_at"} {
		if _, err := windowInstant(m[key]); err != nil {
			return fmt.Errorf("invalid %s", key)
		}
	}
	rows, err := exactWindowArray(m["reads"], count)
	if err != nil {
		return errors.New("invalid capture reads")
	}
	for i, rawRow := range rows {
		row, err := exactWindowObject(rawRow, "origin", "request", "received_at", "response")
		if err != nil {
			return fmt.Errorf("read %d: %w", i+1, err)
		}
		if _, err := windowInstant(row["received_at"]); err != nil {
			return fmt.Errorf("read %d: invalid received_at", i+1)
		}
		if count == 2 {
			want := [...]string{grid, ex}[i]
			if origin, err := field[string](row, "origin", false); err != nil || origin != want {
				return fmt.Errorf("read %d: invalid supplement source order", i+1)
			}
		}
		response, err := exactWindowObject(row["response"], "blockID", "block_header")
		if err != nil {
			return fmt.Errorf("read %d response: %w", i+1, err)
		}
		if _, err := exactWindowObject(response["block_header"], "raw_data"); err != nil {
			return fmt.Errorf("read %d block_header: %w", i+1, err)
		}
		// Replay and ReplayBridge validate raw_data against the existing
		// whitelist, including legitimate omitted protobuf default fields.
	}
	return nil
}

func windowInstant(data []byte) (time.Time, error) {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return time.Time{}, errors.New("invalid window instant")
	}
	// Do not let time.Parse silently discard a non-representable fractional
	// part. The recorder emits at most nine fractional digits.
	const secondsEnd = len("2006-01-02T15:04:05")
	if len(s) > secondsEnd && (s[secondsEnd] == '.' || s[secondsEnd] == ',') {
		if s[secondsEnd] != '.' || strings.IndexAny(s[secondsEnd+1:], "Z+-") > 9 {
			return time.Time{}, errors.New("invalid window instant precision")
		}
	}
	return time.Parse(time.RFC3339Nano, s)
}

// The recomputed document supplies the complete expected shape. Validate
// every member and array slot, rejecting duplicates, missing/extra fields,
// null and type changes. Compare exact integers and RFC3339 instants rather
// than using float64 or trusting the claimed verification's schema.
func sameWindowProof(claim, computed []byte, key string) bool {
	if len(claim) == 0 || bytes.Equal(claim, []byte("null")) {
		return false
	}
	switch computed[0] {
	case '{':
		got, err := object(claim)
		want, wantErr := object(computed)
		if err != nil || wantErr != nil || len(got) != len(want) {
			return false
		}
		for k, v := range want {
			if !sameWindowProof(got[k], v, k) {
				return false
			}
		}
		return true
	case '[':
		var want []json.RawMessage
		if json.Unmarshal(computed, &want) != nil {
			return false
		}
		got, err := exactWindowArray(claim, len(want))
		if err != nil {
			return false
		}
		for i, v := range want {
			if !sameWindowProof(got[i], v, "") {
				return false
			}
		}
		return true
	case '"':
		switch key {
		case "started_at", "finished_at", "received_at":
			got, err := windowInstant(claim)
			want, wantErr := windowInstant(computed)
			return err == nil && wantErr == nil && got.Equal(want)
		default:
			var got, want string
			return json.Unmarshal(claim, &got) == nil && json.Unmarshal(computed, &want) == nil && got == want
		}
	case 't', 'f':
		return bytes.Equal(claim, computed)
	default:
		var got, want int64
		return json.Unmarshal(claim, &got) == nil && json.Unmarshal(computed, &want) == nil && got == want
	}
}
