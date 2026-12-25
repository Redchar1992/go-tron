package nileobserve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

var recording64 = flag.String("g64-recording", "", "optional pinned G43 historical recording")

type eof64 struct {
	io.Reader
	eof bool
}

func (b *eof64) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.eof = err == io.EOF
	return n, err
}

func TestHeaderRecordingPinnedRoundTrip(t *testing.T) {
	if *recording64 == "" {
		t.Skip("optional pinned recording not supplied")
	}
	f, err := os.Open(*recording64)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	history, err := io.ReadAll(io.LimitReader(f, maxRecording+1))
	if err != nil || len(history) > maxRecording || fmt.Sprintf("%x", sha256.Sum256(history)) !=
		"5c32e71817b0de3c80ad0a601f6ae032707783abfc846033dd15fb776dcd66c3" {
		t.Fatal("unexpected historical input")
	}
	want, err := Replay(bytes.NewReader(history))
	if err != nil {
		t.Fatal(err)
	}
	var original struct {
		StartedAt  time.Time `json:"started_at"`
		FinishedAt time.Time `json:"finished_at"`
		Reads      []struct {
			Origin     string          `json:"origin"`
			Request    string          `json:"request"`
			ReceivedAt time.Time       `json:"received_at"`
			Response   json.RawMessage `json:"response"`
		} `json:"reads"`
	}
	if err := json.Unmarshal(history, &original); err != nil || len(original.Reads) != 6 {
		t.Fatal("invalid historical rows", err)
	}
	times := []time.Time{original.StartedAt}
	for _, row := range original.Reads {
		times = append(times, row.ReceivedAt)
	}
	// The clock, not any timestamp from the response, determines receipt.
	// Prove even additional nanoseconds survive recording, without touching
	// the header values or the observation's published microsecond format.
	times[2] = times[2].Add(17 * time.Nanosecond).In(time.FixedZone("same-instant", -7*3600))
	times = append(times, original.FinishedAt)
	calls, ticks := 0, 0
	var bodies []*eof64
	rt := roundTrip(func(req *http.Request) (*http.Response, error) {
		i := calls
		calls++
		if i >= len(original.Reads) || ticks != i+1 {
			t.Fatalf("unexpected request %d at clock tick %d", i, ticks)
		}
		row := original.Reads[i]
		if req.Method != http.MethodGet || req.URL.String() != row.Origin+row.Request ||
			req.Body != nil || len(req.Header) != 1 || req.Header.Get("Accept") != "application/json" {
			t.Fatalf("wrong request at row %d", i+1)
		}
		m, wrapper := map[string]json.RawMessage{}, map[string]json.RawMessage{}
		if json.Unmarshal(row.Response, &m) != nil || json.Unmarshal(m["block_header"], &wrapper) != nil {
			t.Fatal("bad pinned response")
		}
		m["transactions"] = json.RawMessage(`[{"ignored":"marker64"}]`)
		m["added_top"] = json.RawMessage(`{"ignored":"marker64"}`)
		wrapper["witness_signature"] = json.RawMessage(`"marker64"`)
		wrapper["added_wrapper"] = json.RawMessage(`"marker64"`)
		m["block_header"] = marshal58(t, wrapper)
		body := &eof64{Reader: bytes.NewReader(marshal58(t, m))}
		bodies = append(bodies, body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(body),
			Header: http.Header{"X-Ignored": {"marker64"}}}, nil
	})
	now := func() time.Time {
		i := ticks
		ticks++
		if i >= len(times) || i > 0 && (len(bodies) != min(i, 6) || !bodies[min(i, 6)-1].eof) {
			t.Fatalf("clock tick %d not after complete response", i)
		}
		return times[i]
	}
	data, err := recordLiveHeaders(context.Background(), rt, now)
	if err != nil || calls != 6 || ticks != 8 || bytes.Contains(data, []byte("marker64")) {
		t.Fatalf("wrong recording: err=%v reads=%d ticks=%d", err, calls, ticks)
	}
	top, rows := parseRecording58(t, data)
	if len(top) != 5 || string(top["format"]) != `"nile-headers.v1"` || string(top["scope"]) != `"external_headers_only"` {
		t.Fatal("wrong recording fields")
	}
	checkAt := func(data json.RawMessage, want time.Time) {
		t.Helper()
		var got time.Time
		if err := json.Unmarshal(data, &got); err != nil || !got.Equal(want) {
			t.Fatalf("timestamp=%s want=%s err=%v", data, want, err)
		}
	}
	checkAt(top["started_at"], times[0])
	checkAt(top["finished_at"], times[7])
	for i, row := range rows {
		base := original.Reads[i]
		if len(row) != 4 || string(row["origin"]) != fmt.Sprintf("%q", base.Origin) ||
			string(row["request"]) != fmt.Sprintf("%q", base.Request) {
			t.Fatalf("unexpected fields at row %d", i+1)
		}
		checkAt(row["received_at"], times[i+1])
		id, number, ms := checkRawHeader64(t, row["response"], base.Response)
		t.Logf("row=%d number=%d millis=%d id=%s received=%s", i+1, number, ms, id, times[i+1].UTC())
	}
	got, err := Replay(bytes.NewReader(data))
	if err != nil || !reflect.DeepEqual(got, want) || got.Mode != "replay" || got.Ready ||
		got.ComparedHeight != 73819931 || got.Reference[1].Solid.Height != 73819933 ||
		got.Reference[0].Checked.TimestampMS != 1798011552000 || got.Reference[1].Solid.TimestampMS != 1798011558000 {
		t.Fatalf("replay=%+v baseline=%+v err=%v", got, want, err)
	}
	summary, err := Replay(bytes.NewReader(marshal58(t, want)))
	if summary != nil || err == nil || err.Error() != "unsupported recording format or scope" {
		t.Fatal("historical summary was accepted as a recording", summary, err)
	}
	t.Logf("G64_RECORDING_JSON=%s", bytes.TrimSpace(data))
}

// Recompute using the raw proto encoding and the existing protocol's height
// prefix, without the production header parser or its block ID helper.
func checkRawHeader64(t *testing.T, recorded, original []byte) (string, int64, int64) {
	t.Helper()
	unpack := func(data []byte, exact bool) (string, map[string]json.RawMessage) {
		t.Helper()
		var top, wrapper, raw map[string]json.RawMessage
		var id string
		if json.Unmarshal(data, &top) != nil || json.Unmarshal(top["blockID"], &id) != nil ||
			json.Unmarshal(top["block_header"], &wrapper) != nil || json.Unmarshal(wrapper["raw_data"], &raw) != nil {
			t.Fatal("cannot decode response header")
		}
		if exact && (len(top) != 2 || len(wrapper) != 1) {
			t.Fatal("found non-header fields in recorded response")
		}
		return id, raw
	}
	id, raw := unpack(recorded, true)
	sourceID, sourceRaw := unpack(original, false)
	if id != sourceID || !reflect.DeepEqual(raw, sourceRaw) {
		t.Fatal("recorded header differs from source")
	}
	var r struct {
		Number      int64  `json:"number"`
		Timestamp   int64  `json:"timestamp"`
		WitnessID   int64  `json:"witness_id"`
		Version     int32  `json:"version"`
		Parent      string `json:"parentHash"`
		TxRoot      string `json:"txTrieRoot"`
		Witness     string `json:"witness_address"`
		AccountRoot string `json:"accountStateRoot"`
	}
	if err := json.Unmarshal(marshal58(t, raw), &r); err != nil {
		t.Fatal(err)
	}
	wire, err := proto.Marshal(&core.BlockHeaderRaw{
		Number: r.Number, Timestamp: r.Timestamp, WitnessId: r.WitnessID, Version: r.Version,
		ParentHash: unhex(r.Parent), TxTrieRoot: unhex(r.TxRoot),
		WitnessAddress: unhex(r.Witness), AccountStateRoot: unhex(r.AccountRoot),
	})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(wire)
	binary.BigEndian.PutUint64(digest[:8], uint64(r.Number))
	if hex.EncodeToString(digest[:]) != id {
		t.Fatal("independent block ID disagrees")
	}
	return id, r.Number, r.Timestamp
}

func TestHeaderRecordingRejectsAndRestores(t *testing.T) {
	for _, name := range []string{"early", "at-header-time", "rollback", "stale", "wrong-id", "unknown-raw-field",
		"disagreement", "sixth-fault", "redirect", "response-limit", "restore"} {
		t.Run(name, func(t *testing.T) {
			b := responses(t)
			start, finish := observed, observed
			want, callsWant, faultAt, status := "", 6, -1, 200
			var fault error
			switch name {
			case "early", "at-header-time":
				start = time.UnixMilli(testHeader(100, -20*time.Second, 1).Timestamp)
				if name == "early" {
					start = start.Add(-time.Nanosecond)
					want, callsWant = "header is in the future", 2
				}
			case "rollback":
				want, callsWant = "invalid live read time/order", 2
			case "stale":
				finish = observed.Add(maxAge)
				want = "header is stale"
			case "wrong-id", "unknown-raw-field":
				var top, wrapper, raw map[string]json.RawMessage
				_ = json.Unmarshal(b[1], &top)
				_ = json.Unmarshal(top["block_header"], &wrapper)
				_ = json.Unmarshal(wrapper["raw_data"], &raw)
				if name == "wrong-id" {
					raw["timestamp"] = marshal58(t, testHeader(100, -20*time.Second, 1).Timestamp+1)
					want = "declared blockID does not match raw header"
				} else {
					raw["extra"] = json.RawMessage(`"marker64"`)
					want = "unsupported raw header field"
				}
				wrapper["raw_data"] = marshal58(t, raw)
				top["block_header"] = marshal58(t, wrapper)
				b[1] = marshal58(t, top)
				callsWant = 2
			case "disagreement":
				b[5] = encodedHeader(t, testHeader(100, -20*time.Second, 9))
				want = "sources disagree at the common height"
			case "sixth-fault":
				want, faultAt, fault = "HTTP request failed", 5, errors.New("marker64")
			case "redirect":
				want, callsWant, faultAt, status = "unexpected HTTP status 302", 1, 0, 302
			case "response-limit":
				want, callsWant, b[0] = "input exceeds size limit", 1, make([]byte, maxResponse+1)
			}
			rt, calls := fake(t, b, status, faultAt, fault)
			ticks := 0
			now := func() time.Time {
				ticks++
				switch {
				case ticks == 8:
					return finish
				case name == "rollback" && ticks == 3:
					return start.Add(-time.Nanosecond)
				case name == "at-header-time" && ticks > 3:
					// Keep source 1's solid response exactly at its
					// header time, then advance for source 2's later tip.
					return observed
				default:
					return start
				}
			}
			data, err := recordLiveHeaders(context.Background(), rt, now)
			t.Logf("reads=%d ticks=%d bytes=%d error=%v", *calls, ticks, len(data), err)
			if *calls != callsWant {
				t.Fatalf("calls=%d want=%d", *calls, callsWant)
			}
			if want != "" {
				if data != nil || err == nil || !strings.HasSuffix(err.Error(), want) || strings.Contains(err.Error(), "marker64") {
					t.Fatalf("expected no result and %q; bytes=%d err=%v", want, len(data), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Replay(bytes.NewReader(data)); err != nil || got == nil ||
				got.Mode != "replay" || got.Ready || got.ComparedHeight != 100 {
				t.Fatalf("restored replay=%+v err=%v", got, err)
			}
		})
	}
}
