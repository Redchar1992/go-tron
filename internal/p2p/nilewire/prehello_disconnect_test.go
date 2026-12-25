package nilewire_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func TestPreHelloDisconnectStopsWithoutSkippingFirstFrame(t *testing.T) {
	// Both later frames are legitimate on a fresh stream after the usual
	// external decision. No negative case may instead skip to these bytes.
	follow := append(manualOutboundFrame(outboundVector(t, 1)), 5, 0x12, 3, 0x20, 1, 2)
	for _, tc := range []struct {
		name    string
		first   []byte
		want    error
		reason  int32
		present bool
		label   string
		alone   bool // a physically incomplete frame ends here, not followed by valid bytes
	}{
		{"too_many_peers", []byte{3, 0xfb, 8, 2}, nilewire.ErrTransportDisconnected, 2, true, "TOO_MANY_PEERS", false},
		{"bad_message", []byte{3, 0xfb, 8, 11}, nilewire.ErrTransportDisconnected, 11, true, "BAD_MESSAGE", false},
		{"malformed_reason", []byte{2, 0xfb, 8}, nilewire.ErrMalformedTransportDisconnect, 0, false, "", false},
		{"upper_tag", []byte{1, 0x22}, nilewire.ErrHelloType, 0, false, "", false},
		{"reason_omitted", []byte{1, 0xfb}, nilewire.ErrTransportDisconnected, 0, false, "", false},
		{"reason_unknown", []byte{3, 0xfb, 8, 9}, nilewire.ErrTransportDisconnected, 9, true, "", false},
		{"wrapped_disconnect_is_not_unwrapped", []byte{5, 0x12, 3, 0xfb, 8, 2}, nilewire.ErrHelloType, 0, false, "", false},
		{"empty_frame", []byte{0}, nilewire.ErrHelloType, 0, false, "", false},
		{"at_pre_handshake_limit", []byte{0x80, 0x08}, nilewire.ErrFrameTooLarge, 0, false, "", false},
		{"truncated_prefix", []byte{0x80}, io.ErrUnexpectedEOF, 0, false, "", true},
		{"truncated_frame_body", []byte{3, 0xfb, 8}, io.ErrUnexpectedEOF, 0, false, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, split := range []bool{false, true} {
				wire := bytes.Clone(tc.first)
				if !tc.alone {
					wire = append(wire, follow...)
				}
				r := &outboundCountReader{r: bytes.NewReader(wire)}
				if split {
					r.r = cappedReader{r.r, 1}
				}
				var w bytes.Buffer
				admissions, writes := 0, 0
				allow := func(nilewire.TransportHello) (bool, error) { admissions++; return true, nil }
				out := writeFunc(func(p []byte) (int, error) { writes++; return w.Write(p) })
				o := testOutbound(t, r, out, outboundLocal(t, 1), allow)
				wantLocal := manualOutboundFrame(outboundVector(t, 1))
				h, err := o.ExchangeHello()
				if h != (nilewire.TransportHello{}) || !errors.Is(err, tc.want) || o.Stage() != nilewire.OutboundStopped ||
					admissions != 0 || writes != 2 || !bytes.Equal(w.Bytes(), wantLocal) {
					t.Fatalf("split=%t wrong result: peer=%+v err=%v want=%v stage=%d gate=%d writes=%d",
						split, h, err, tc.want, o.Stage(), admissions, writes)
				}
				var notice nilewire.TransportDisconnectError
				if tc.want == nilewire.ErrTransportDisconnected {
					if !errors.As(err, &notice) || notice.Reason != tc.reason || notice.HasReason != tc.present {
						t.Fatalf("lost reason: %+v, %v", notice, err)
					}
					if label, known := notice.ReasonName(); label != tc.label || known != (tc.label != "") {
						t.Fatalf("reason label = %q known=%t (want %q)", label, known, tc.label)
					}
				} else if errors.As(err, &notice) {
					t.Fatalf("invented a reported reason: %+v", notice)
				}
				wantRead := len(wire)
				if split {
					wantRead = len(tc.first)
				}
				if r.read != wantRead {
					t.Fatalf("split=%t read=%d want %d (total=%d)", split, r.read, wantRead, len(wire))
				}
				reads := r.calls
				if p, e := o.ReadPayload(); p != nil || e != err {
					t.Fatalf("old raw read: %x %v", p, e)
				}
				if p, e := o.ReadClassified(); !emptyClassified(p) || e != err {
					t.Fatalf("old classified read: %+v %v", p, e)
				}
				if e := o.WritePayload([]byte{0x20, 1, 2}); e != err {
					t.Fatalf("old write: %v", e)
				}
				if _, e := o.ExchangeHello(); e != err || reads != r.calls || admissions != 0 || writes != 2 || !bytes.Equal(w.Bytes(), wantLocal) {
					t.Fatal("terminal reason was not sticky or some old-stream I/O escaped")
				}
				fresh := testOutbound(t, bytes.NewReader(follow), io.Discard, outboundLocal(t, 1), allow)
				if _, e := fresh.ExchangeHello(); e != nil || admissions != 1 {
					t.Fatalf("fresh HELLO recovery: %v, admissions=%d", e, admissions)
				}
				if p, e := fresh.ReadClassified(); e != nil || p.Control != nil || !bytes.Equal(p.UpperPayload, []byte{0x20, 1, 2}) {
					t.Fatalf("fresh payload: %+v, %v", p, e)
				}
				t.Logf("split=%t stage=stopped read=%d/%d local_hello_bytes=%d old_admission=0 old_payloads=0 replies=0 err=%v; fresh=200102",
					split, r.read, len(wire), w.Len(), err)
			}
		})
	}
}

func TestPreHelloDisconnectDoesNotChangeHelloCodecOrRefusalOrder(t *testing.T) {
	if h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, []byte{0xfb, 8, 2}); h != (nilewire.TransportHello{}) || !errors.Is(err, nilewire.ErrHelloType) {
		t.Fatalf("standalone HELLO decoder changed behavior: %+v %v", h, err)
	}
	for _, wrongNet := range []bool{true, false} {
		// This is a genuine HELLO with a refusal code, not a DISCONNECT.
		p := append(outboundVector(t, 1), 0x18, 1)
		if wrongNet {
			p = append(p, 0x10, 7)
		}
		var w bytes.Buffer
		admissions := 0
		o := testOutbound(t, bytes.NewReader(manualOutboundFrame(p)), &w, outboundLocal(t, 1), func(nilewire.TransportHello) (bool, error) {
			admissions++
			return true, nil
		})
		_, err := o.ExchangeHello()
		if wrongNet {
			if !errors.Is(err, nilewire.ErrHelloNetwork) {
				t.Fatalf("wrong network no longer precedes HELLO refusal: %v", err)
			}
		} else {
			var refusal *nilewire.HelloRefusedError
			if !errors.As(err, &refusal) || refusal.Code != 1 || errors.Is(err, nilewire.ErrTransportDisconnected) {
				t.Fatalf("HELLO refusal confused with transport DISCONNECT: %v", err)
			}
		}
		if admissions != 0 || o.Stage() != nilewire.OutboundStopped || !bytes.Equal(w.Bytes(), manualOutboundFrame(outboundVector(t, 1))) {
			t.Fatalf("invalid HELLO advanced to admission or changed writes: %v", err)
		}
		t.Logf("wrong_net=%t HELLO refusal case stage=stopped admission=0 err=%v", wrongNet, err)
	}
}
