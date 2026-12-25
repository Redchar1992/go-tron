package nilewire_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type outboundCountReader struct {
	r           io.Reader
	calls, read int
}

func (r *outboundCountReader) Read(p []byte) (int, error) {
	r.calls++
	n, err := r.r.Read(p)
	r.read += n
	return n, err
}

func outboundLocal(t *testing.T, version int32) nilewire.TransportHello {
	t.Helper()
	return nilewire.TransportHello{From: nilewire.HelloEndpoint{IPv4: "192.0.2.1", IPv6: "2001:db8::1", Port: 18888,
		NodeID: [64]byte(helloUnhex(t, idHex))}, NetworkID: 11111, Timestamp: 123, Version: version}
}

func outboundVector(t *testing.T, version int32) []byte {
	t.Helper()
	p := helloUnhex(t, helloHex)
	if version == 0 {
		p = p[:len(p)-2] // omit the proto3 Version default
	}
	return p
}

func manualOutboundFrame(p []byte) []byte {
	return append(binary.AppendUvarint(nil, uint64(len(p))), p...)
}

func testOutbound(t *testing.T, r io.Reader, w io.Writer, local nilewire.TransportHello, admit nilewire.OutboundAdmission) *nilewire.OutboundTransport {
	t.Helper()
	o, err := nilewire.NewOutboundTransport(r, w, local, admit)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOutboundVersionTransitionKeepsOriginalBufferedStream(t *testing.T) {
	for _, tc := range []struct {
		name        string
		local, peer int32
		split       bool
		wire, want  []byte
	}{
		{"raw_0_0", 0, 0, false, []byte{3, 0x20, 1, 2}, []byte{0x20, 1, 2}},
		{"raw_0_1", 0, 1, true, []byte{3, 0x20, 1, 2}, []byte{0x20, 1, 2}},
		{"raw_1_0", 1, 0, false, []byte{3, 0x20, 1, 2}, []byte{0x20, 1, 2}},
		{"prefetched_type0", 1, 1, false, []byte{5, 0x12, 3, 0x20, 1, 2}, []byte{0x20, 1, 2}},
		{"split_snappy", 1, 1, true, []byte{10, 0x08, 1, 0x12, 6, 0x10, 0, 'A', 0x3a, 1, 0}, bytes.Repeat([]byte{'A'}, 16)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peerWire := manualOutboundFrame(outboundVector(t, tc.peer))
			wantLocal := manualOutboundFrame(outboundVector(t, tc.local))
			// Two independent post-HELLO vectors exercise the same fixed
			// versions more than once. None uses the encoder under test.
			stream := append(append(peerWire, tc.wire...), tc.wire...)
			underlying := bytes.NewReader(stream)
			r := &outboundCountReader{r: underlying}
			if tc.split {
				r.r = cappedReader{underlying, 1}
			}
			var w bytes.Buffer
			admissions := 0
			var o *nilewire.OutboundTransport
			o = testOutbound(t, r, &w, outboundLocal(t, tc.local), func(peer nilewire.TransportHello) (bool, error) {
				admissions++
				if o.Stage() != nilewire.OutboundAdmissionPending || peer != outboundLocal(t, tc.peer) || !bytes.Equal(w.Bytes(), wantLocal) {
					t.Fatalf("callback happened before HELLO write/check: stage=%d peer=%+v write=%x", o.Stage(), peer, w.Bytes())
				}
				return true, nil
			})
			if o.Stage() != nilewire.OutboundNew || w.Len() != 0 || r.calls != 0 {
				t.Fatal("construction performed stream I/O")
			}
			peer, err := o.ExchangeHello()
			if err != nil || o.Stage() != nilewire.OutboundPayloads || admissions != 1 {
				t.Fatalf("exchange: stage=%d peer=%+v calls=%d err=%v", o.Stage(), peer, admissions, err)
			}
			if tc.split && r.read != len(peerWire) || !tc.split && underlying.Len() != 0 {
				t.Fatalf("unexpected prefetch: read=%d remaining=%d", r.read, underlying.Len())
			}
			// The exposed peer value cannot change the internally pinned version.
			peer.Version = 99
			for i := 0; i < 2; i++ {
				p, err := o.ReadPayload()
				if err != nil || !bytes.Equal(p, tc.want) {
					t.Fatalf("message %d: %x %v, want %x", i, p, err, tc.want)
				}
			}
			if p, err := o.ReadPayload(); p != nil || !errors.Is(err, io.EOF) || o.Stage() != nilewire.OutboundStopped || admissions != 1 {
				t.Fatalf("no exactly-once framing/terminal EOF: %x %v", p, err)
			}
			t.Logf("local=%d peer=%d split=%t first=%x deliveries=2 admission_calls=1 stages=new,pending,payloads,stopped",
				tc.local, tc.peer, tc.split, tc.want)
		})
	}
}

func TestOutboundAdmissionRejectsWithoutDeliveringPrefetchedPayload(t *testing.T) {
	fault := errors.New("decision unavailable")
	for _, tc := range []struct {
		name      string
		extra     []byte
		nilGate   bool
		allowed   bool
		gateErr   error
		want      error
		wantCalls int
	}{
		{"wrong_network_beats_refusal", []byte{0x10, 7, 0x18, 3}, false, true, nil, nilewire.ErrHelloNetwork, 0},
		{"peer_refused", []byte{0x18, 3}, false, true, nil, nil, 0},
		{"no_admission", nil, true, false, nil, nilewire.ErrOutboundAdmissionRequired, 0},
		{"admission_refused", nil, false, false, nil, nilewire.ErrOutboundAdmissionRefused, 1},
		{"admission_error_even_if_allow", nil, false, true, fault, fault, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := append(manualOutboundFrame(append(outboundVector(t, 1), tc.extra...)), 5, 0x12, 3, 0x20, 1, 2)
			r := &outboundCountReader{r: bytes.NewReader(wire)}
			var w bytes.Buffer
			calls := 0
			var gate nilewire.OutboundAdmission
			if !tc.nilGate {
				gate = func(p nilewire.TransportHello) (bool, error) { calls++; return tc.allowed, tc.gateErr }
			}
			o := testOutbound(t, r, &w, outboundLocal(t, 1), gate)
			h, err := o.ExchangeHello()
			if tc.want == nil {
				var refusal *nilewire.HelloRefusedError
				if !errors.As(err, &refusal) || refusal.Code != 3 {
					t.Fatalf("peer's refusal not preserved: %v", err)
				}
			} else if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
			if h != (nilewire.TransportHello{}) || o.Stage() != nilewire.OutboundStopped || calls != tc.wantCalls || r.read != len(wire) {
				t.Fatalf("stage=%d reads=%d calls=%d peer=%+v", o.Stage(), r.read, calls, h)
			}
			reads, writes := r.calls, w.Len()
			if p, second := o.ReadPayload(); p != nil || second != err {
				t.Fatalf("reject handed off prefetched data: %x %v", p, second)
			}
			if _, second := o.ExchangeHello(); second != err || r.calls != reads || w.Len() != writes {
				t.Fatal("terminal reject reused the stream")
			}
			t.Logf("prefetched=%d calls=%d payloads=0 stage=stopped cause=%v", r.read, calls, err)
		})
	}
}

func TestOutboundOrderAndInterruptedHelloWrite(t *testing.T) {
	var w bytes.Buffer
	wire := append(manualOutboundFrame(outboundVector(t, 1)), 5, 0x12, 3, 0x20, 1, 2)
	fault := errors.New("interrupted HELLO write")
	for _, mode := range []string{"read_first", "repeat_exchange", "short_prefix", "body_error"} {
		t.Run(mode, func(t *testing.T) {
			w.Reset()
			r := &outboundCountReader{r: bytes.NewReader(wire)}
			calls, writes := 0, 0
			out := writeFunc(func(p []byte) (int, error) {
				writes++
				if mode == "short_prefix" {
					return 0, nil
				}
				if mode == "body_error" && writes == 2 {
					w.Write(p[:1])
					return 1, fault
				}
				return w.Write(p)
			})
			o := testOutbound(t, r, out, outboundLocal(t, 1), func(nilewire.TransportHello) (bool, error) { calls++; return true, nil })
			alias := *o // even another handle cannot restart the same stream
			var err, want error
			switch mode {
			case "read_first":
				p, readErr := alias.ReadPayload()
				if p != nil {
					t.Fatal("read out of order produced a payload")
				}
				err, want = readErr, nilewire.ErrOutboundOrder
			case "repeat_exchange":
				if _, err := o.ExchangeHello(); err != nil {
					t.Fatal(err)
				}
				_, err = alias.ExchangeHello()
				want = nilewire.ErrOutboundOrder
			case "short_prefix":
				_, err = o.ExchangeHello()
				want = io.ErrShortWrite
			case "body_error":
				_, err = o.ExchangeHello()
				want = fault
			}
			if !errors.Is(err, want) || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("stage=%d err=%v want=%v", o.Stage(), err, want)
			}
			if mode != "repeat_exchange" && (calls != 0 || r.calls != 0) {
				t.Fatal("invalid or incomplete write performed reads/admission")
			}
			nread, nwrites, ncalls := r.calls, writes, calls
			if p, e := o.ReadPayload(); p != nil || e != err {
				t.Fatalf("terminal stream produced bytes: %x %v", p, e)
			}
			if _, e := o.ExchangeHello(); e != err || r.calls != nread || writes != nwrites || calls != ncalls {
				t.Fatal("stopped stream was reused")
			}
			t.Logf("mode=%s writes=%d reader_calls=%d gates=%d payloads=0 stopped=%v", mode, writes, r.calls, calls, err)
		})
	}
	invalid := outboundLocal(t, 1)
	invalid.Code = nilewire.HelloTooManyPeers
	if s, err := nilewire.NewOutboundTransport(bytes.NewReader(wire), &w, invalid, nil); s != nil || !errors.Is(err, nilewire.ErrOutboundLocalHello) {
		t.Fatalf("outbound constructor accepted local refusal HELLO: %v %v", s, err)
	}
}

func TestOutboundInvalidFramesAndFreshRecovery(t *testing.T) {
	const success = "\x05\x12\x03\x20\x01\x02"
	for _, tc := range []struct {
		name       string
		peer, tail []byte
		failure    error
		gateCalls  int
	}{
		{"truncated_hello", []byte{0x68, 0xfd}, nil, io.ErrUnexpectedEOF, 0},
		{"oversize_hello", []byte{0x80, 0x08}, nil, nilewire.ErrFrameTooLarge, 0},
		{"wrong_hello_layer", []byte{1, 0x20}, nil, nilewire.ErrHelloType, 0},
		{"truncated_first", nil, []byte{5, 0x12, 3, 0x20}, io.ErrUnexpectedEOF, 1},
		{"oversize_first", nil, []byte{0x80, 0x80, 0xc0, 0x02}, nilewire.ErrFrameTooLarge, 1},
		{"broken_envelope", nil, []byte{2, 0x12, 3}, nilewire.ErrTransportEnvelope, 1},
		{"repeated_peer_hello", nil, []byte{3, 0x12, 1, 0xfd}, nilewire.ErrOutboundRepeatedHello, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w bytes.Buffer
			wire := append(bytes.Clone(tc.peer), tc.tail...)
			if tc.peer == nil {
				wire = append(manualOutboundFrame(outboundVector(t, 1)), tc.tail...)
			}
			calls := 0
			admit := func(nilewire.TransportHello) (bool, error) { calls++; return true, nil }
			o := testOutbound(t, bytes.NewReader(wire), &w, outboundLocal(t, 1), admit)
			_, err := o.ExchangeHello()
			if tc.gateCalls == 1 {
				if err != nil {
					t.Fatal(err)
				}
				var m []byte
				m, err = o.ReadPayload()
				if m != nil {
					t.Fatalf("partial or rejected message: %x", m)
				}
			}
			if !errors.Is(err, tc.failure) || calls != tc.gateCalls || o.Stage() != nilewire.OutboundStopped {
				t.Fatalf("got %v expected %v, calls=%d", err, tc.failure, calls)
			}
			if msg, again := o.ReadPayload(); msg != nil || again != err {
				t.Fatalf("error not terminal: %x %v", msg, again)
			}
			newWire := append(manualOutboundFrame(outboundVector(t, 1)), success...)
			fresh := testOutbound(t, bytes.NewReader(newWire), io.Discard, outboundLocal(t, 1), admit)
			if _, e := fresh.ExchangeHello(); e != nil {
				t.Fatal(e)
			}
			got, e := fresh.ReadPayload()
			if e != nil || !bytes.Equal(got, []byte{0x20, 1, 2}) || calls != tc.gateCalls+1 {
				t.Fatalf("fresh input failed: %x %v, calls=%d", got, e, calls)
			}
			t.Logf("stopped=%v failed_stream_payloads=0 gate_calls=%d; fresh_stream=%x", err, tc.gateCalls, got)
		})
	}
}
