package nilewire_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type disconnectReader struct {
	outboundCountReader
	closes int
}

func (r *disconnectReader) Close() error { r.closes++; return nil }

type disconnectWriter struct {
	bytes.Buffer
	closes int
}

func (w *disconnectWriter) Close() error { w.closes++; return nil }

func wantDisconnectStop(t *testing.T, o *nilewire.OutboundTransport, cause error) {
	t.Helper()
	if got := o.Stage(); got != nilewire.OutboundStopped {
		t.Fatalf("stage=%d, want stopped", got)
	}
	if m, err := o.ReadPayload(); m != nil || err != cause {
		t.Fatalf("stopped raw read: %x %v, want nil and %v", m, err, cause)
	}
	if m, err := o.ReadClassified(); !emptyClassified(m) || err != cause {
		t.Fatalf("stopped classified read: %+v %v, want no message and %v", m, err, cause)
	}
	if err := o.WritePayload([]byte{0x20, 1, 2}); err != cause {
		t.Fatalf("stopped write: %v, want %v", err, cause)
	}
	if h, err := o.ExchangeHello(); h != (nilewire.TransportHello{}) || err != cause {
		t.Fatalf("stopped HELLO: %+v %v, want no peer and %v", h, err, cause)
	}
	if err := o.RequestDisconnect(); err != cause {
		t.Fatalf("repeated disconnect: %v, want %v", err, cause)
	}
}

func TestRequestDisconnectWritesOnceAndDiscardsPrefetch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		local, peer int32
		queued      []byte
		want        []byte
	}{
		{"raw_0_0", 0, 0, []byte{3, 0x20, 1, 2}, []byte{3, 0xfb, 8, 15}},
		{"raw_0_1", 0, 1, []byte{3, 0x20, 1, 2}, []byte{3, 0xfb, 8, 15}},
		{"raw_1_0", 1, 0, []byte{3, 0x20, 1, 2}, []byte{3, 0xfb, 8, 15}},
		{"envelope_1_1", 1, 1, []byte{5, 0x12, 3, 0x20, 1, 2}, []byte{5, 0x12, 3, 0xfb, 8, 15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := append(manualOutboundFrame(outboundVector(t, tc.peer)), tc.queued...)
			raw := bytes.NewReader(wire)
			r := &disconnectReader{outboundCountReader: outboundCountReader{r: raw}}
			w := &disconnectWriter{}
			gates := 0
			allow := func(nilewire.TransportHello) (bool, error) { gates++; return true, nil }
			o := testOutbound(t, r, w, outboundLocal(t, tc.local), allow)
			if _, err := o.ExchangeHello(); err != nil || o.Stage() != nilewire.OutboundPayloads || raw.Len() != 0 {
				t.Fatalf("admission or prefetch: %v, remaining=%d", err, raw.Len())
			}
			hello := manualOutboundFrame(outboundVector(t, tc.local))
			if !bytes.Equal(w.Bytes(), hello) || gates != 1 {
				t.Fatalf("unexpected local HELLO or admission count: %x, gates=%d", w.Bytes(), gates)
			}
			reads := r.calls
			if err := o.WritePayload([]byte{0xfb, 8, 15}); !errors.Is(err, nilewire.ErrOutboundDisconnectWrite) ||
				o.Stage() != nilewire.OutboundPayloads || !bytes.Equal(w.Bytes(), hello) || r.calls != reads {
				t.Fatalf("raw write should reject without stopping: %v", err)
			}
			alias := *o // one stream even if the handle is copied
			if err := alias.RequestDisconnect(); err != nil {
				t.Fatal(err)
			}
			cause := nilewire.ErrOutboundDisconnectRequested
			var peerReason nilewire.TransportDisconnectError
			if errors.Is(cause, nilewire.ErrTransportDisconnected) || errors.As(cause, &peerReason) {
				t.Fatalf("local exit reported as a peer reason: %v", cause)
			}
			wantDisconnectStop(t, o, cause)
			wantDisconnectStop(t, &alias, cause)
			if got := w.Bytes()[len(hello):]; !bytes.Equal(got, tc.want) || r.calls != reads || gates != 1 || r.closes != 0 || w.closes != 0 {
				t.Fatalf("post-HELLO wire=%x want=%x reads=%d/%d gates=%d closes=%d/%d", got, tc.want, r.calls, reads, gates, r.closes, w.closes)
			}
			t.Logf("local=%d peer=%d requested=%x notices=1 prefetched=%d old_deliveries=0 added_reads=0 closes=0", tc.local, tc.peer, tc.want, len(tc.queued))
		})
	}
}

func TestRequestDisconnectWriteFailureIsTerminal(t *testing.T) {
	fault := errors.New("interrupted local disconnect write")
	for _, tc := range []struct {
		name       string
		failOn     int
		partial    []byte
		writerErr  error
		wantErr    error
		wantSuffix []byte
	}{
		{"prefix_short", 1, nil, nil, io.ErrShortWrite, nil},
		{"prefix_interrupted", 1, []byte{5}, fault, fault, []byte{5}},
		{"payload_short", 2, []byte{0x12}, nil, io.ErrShortWrite, []byte{5, 0x12}},
		{"payload_interrupted", 2, []byte{0x12, 3, 0xfb}, fault, fault, []byte{5, 0x12, 3, 0xfb}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := append(manualOutboundFrame(outboundVector(t, 1)), 5, 0x12, 3, 0x20, 1, 2)
			r := &outboundCountReader{r: bytes.NewReader(wire)}
			var w bytes.Buffer
			post := false
			postCalls := 0
			out := writeFunc(func(p []byte) (int, error) {
				if post {
					postCalls++
					if postCalls == tc.failOn {
						if !bytes.HasPrefix(p, tc.partial) {
							t.Fatalf("unexpected write attempt %x, prefix want %x", p, tc.partial)
						}
						n, _ := w.Write(p[:len(tc.partial)])
						return n, tc.writerErr
					}
				}
				return w.Write(p)
			})
			allow := func(nilewire.TransportHello) (bool, error) { return true, nil }
			o := testOutbound(t, r, out, outboundLocal(t, 1), allow)
			if _, err := o.ExchangeHello(); err != nil || r.read != len(wire) {
				t.Fatalf("HELLO/probe not prefetched: %v read=%d", err, r.read)
			}
			written, reads := w.Len(), r.calls
			post = true
			cause := o.RequestDisconnect()
			if !errors.Is(cause, tc.wantErr) || errors.Is(cause, nilewire.ErrOutboundDisconnectRequested) {
				t.Fatalf("did not retain first write error: %v want %v", cause, tc.wantErr)
			}
			wantDisconnectStop(t, o, cause)
			if postCalls != tc.failOn || !bytes.Equal(w.Bytes()[written:], tc.wantSuffix) || r.calls != reads {
				t.Fatalf("old flow read again or attempted to complete the notice: writes=%d bytes=%x reads=%d/%d", postCalls, w.Bytes()[written:], r.calls, reads)
			}
			fresh := testOutbound(t, bytes.NewReader(wire), io.Discard, outboundLocal(t, 1), allow)
			if _, err := fresh.ExchangeHello(); err != nil {
				t.Fatal(err)
			}
			if m, err := fresh.ReadClassified(); err != nil || m.Control != nil || !bytes.Equal(m.UpperPayload, []byte{0x20, 1, 2}) {
				t.Fatalf("fresh stream: %+v %v", m, err)
			}
			t.Logf("partial=%x write_calls=%d cause=%v no_retry no_delivery; fresh=200102", w.Bytes()[written:], postCalls, cause)
		})
	}
}

func TestRequestDisconnectRejectsBeforeAdmissionOrAfterPeerStop(t *testing.T) {
	fault := errors.New("local decision unavailable")
	for _, tc := range []struct {
		mode string
		want error
	}{
		{"before_hello", nilewire.ErrOutboundOrder},
		{"no_gate", nilewire.ErrOutboundAdmissionRequired},
		{"denied", nilewire.ErrOutboundAdmissionRefused},
		{"gate_error", fault},
		{"peer_requested", nilewire.ErrTransportDisconnected},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			hello := manualOutboundFrame(outboundVector(t, 1))
			wire := append(bytes.Clone(hello), 5, 0x12, 3, 0xfb, 8, 15)
			r := &outboundCountReader{r: bytes.NewReader(wire)}
			var w bytes.Buffer
			var gate nilewire.OutboundAdmission
			gates := 0
			if tc.mode != "no_gate" {
				gate = func(nilewire.TransportHello) (bool, error) {
					gates++
					if tc.mode == "gate_error" {
						return false, fault
					}
					return tc.mode == "peer_requested", nil
				}
			}
			o := testOutbound(t, r, &w, outboundLocal(t, 1), gate)
			var cause error
			var wantWritten []byte
			wantGates := 0
			if tc.mode != "before_hello" {
				_, cause = o.ExchangeHello()
				wantWritten = hello
				if tc.mode != "no_gate" {
					wantGates = 1
				}
				if tc.mode == "peer_requested" {
					if cause != nil {
						t.Fatal(cause)
					}
					var m []byte
					m, cause = o.ReadPayload()
					var peer nilewire.TransportDisconnectError
					if m != nil || !errors.As(cause, &peer) || !peer.HasReason || peer.Reason != 15 {
						t.Fatalf("peer REQUESTED reason lost: %x %v", m, cause)
					}
				}
				if !errors.Is(cause, tc.want) {
					t.Fatalf("pre-existing stop: %v want %v", cause, tc.want)
				}
			}
			reads := r.calls
			err := o.RequestDisconnect()
			if !errors.Is(err, tc.want) || (cause != nil && err != cause) {
				t.Fatalf("request changed stop reason: %v (initial %v, want %v)", err, cause, tc.want)
			}
			wantDisconnectStop(t, o, err)
			if !bytes.Equal(w.Bytes(), wantWritten) || r.calls != reads || gates != wantGates {
				t.Fatalf("unadmitted/stopped operation had I/O effects: %x reads=%d/%d gates=%d", w.Bytes(), r.calls, reads, gates)
			}
			t.Logf("mode=%s cause=%v notice_bytes=0 gates=%d", tc.mode, err, gates)
		})
	}
}
