package nilewire_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	"github.com/golang/snappy"
)

func TestOutboundWriteKeepsPinnedVersionsAndPrefetchedRead(t *testing.T) {
	for _, tc := range []struct {
		name        string
		local, peer int32
		incoming    []byte
		want        []byte
	}{
		{"wrapped_1_1", 1, 1, []byte{5, 0x12, 3, 0x20, 0xaa, 0xbb}, []byte{5, 0x12, 3, 0x20, 1, 2, 5, 0x12, 3, 0x20, 3, 4}},
		{"raw_1_0", 1, 0, []byte{3, 0x20, 0xaa, 0xbb}, []byte{3, 0x20, 1, 2, 3, 0x20, 3, 4}},
		{"raw_0_1", 0, 1, []byte{3, 0x20, 0xaa, 0xbb}, []byte{3, 0x20, 1, 2, 3, 0x20, 3, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := bytes.NewReader(append(manualOutboundFrame(outboundVector(t, tc.peer)), tc.incoming...))
			r := &outboundCountReader{r: stream}
			var w bytes.Buffer
			calls := 0
			o := testOutbound(t, r, &w, outboundLocal(t, tc.local), func(nilewire.TransportHello) (bool, error) {
				calls++
				return true, nil
			})
			peer, err := o.ExchangeHello()
			hello := manualOutboundFrame(outboundVector(t, tc.local))
			if err != nil || o.Stage() != nilewire.OutboundPayloads || stream.Len() != 0 || !bytes.Equal(w.Bytes(), hello) {
				t.Fatalf("HELLO did not use original streams: %v, prefetched remaining=%d", err, stream.Len())
			}
			reads := r.calls
			peer.Version = 99 // deliberately mutate the returned value, not the pinned version
			for _, msg := range [][]byte{{0x20, 1, 2}, {0x20, 3, 4}} {
				if err := o.WritePayload(msg); err != nil {
					t.Fatal(err)
				}
			}
			if got := w.Bytes()[len(hello):]; !bytes.Equal(got, tc.want) || r.calls != reads || calls != 1 {
				t.Fatalf("version or I/O changed: output=%x want=%x reads=%d/%d gates=%d peer copy=%+v", got, tc.want, r.calls, reads, calls, peer)
			}
			got, err := o.ReadPayload()
			if err != nil || !bytes.Equal(got, []byte{0x20, 0xaa, 0xbb}) || r.calls != reads {
				t.Fatalf("write lost the prefetched frame: %x, %v, reads=%d/%d", got, err, r.calls, reads)
			}
			t.Logf("stage=payloads local=%d peer=%d wire=%x writes=2 prefetched_read=%x gates=%d", tc.local, tc.peer, tc.want, got, calls)
			if _, err := o.ReadPayload(); !errors.Is(err, io.EOF) || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("end of input should stop both directions: %v", err)
			}
			n := w.Len()
			if err := o.WritePayload([]byte{0x20}); !errors.Is(err, io.EOF) || w.Len() != n {
				t.Fatalf("stopped stream wrote: %v", err)
			}
		})
	}
}

func TestOutboundWriteStrictCompressionDecision(t *testing.T) {
	for _, tc := range []struct {
		name    string
		message string
		saved   int
	}{
		{"tie_is_raw_envelope", "ABCDEABCDEfghijklmnopqrstuvwxyz", 0},
		{"one_byte_shorter_is_snappy", "ABCDEFABCDEFghijklmnopqrstuvwxyz", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w bytes.Buffer
			o := testOutbound(t, bytes.NewReader(manualOutboundFrame(outboundVector(t, 1))), &w, outboundLocal(t, 1),
				func(nilewire.TransportHello) (bool, error) { return true, nil })
			if _, err := o.ExchangeHello(); err != nil {
				t.Fatal(err)
			}
			start := w.Len()
			message := []byte(tc.message)
			block := snappy.Encode(nil, message)
			if len(message)-len(block) != tc.saved {
				t.Fatalf("bad pinned Snappy fixture: raw=%d block=%d", len(message), len(block))
			}
			// Compose a protobuf envelope and size prefix independently of
			// WritePayload; only the data block uses the pinned Snappy lib.
			want := wireBytes(nil, 0x12, message)
			if tc.saved > 0 {
				want = wireBytes([]byte{0x08, 1}, 0x12, block)
			}
			if err := o.WritePayload(message); err != nil || !bytes.Equal(w.Bytes()[start:], manualOutboundFrame(want)) {
				t.Fatalf("wire=%x err=%v want=%x", w.Bytes()[start:], err, manualOutboundFrame(want))
			}
			t.Logf("raw=%d block=%d frame=%x selected_snappy=%t", len(message), len(block), w.Bytes()[start:], tc.saved > 0)
		})
	}
}

func TestOutboundWritePreflightAllowsCorrectionWithoutTouchingIO(t *testing.T) {
	var w bytes.Buffer
	stream := append(manualOutboundFrame(outboundVector(t, 1)), 5, 0x12, 3, 0x20, 1, 2)
	r := &outboundCountReader{r: bytes.NewReader(stream)}
	o := testOutbound(t, r, &w, outboundLocal(t, 1), func(nilewire.TransportHello) (bool, error) { return true, nil })
	if _, err := o.ExchangeHello(); err != nil {
		t.Fatal(err)
	}
	written, reads := w.Len(), r.calls
	for _, tc := range []struct {
		msg  []byte
		want error
	}{
		{nil, nilewire.ErrEmptyTransportMessage},
		{make([]byte, 5*1024*1024), nilewire.ErrTransportMessageSize},
		{outboundVector(t, 1), nilewire.ErrOutboundRepeatedHello},
	} {
		if err := o.WritePayload(tc.msg); !errors.Is(err, tc.want) || w.Len() != written || r.calls != reads || o.Stage() != nilewire.OutboundPayloads {
			t.Fatalf("pre-validation changed I/O or stage: %v want %v", err, tc.want)
		}
	}
	if err := o.WritePayload([]byte{0x20, 1, 2}); err != nil || !bytes.Equal(w.Bytes()[written:], []byte{5, 0x12, 3, 0x20, 1, 2}) {
		t.Fatalf("corrected message on same stream: %x %v", w.Bytes()[written:], err)
	}
	got, err := o.ReadPayload()
	if err != nil || !bytes.Equal(got, []byte{0x20, 1, 2}) || r.calls != reads {
		t.Fatalf("preflight lost prefetched payload: %x %v", got, err)
	}
	t.Log("empty/oversize/0xfd: zero writes and no read; same stream accepts corrected message")
}

func TestOutboundWriteNeedsCompletedExplicitAdmission(t *testing.T) {
	for _, mode := range []string{"before_hello", "pending_callback", "missing_callback", "denied"} {
		t.Run(mode, func(t *testing.T) {
			wire := manualOutboundFrame(outboundVector(t, 1))
			r := &outboundCountReader{r: bytes.NewReader(wire)}
			var w bytes.Buffer
			var o *nilewire.OutboundTransport
			var gate nilewire.OutboundAdmission
			calls := 0
			if mode != "missing_callback" {
				gate = func(nilewire.TransportHello) (bool, error) {
					calls++
					if mode == "pending_callback" {
						// Intentional misuse: an attempt before the external
						// decision returns must not write even one byte.
						if err := o.WritePayload([]byte{0x20, 1, 2}); !errors.Is(err, nilewire.ErrOutboundOrder) {
							t.Fatalf("pending callback: %v", err)
						}
						return true, nil
					}
					return false, nil
				}
			}
			o = testOutbound(t, r, &w, outboundLocal(t, 1), gate)
			want, wantWrites, wantCalls := nilewire.ErrOutboundOrder, len(wire), 1
			if mode == "before_hello" {
				wantWrites, wantCalls = 0, 0
			} else {
				if mode == "missing_callback" {
					want, wantCalls = nilewire.ErrOutboundAdmissionRequired, 0
				} else if mode == "denied" {
					want = nilewire.ErrOutboundAdmissionRefused
				}
				if _, err := o.ExchangeHello(); !errors.Is(err, want) {
					t.Fatalf("exchange: %v want %v", err, want)
				}
			}
			reads := r.calls
			if err := o.WritePayload([]byte{0x20, 1, 2}); !errors.Is(err, want) || w.Len() != wantWrites || calls != wantCalls || r.calls != reads || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("write crossed admission: %v wire_len=%d gate_calls=%d stage=%d", err, w.Len(), calls, o.Stage())
			}
			t.Logf("mode=%s gate_calls=%d post_hello_bytes=0 stopped=%v", mode, calls, want)
		})
	}
}

func TestOutboundWriteFailureStopsBothDirectionsAndFreshStreamRecovers(t *testing.T) {
	fault := errors.New("interrupted post-HELLO write")
	for _, tc := range []struct {
		name       string
		failCall   int
		partial    int
		writeErr   error
		wantErr    error
		wantSuffix []byte
	}{
		{"prefix_short", 1, 1, nil, io.ErrShortWrite, []byte{0x82}},
		{"prefix_interrupted", 1, 1, fault, fault, []byte{0x82}},
		{"payload_short", 2, 1, nil, io.ErrShortWrite, []byte{0x82, 1, 0x20}},
		{"payload_interrupted", 2, 1, fault, fault, []byte{0x82, 1, 0x20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := append(manualOutboundFrame(outboundVector(t, 0)), 3, 0x20, 1, 2)
			r := &outboundCountReader{r: bytes.NewReader(stream)}
			var w bytes.Buffer
			post := false
			postCalls := 0
			out := writeFunc(func(p []byte) (int, error) {
				if post {
					postCalls++
					if postCalls == tc.failCall {
						w.Write(p[:tc.partial])
						return tc.partial, tc.writeErr
					}
				}
				return w.Write(p)
			})
			allow := func(nilewire.TransportHello) (bool, error) { return true, nil }
			o := testOutbound(t, r, out, outboundLocal(t, 1), allow)
			if _, err := o.ExchangeHello(); err != nil || r.read != len(stream) {
				t.Fatalf("HELLO missing prefetched input: %v read=%d", err, r.read)
			}
			written, reads := w.Len(), r.calls
			post = true
			message := make([]byte, 130)
			message[0] = 0x20
			err := o.WritePayload(message)
			if !errors.Is(err, tc.wantErr) || postCalls != tc.failCall || !bytes.Equal(w.Bytes()[written:], tc.wantSuffix) || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("partial write: got %x calls=%d err=%v stage=%d", w.Bytes()[written:], postCalls, err, o.Stage())
			}
			if p, e := o.ReadPayload(); p != nil || e != err || r.calls != reads {
				t.Fatalf("write error did not retire prefetched read: %x %v", p, e)
			}
			if err2 := o.WritePayload([]byte{0x20, 1, 2}); err2 != err || postCalls != tc.failCall || !bytes.Equal(w.Bytes()[written:], tc.wantSuffix) {
				t.Fatalf("write retried or completed a partial frame: %x %v", w.Bytes()[written:], err2)
			}
			var newOut bytes.Buffer
			fresh := testOutbound(t, bytes.NewReader(stream), &newOut, outboundLocal(t, 1), allow)
			if _, err := fresh.ExchangeHello(); err != nil {
				t.Fatal(err)
			}
			start := newOut.Len()
			if e := fresh.WritePayload([]byte{0x20, 1, 2}); e != nil || !bytes.Equal(newOut.Bytes()[start:], []byte{3, 0x20, 1, 2}) {
				t.Fatalf("fresh writer: %x %v", newOut.Bytes()[start:], e)
			}
			if p, e := fresh.ReadPayload(); e != nil || !bytes.Equal(p, []byte{0x20, 1, 2}) {
				t.Fatalf("fresh reader: %x %v", p, e)
			}
			t.Logf("retired=%x calls=%d err=%v; no retry/no old reads; new stream writes=%x", tc.wantSuffix, postCalls, err, newOut.Bytes()[start:])
		})
	}
}
