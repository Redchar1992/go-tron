package nilewire_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

func TestTransportDisconnectStopsBeforeQueuedPayload(t *testing.T) {
	for _, tc := range []struct {
		name       string
		peer       int32
		split      bool
		disconnect []byte
		next       []byte
	}{
		{"raw_v0", 0, false, []byte{3, 0xfb, 8, 7}, []byte{3, 0x20, 1, 2}},
		{"wrapped_v1", 1, false, []byte{5, 0x12, 3, 0xfb, 8, 7}, []byte{5, 0x12, 3, 0x20, 1, 2}},
		{"byte_split_raw", 0, true, []byte{3, 0xfb, 8, 7}, []byte{3, 0x20, 1, 2}},
		{"byte_split_wrapped", 1, true, []byte{5, 0x12, 3, 0xfb, 8, 7}, []byte{5, 0x12, 3, 0x20, 1, 2}},
		// Handwritten Snappy block: decoded length 3, one literal fb0807.
		{"wrapped_snappy_v1", 1, true, []byte{9, 8, 1, 0x12, 5, 3, 8, 0xfb, 8, 7}, []byte{5, 0x12, 3, 0x20, 1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hello := manualOutboundFrame(outboundVector(t, tc.peer))
			wire := append(append(bytes.Clone(hello), tc.disconnect...), tc.next...)
			underlying := bytes.NewReader(wire)
			r := &outboundCountReader{r: underlying}
			if tc.split {
				r.r = cappedReader{underlying, 1}
			}
			var w bytes.Buffer
			gates := 0
			allow := func(nilewire.TransportHello) (bool, error) { gates++; return true, nil }
			o := testOutbound(t, r, &w, outboundLocal(t, 1), allow)
			if _, err := o.ExchangeHello(); err != nil || o.Stage() != nilewire.OutboundPayloads {
				t.Fatalf("HELLO did not advance: %v", err)
			}
			helloWritten := w.Len()
			got, err := o.ReadPayload()
			var notice nilewire.TransportDisconnectError
			if got != nil || !errors.As(err, &notice) || !errors.Is(err, nilewire.ErrTransportDisconnected) ||
				!notice.HasReason || notice.Reason != 7 || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("disconnect result: msg=%x err=%v stage=%d", got, err, o.Stage())
			}
			if name, known := notice.ReasonName(); !known || name != "PING_TIMEOUT" {
				t.Fatalf("reason = %q known=%t", name, known)
			}
			wantRead := len(wire)
			if tc.split {
				wantRead -= len(tc.next)
			}
			if r.read != wantRead || w.Len() != helloWritten || gates != 1 {
				t.Fatal("unplanned I/O or a second admission decision during stop")
			}
			before := r.calls
			for range 2 {
				if p, e := o.ReadPayload(); p != nil || e != err {
					t.Fatalf("stopped read: %x %v", p, e)
				}
				if e := o.WritePayload([]byte{0x20, 1, 2}); e != err {
					t.Fatalf("stopped write: %v", e)
				}
			}
			if _, e := o.ExchangeHello(); e != err || before != r.calls || w.Len() != helloWritten {
				t.Fatal("stopped stream reused or answered DISCONNECT")
			}
			// Only an independently supplied fresh stream may resume.
			fresh := testOutbound(t, bytes.NewReader(append(bytes.Clone(hello), tc.next...)), &bytes.Buffer{}, outboundLocal(t, 1), allow)
			if _, e := fresh.ExchangeHello(); e != nil {
				t.Fatal(e)
			}
			if p, e := fresh.ReadPayload(); !bytes.Equal(p, []byte{0x20, 1, 2}) || e != nil || gates != 2 {
				t.Fatalf("fresh stream: %x %v, gates=%d", p, e, gates)
			}
			t.Logf("peer_v=%d split=%t read=%d/%d stage=stopped old_payloads=0 new_writes=0 reason=%v; fresh=200102", tc.peer, tc.split, r.read, len(wire), err)
		})
	}
}

func TestTransportDisconnectClassifiesBodyWithoutFalseDefault(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      []byte
		reason    int32
		present   bool
		knownName string
		malformed bool
	}{
		{"omitted", nil, 0, false, "", false},
		{"explicit_zero", []byte{8, 0}, 0, true, "PEER_QUITING", false},
		{"default_with_unknown_field", []byte{0x78, 1}, 0, false, "", false},
		{"unrecognized_9", []byte{8, 9}, 9, true, "", false},
		{"declared_unknown_255", []byte{8, 0xff, 1}, 255, true, "UNKNOWN", false},
		{"last_value_wins", []byte{8, 1, 8, 7}, 7, true, "PING_TIMEOUT", false},
		{"missing_varint", []byte{8}, 0, false, "", true},
		{"truncated_after_reason", []byte{8, 7, 0x12, 2, 1}, 0, false, "", true},
		{"reason_wrong_wire_type", []byte{0x0a, 1, 7}, 0, false, "", true},
		{"reason_width_overflow", []byte{8, 0x87, 0x80, 0x80, 0x80, 0x10}, 0, false, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := append(manualOutboundFrame(outboundVector(t, 0)), manualOutboundFrame(append([]byte{0xfb}, tc.body...))...)
			wire = append(wire, 3, 0x20, 1, 2)
			var w bytes.Buffer
			o := testOutbound(t, bytes.NewReader(wire), &w, outboundLocal(t, 1), func(nilewire.TransportHello) (bool, error) { return true, nil })
			if _, err := o.ExchangeHello(); err != nil {
				t.Fatal(err)
			}
			written := w.Len()
			msg, err := o.ReadPayload()
			if msg != nil || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("disconnect got through message=%x error=%v state=%d", msg, err, o.Stage())
			}
			var got nilewire.TransportDisconnectError
			if tc.malformed {
				if !errors.Is(err, nilewire.ErrMalformedTransportDisconnect) || errors.As(err, &got) || errors.Is(err, nilewire.ErrTransportDisconnected) {
					t.Fatalf("malformed body mislabeled: %v", err)
				}
			} else {
				if !errors.As(err, &got) || got.Reason != tc.reason || got.HasReason != tc.present {
					t.Fatalf("reason metadata %+v vs expected reason %d present=%t: %v", got, tc.reason, tc.present, err)
				}
				name, known := got.ReasonName()
				if name != tc.knownName || known != (tc.knownName != "") {
					t.Fatalf("known reason %q %t; want %q", name, known, tc.knownName)
				}
			}
			if p, e := o.ReadPayload(); p != nil || e != err {
				t.Fatalf("failed stream recovered: %x %v", p, e)
			}
			if e := o.WritePayload([]byte{0x20, 1, 2}); e != err || w.Len() != written {
				t.Fatalf("failed stream emitted bytes: %v", e)
			}
			t.Logf("stage=stopped reason=%v payloads=0 new_writes=0", err)
		})
	}
}

func TestTransportDisconnectRequiresLeadingTagAndLocalSendIsRejected(t *testing.T) {
	for _, version := range []int32{0, 1} {
		// A transport-shaped body starting with something other than 0xfb
		// is opaque, even when other bytes equal transport tags.
		const raw = "\x20\xfb\x08\x07"
		frame := []byte{4, 0x20, 0xfb, 0x08, 0x07}
		if version == 1 {
			frame = []byte{6, 0x12, 4, 0x20, 0xfb, 0x08, 0x07}
		}
		var w bytes.Buffer
		o := testOutbound(t, bytes.NewReader(append(manualOutboundFrame(outboundVector(t, version)), frame...)), &w, outboundLocal(t, 1),
			func(nilewire.TransportHello) (bool, error) { return true, nil })
		if _, err := o.ExchangeHello(); err != nil {
			t.Fatal(err)
		}
		start := w.Len()
		if err := o.WritePayload([]byte{0xfb, 8, 7}); !errors.Is(err, nilewire.ErrOutboundDisconnectWrite) || w.Len() != start || o.Stage() != nilewire.OutboundPayloads {
			t.Fatalf("local transport DISCONNECT bypassed validation: %v", err)
		}
		if got, err := o.ReadPayload(); string(got) != raw || err != nil || o.Stage() != nilewire.OutboundPayloads {
			t.Fatalf("non-leading marker changed behavior: %x %v", got, err)
		}
		if err := o.WritePayload([]byte(raw)); err != nil || !bytes.Equal(w.Bytes()[start:], frame) {
			t.Fatalf("ordinary message could not be written after local rejection: %x %v", w.Bytes()[start:], err)
		}
		t.Logf("peer_v=%d local_discard=0 bytes corrected=%x stage=payloads", version, w.Bytes()[start:])
	}
}
