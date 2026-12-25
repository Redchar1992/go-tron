package nilewire_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func classifiedTestWire(peer int32, payload []byte) []byte {
	if peer == 1 { // local version is always 1; type 0 envelope
		payload = wireBytes(nil, 0x12, payload)
	}
	return manualOutboundFrame(payload)
}

func emptyClassified(m nilewire.ClassifiedMessage) bool {
	return m.Control == nil && m.UpperPayload == nil
}

func TestReadClassifiedSeparatesLayersOneFrameAtATime(t *testing.T) {
	rows := []struct {
		wire []byte
		kind nilewire.TransportControlKind
	}{
		{[]byte{0xff, 8, 123}, nilewire.TransportPing},
		{[]byte{0x22, 0xc0}, 0},
		{[]byte{0xfe, 8, 123}, nilewire.TransportPong},
		{[]byte{0x23, 0xc0}, 0},
		{[]byte{0xfc, 0x00}, nilewire.TransportStatus}, // just a tag and opaque body
		{[]byte{0x20, 1, 2}, 0},
		{[]byte{0xff}, nilewire.TransportPing}, // tag evidence only, no validity decision
		{[]byte{0x20, 0xff, 0xfe, 0xfc}, 0},
	}
	for _, tc := range []struct {
		name  string
		peer  int32
		split bool
	}{
		{"raw_prefetched", 0, false}, {"raw_split", 0, true},
		{"wrapped_prefetched", 1, false}, {"wrapped_split", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hello := manualOutboundFrame(outboundVector(t, tc.peer))
			wire := bytes.Clone(hello)
			for _, row := range rows {
				wire = append(wire, classifiedTestWire(tc.peer, row.wire)...)
			}
			raw := bytes.NewReader(wire)
			r := &outboundCountReader{r: raw}
			if tc.split {
				r.r = cappedReader{raw, 1}
			}
			var w bytes.Buffer
			writes := 0
			out := writeFunc(func(p []byte) (int, error) { writes++; return w.Write(p) })
			o := testOutbound(t, r, out, outboundLocal(t, 1), func(nilewire.TransportHello) (bool, error) { return true, nil })
			if _, err := o.ExchangeHello(); err != nil || o.Stage() != nilewire.OutboundPayloads ||
				(!tc.split && raw.Len() != 0) || (tc.split && r.read != len(hello)) {
				t.Fatalf("bad HELLO or prefetch=%d/%d: %v", r.read, len(wire), err)
			}
			afterHelloCalls, afterHelloBytes := writes, w.Len()
			wantRead := r.read
			controls, upper := 0, 0
			for _, row := range rows {
				got, err := o.ReadClassified()
				if err != nil || o.Stage() != nilewire.OutboundPayloads {
					t.Fatalf("classified %x: stage=%d err=%v", row.wire, o.Stage(), err)
				}
				if row.kind != 0 {
					if got.UpperPayload != nil || got.Control == nil || got.Control.Kind != row.kind || !bytes.Equal(got.Control.Body, row.wire[1:]) {
						t.Fatalf("control %x: %+v", row.wire, got)
					}
					controls++
					t.Logf("control=%02x opaque_body=%x upper=nil", got.Control.Kind, got.Control.Body)
				} else {
					if got.Control != nil || !bytes.Equal(got.UpperPayload, row.wire) {
						t.Fatalf("upper %x: %+v", row.wire, got)
					}
					upper++
					t.Logf("upper=%x control=nil", got.UpperPayload)
				}
				if tc.split {
					wantRead += len(classifiedTestWire(tc.peer, row.wire))
				}
				if r.read != wantRead || writes != afterHelloCalls || w.Len() != afterHelloBytes {
					t.Fatalf("classification consumed extra input or sent an answer: read=%d want=%d writes=%d->%d", r.read, wantRead, afterHelloCalls, writes)
				}
			}
			if got, err := o.ReadClassified(); !emptyClassified(got) || !errors.Is(err, io.EOF) || o.Stage() != nilewire.OutboundStopped || writes != afterHelloCalls {
				t.Fatalf("unexpected message after last frame: %+v %v", got, err)
			}
			t.Logf("peer_v=%d split=%t controls=%d unverified_upper=%d auto_writes=0", tc.peer, tc.split, controls, upper)
		})
	}
}

func TestReadClassifiedSharesStreamWithRawCompatibility(t *testing.T) {
	// First is a handwritten Snappy envelope (three decoded bytes, one
	// literal ff087b). The following two are type-0 envelopes, all prefetched.
	wire := append(manualOutboundFrame(outboundVector(t, 1)), 9, 8, 1, 0x12, 5, 3, 8, 0xff, 8, 123,
		5, 0x12, 3, 0xfe, 8, 123, 4, 0x12, 2, 0x22, 0xc0)
	var w bytes.Buffer
	o := testOutbound(t, bytes.NewReader(wire), &w, outboundLocal(t, 1), func(nilewire.TransportHello) (bool, error) { return true, nil })
	if _, err := o.ExchangeHello(); err != nil {
		t.Fatal(err)
	}
	written := w.Len()
	if got, err := o.ReadClassified(); err != nil || got.Control == nil || got.Control.Kind != nilewire.TransportPing ||
		!bytes.Equal(got.Control.Body, []byte{8, 123}) || got.UpperPayload != nil {
		t.Fatalf("compressed control: %+v %v", got, err)
	}
	if got, err := o.ReadPayload(); err != nil || !bytes.Equal(got, []byte{0xfe, 8, 123}) {
		t.Fatalf("raw contract changed or lost the next frame: %x %v", got, err)
	}
	if got, err := o.ReadClassified(); err != nil || got.Control != nil || !bytes.Equal(got.UpperPayload, []byte{0x22, 0xc0}) || w.Len() != written {
		t.Fatalf("shared stream did not reach next upper payload: %+v %v", got, err)
	}
	if got, err := o.ReadClassified(); !emptyClassified(got) || !errors.Is(err, io.EOF) {
		t.Fatalf("expected clean end, got %+v %v", got, err)
	}
}

func TestReadClassifiedRequiresAdmission(t *testing.T) {
	for _, mode := range []string{"before_hello", "no_admission", "refused"} {
		t.Run(mode, func(t *testing.T) {
			wire := append(manualOutboundFrame(outboundVector(t, 0)), 3, 0xff, 8, 123)
			r := &outboundCountReader{r: bytes.NewReader(wire)}
			var w bytes.Buffer
			var admit nilewire.OutboundAdmission
			if mode == "refused" {
				admit = func(nilewire.TransportHello) (bool, error) { return false, nil }
			}
			o := testOutbound(t, r, &w, outboundLocal(t, 1), admit)
			want := nilewire.ErrOutboundOrder
			if mode != "before_hello" {
				want = nilewire.ErrOutboundAdmissionRequired
				if mode == "refused" {
					want = nilewire.ErrOutboundAdmissionRefused
				}
				if _, err := o.ExchangeHello(); !errors.Is(err, want) {
					t.Fatalf("exchange: %v want %v", err, want)
				}
			}
			reads, writes := r.calls, w.Len()
			if got, err := o.ReadClassified(); !emptyClassified(got) || !errors.Is(err, want) || o.Stage() != nilewire.OutboundStopped || r.calls != reads || w.Len() != writes {
				t.Fatalf("classified read bypassed admission: %+v %v", got, err)
			}
		})
	}
}

func TestReadClassifiedPreservesTerminalHandling(t *testing.T) {
	for _, tc := range []struct {
		name string
		tail []byte
		want error
	}{
		{"truncated", []byte{5, 0x12, 3, 0xff, 8}, io.ErrUnexpectedEOF},
		{"bad_envelope", []byte{2, 0x12, 3}, nilewire.ErrTransportEnvelope},
		{"disconnect_with_queued_control", []byte{5, 0x12, 3, 0xfb, 8, 7, 5, 0x12, 3, 0xff, 8, 123}, nilewire.ErrTransportDisconnected},
		{"repeat_hello_with_queued_upper", []byte{3, 0x12, 1, 0xfd, 5, 0x12, 3, 0x20, 1, 2}, nilewire.ErrOutboundRepeatedHello},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hello := manualOutboundFrame(outboundVector(t, 1))
			r := &outboundCountReader{r: bytes.NewReader(append(bytes.Clone(hello), tc.tail...))}
			var w bytes.Buffer
			allow := func(nilewire.TransportHello) (bool, error) { return true, nil }
			o := testOutbound(t, r, &w, outboundLocal(t, 1), allow)
			if _, err := o.ExchangeHello(); err != nil {
				t.Fatal(err)
			}
			written := w.Len()
			got, err := o.ReadClassified()
			if !emptyClassified(got) || !errors.Is(err, tc.want) || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("terminal classified result: %+v %v want %v", got, err, tc.want)
			}
			if errors.Is(err, nilewire.ErrTransportDisconnected) {
				var reason nilewire.TransportDisconnectError
				if !errors.As(err, &reason) || !reason.HasReason || reason.Reason != 7 {
					t.Fatalf("disconnect classification lost original reason: %v", err)
				}
			}
			reads := r.calls
			if next, e := o.ReadClassified(); !emptyClassified(next) || e != err {
				t.Fatalf("queued event escaped: %+v %v", next, e)
			}
			if p, e := o.ReadPayload(); p != nil || e != err {
				t.Fatalf("raw compatibility escaped terminal state: %x %v", p, e)
			}
			if e := o.WritePayload([]byte{0x20}); e != err || w.Len() != written || r.calls != reads {
				t.Fatalf("old stream reused: %v", e)
			}
			freshWire := append(bytes.Clone(hello), 5, 0x12, 3, 0x20, 1, 2)
			fresh := testOutbound(t, bytes.NewReader(freshWire), io.Discard, outboundLocal(t, 1), allow)
			if _, e := fresh.ExchangeHello(); e != nil {
				t.Fatal(e)
			}
			if p, e := fresh.ReadClassified(); e != nil || p.Control != nil || !bytes.Equal(p.UpperPayload, []byte{0x20, 1, 2}) {
				t.Fatalf("fresh stream did not recover: %+v %v", p, e)
			}
			t.Logf("reason=%v stopped controls=0 upper=0 automatic_writes=0; fresh=200102", err)
		})
	}
}
