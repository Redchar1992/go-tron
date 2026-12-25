// Package nileobserve compares two external Nile header observations. It does
// not use a local node, execute a transaction or establish synchronization.
package nileobserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/Redchar1992/go-tron/internal/config"
)

const (
	schema      = "gotron.nile.observation.v1"
	scope       = "external_headers_only"
	grid        = "https://nile.trongrid.io"
	ex          = "https://api.nileex.io"
	genesisPath = "/wallet/getblockbynum?num=0"
	solidPath   = "/walletsolidity/getnowblock"
	atPath      = "/walletsolidity/getblockbynum?num="

	maxResponse  = 16 << 20
	maxRecording = 1 << 20
	maxAge       = 3 * time.Minute
	liveDeadline = 36 * time.Second
)

type Header struct {
	Height      int64  `json:"height"`
	ID          string `json:"id"`
	TimestampMS int64  `json:"timestamp_ms"`
	Parent      string `json:"parent"`
}

type reference struct {
	Provider string `json:"provider"`
	Genesis  string `json:"genesis"`
	Solid    Header `json:"solid"`
	Checked  Header `json:"checked"`
}

type Observation struct {
	Schema          string       `json:"schema"`
	Network         string       `json:"network"`
	Mode            string       `json:"mode"`
	Scope           string       `json:"scope"`
	Ready           bool         `json:"ready"`
	ObservedAt      string       `json:"observed_at"`
	ExpectedChainID string       `json:"expected_chain_id"`
	ComparedHeight  int64        `json:"compared_height"`
	Reference       [2]reference `json:"reference"`
}

type receivedBody struct {
	body []byte
	at   time.Time
}

type fetch func(origin, path string) (receivedBody, error)

var (
	errHeaderFuture = errors.New("header is in the future")
	errLiveTime     = errors.New("invalid live read time/order")
)

func collect(read fetch, recording *headerRecording) ([2]reference, error) {
	var ref [2]reference
	get := func(origin, path string) (Header, error) {
		received, err := read(origin, path)
		if err != nil {
			return Header{}, err
		}
		var h Header
		var recorded recordedHeader
		if recording == nil {
			h, err = parseHeader(received.body)
		} else {
			h, err = parseHeaderWithRecord(received.body, &recorded)
		}
		if err != nil {
			return Header{}, err
		}
		// Compare against this whole reply's receipt, not a later read or the
		// observation finish. Do not round the receiver's submillisecond time.
		if time.UnixMilli(h.TimestampMS).After(received.at) {
			return Header{}, errHeaderFuture
		}
		if recording != nil {
			recording.Reads = append(recording.Reads, recordedRead{
				Origin: origin, Request: path, ReceivedAt: received.at, Response: recorded,
			})
		}
		return h, nil
	}
	for i, origin := range [...]string{grid, ex} {
		g, err := get(origin, genesisPath)
		if err != nil {
			return ref, fmt.Errorf("source %d genesis: %w", i+1, err)
		}
		if g.Height != 0 || g.ID != config.NileGenesisID {
			return ref, fmt.Errorf("source %d genesis: not Nile block zero", i+1)
		}
		h, err := get(origin, solidPath)
		if err != nil {
			return ref, fmt.Errorf("source %d solid: %w", i+1, err)
		}
		if h.Height < 1 {
			return ref, fmt.Errorf("source %d solid: expected positive height", i+1)
		}
		ref[i] = reference{Provider: origin, Genesis: g.ID, Solid: h}
	}

	height := min(ref[0].Solid.Height, ref[1].Solid.Height)
	for i := range ref {
		r := &ref[i]
		h, err := get(r.Provider, atPath+strconv.FormatInt(height, 10))
		if err != nil {
			return ref, fmt.Errorf("source %d common height: %w", i+1, err)
		}
		if h.Height != height {
			return ref, fmt.Errorf("source %d common height: wrong response height", i+1)
		}
		if r.Solid.Height == height && r.Solid != h {
			return ref, fmt.Errorf("source %d common height: disagrees with its solid header", i+1)
		}
		if r.Solid.Height > height &&
			(r.Solid.TimestampMS <= h.TimestampMS ||
				(r.Solid.Height-height == 1 && r.Solid.Parent != h.ID)) {
			return ref, fmt.Errorf("source %d solid/header: inconsistent time or direct parent", i+1)
		}
		r.Checked = h
	}
	if ref[0].Checked != ref[1].Checked {
		return ref, errors.New("sources disagree at the common height")
	}
	return ref, nil
}

func result(mode string, observed time.Time, ref [2]reference) *Observation {
	return &Observation{
		Schema: schema, Network: "nile", Mode: mode, Scope: scope, Ready: false,
		ObservedAt:      observed.UTC().Format("2006-01-02T15:04:05.999999-07:00"),
		ExpectedChainID: config.NileChainID, ComparedHeight: ref[0].Checked.Height, Reference: ref,
	}
}

func limited(r io.Reader, cap int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, cap+1))
	switch {
	case isTimeout(err):
		return nil, errors.New("input read timed out")
	case err != nil:
		return nil, errors.New("input read failed")
	case int64(len(b)) > cap:
		return nil, errors.New("input exceeds size limit")
	default:
		return b, nil
	}
}

// Replay observes a historical recording. It never calls HTTP, even on error.
func Replay(r io.Reader) (*Observation, error) {
	return replay(r, nil)
}

func replay(r io.Reader, window *captureWindow) (*Observation, error) {
	raw, err := limited(r, maxRecording)
	if err != nil {
		return nil, err
	}
	m, err := object(raw)
	if err != nil {
		return nil, err
	}
	f, ferr := field[string](m, "format", false)
	s, serr := field[string](m, "scope", false)
	if ferr != nil || serr != nil || f != recordingFormat || s != scope {
		return nil, errors.New("unsupported recording format or scope")
	}
	start, err := field[time.Time](m, "started_at", false)
	if err != nil || start.IsZero() {
		return nil, errors.New("invalid recording started_at")
	}
	finish, err := field[time.Time](m, "finished_at", false)
	if err != nil || finish.Before(start) {
		return nil, errors.New("invalid recording finished_at")
	}
	rows, err := field[[]json.RawMessage](m, "reads", false)
	if err != nil || len(rows) != 6 {
		return nil, errors.New("expected six captured reads")
	}

	next, prev := 0, start
	ref, err := collect(func(origin, path string) (receivedBody, error) {
		row, err := object(rows[next])
		next++
		if err != nil {
			return receivedBody{}, err
		}
		o, oe := field[string](row, "origin", false)
		p, pe := field[string](row, "request", false)
		if oe != nil || pe != nil || o != origin || p != path {
			return receivedBody{}, errors.New("captured source or request does not match")
		}
		at, err := field[time.Time](row, "received_at", false)
		if err != nil || at.Before(prev) || at.After(finish) {
			return receivedBody{}, errors.New("invalid captured read time/order")
		}
		prev = at
		return receivedBody{body: row["response"], at: at}, nil
	}, nil)
	if err != nil {
		if errors.Is(err, errHeaderFuture) {
			return nil, errors.New("header is in the future relative to the recording")
		}
		return nil, err
	}
	if window != nil {
		*window = captureWindow{StartedAt: start, FinishedAt: finish}
	}
	return result("replay", finish, ref), nil
}

// Live makes six bounded, read-only requests. There is no proxy override,
// redirect, credential, state-lookup, or user-selected endpoint.
func Live(ctx context.Context) (*Observation, error) {
	transport := liveTransport()
	defer transport.CloseIdleConnections()
	return live(ctx, transport, time.Now)
}

func liveTransport() *http.Transport {
	return &http.Transport{
		DisableKeepAlives: true, TLSHandshakeTimeout: 4 * time.Second,
		MaxResponseHeaderBytes: 32 << 10,
	}
}

func live(ctx context.Context, transport http.RoundTripper, now func() time.Time) (*Observation, error) {
	return liveObserved(ctx, transport, now, nil)
}

func liveObserved(ctx context.Context, transport http.RoundTripper, now func() time.Time, recording *headerRecording) (*Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, liveDeadline)
	defer cancel()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	// Compare wall-clock instants against the chain's Unix timestamps. UTC
	// strips Go's monotonic component so a wall-clock rollback is not hidden.
	prev := now().UTC()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	if prev.IsZero() {
		return nil, errLiveTime
	}
	start := prev
	ref, err := collect(func(origin, path string) (receivedBody, error) {
		received, err := readGapRecordingResponse(ctx, transport, now, origin+path)
		if err != nil {
			return receivedBody{}, err
		}
		if received.at.IsZero() || received.at.Before(prev) {
			return receivedBody{}, errLiveTime
		}
		prev = received.at
		return received, nil
	}, recording)
	if cancelErr := gapContextError(ctx); cancelErr != nil {
		return nil, cancelErr
	}
	if err != nil {
		return nil, err
	}
	finish := now().UTC()
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	if finish.IsZero() || finish.Before(prev) {
		return nil, errLiveTime
	}
	for i, r := range ref {
		for _, h := range [...]Header{r.Solid, r.Checked} {
			at := time.UnixMilli(h.TimestampMS)
			if at.Before(finish.Add(-maxAge)) {
				return nil, fmt.Errorf("source %d header is stale", i+1)
			}
		}
	}
	if err := gapContextError(ctx); err != nil {
		return nil, err
	}
	if recording != nil {
		recording.StartedAt = start
		recording.FinishedAt = finish
	}
	return result("live", finish, ref), nil
}

func isTimeout(err error) bool {
	var e interface{ Timeout() bool }
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &e) && e.Timeout())
}
