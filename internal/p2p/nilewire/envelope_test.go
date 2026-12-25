package nilewire_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	"github.com/golang/snappy"
)

func TestTransportEnvelopeVersions(t *testing.T) {
	for _, tc := range []struct {
		name        string
		phase       nilewire.Phase
		local, peer int32
		wrapped     bool
	}{
		{"pre_both_one", nilewire.BeforeHandshake, 1, 1, false},
		{"post_0_0", nilewire.AfterHandshake, 0, 0, false},
		{"post_0_1", nilewire.AfterHandshake, 0, 1, false},
		{"post_1_0", nilewire.AfterHandshake, 1, 0, false},
		{"post_1_1", nilewire.AfterHandshake, 1, 1, true},
		{"post_higher", nilewire.AfterHandshake, 2, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := []byte{0x20}
			if tc.phase == nilewire.BeforeHandshake {
				message[0] = 0xfd // opaque outer marker, not a valid HELLO
			}
			want := bytes.Clone(message)
			if tc.wrapped {
				want = []byte{0x12, 0x01, 0x20} // omitted type 0, field 2 len 1
			}
			got, err := nilewire.EncodeTransportPayload(tc.phase, tc.local, tc.peer, message)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("wire=%x, err=%v, want=%x", got, err, want)
			}
			decoded, err := nilewire.DecodeTransportPayload(tc.phase, tc.local, tc.peer, want)
			if err != nil || !bytes.Equal(decoded, message) {
				t.Fatalf("message=%x, err=%v, want=%x", decoded, err, message)
			}
			if !tc.wrapped {
				opaque := []byte{0x12, 0x01, 0x20}
				if out, err := nilewire.DecodeTransportPayload(tc.phase, tc.local, tc.peer, opaque); err != nil || !bytes.Equal(out, opaque) {
					t.Fatalf("legacy path guessed an envelope: %x %v", out, err)
				}
			}
			t.Logf("phase=%d local=%d peer=%d wire=%x message=%x", tc.phase, tc.local, tc.peer, got, decoded)
		})
	}
}

func TestTransportEnvelopeFixedFrames(t *testing.T) {
	// Independent protobuf tags, length prefixes, and Snappy block:
	// type 1, block decoded length 16, literal 'A' then type-2 copy of
	// 15 bytes at offset 1. Neither encoder is used to build these frames.
	wire := []byte{3, 0x12, 1, 0x20, 10, 0x08, 1, 0x12, 6, 0x10, 0x00, 'A', 0x3a, 0x01, 0x00}
	d := nilewire.NewDecoder(cappedReader{bytes.NewReader(wire), 1})
	for i, want := range [][]byte{{0x20}, bytes.Repeat([]byte{'A'}, 16)} {
		payload, err := d.ReadFrame(nilewire.AfterHandshake)
		if err != nil {
			t.Fatal(err)
		}
		got, err := nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, payload)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("frame %d: got %x, %v; want %x", i, got, err, want)
		}
		clear(payload)
		if !bytes.Equal(got, want) {
			t.Fatal("decoded output aliases frame storage")
		}
		t.Logf("byte-split frame %d delivered %x exactly once", i, got)
	}
	wantError(t, d, nilewire.AfterHandshake, io.EOF)
	var out bytes.Buffer
	encoded, err := nilewire.EncodeTransportPayload(nilewire.AfterHandshake, 1, 1, []byte{0x20})
	if err != nil {
		t.Fatal(err)
	}
	if err := nilewire.WriteFrame(&out, nilewire.AfterHandshake, encoded); err != nil || !bytes.Equal(out.Bytes(), wire[:4]) {
		t.Fatalf("uncompressed output wire=%x, %v", out.Bytes(), err)
	}
}

func TestTransportEnvelopeUsesStrictlyShorterBlock(t *testing.T) {
	// These fixtures differ in copy length. The first ties the input
	// length, the second saves one byte before envelope overhead.
	for _, tc := range []struct {
		message    []byte
		compressed bool
		saved      int
	}{
		{[]byte("ABCDEABCDEfghijklmnopqrstuvwxyz"), false, 0},
		{[]byte("ABCDEFABCDEFghijklmnopqrstuvwxyz"), true, 1},
	} {
		block := snappy.Encode(nil, tc.message)
		if len(tc.message)-len(block) != tc.saved {
			t.Fatalf("bad pinned Snappy fixture %q: raw=%d compressed=%d", tc.message, len(tc.message), len(block))
		}
		want := wireBytes(nil, 0x12, tc.message)
		if tc.compressed {
			want = wireBytes([]byte{0x08, 0x01}, 0x12, block)
		}
		got, err := nilewire.EncodeTransportPayload(nilewire.AfterHandshake, 1, 1, tc.message)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("saved=%d: wire=%x err=%v want=%x", tc.saved, got, err, want)
		}
		t.Logf("original=%d block=%d wire=%d selected_snappy=%t", len(tc.message), len(block), len(got), tc.compressed)
	}
}

func TestTransportEnvelopeLengthBounds(t *testing.T) {
	const limit = 5 * 1024 * 1024
	if p, err := nilewire.EncodeTransportPayload(nilewire.BeforeHandshake, 1, 1, make([]byte, 1024)); p != nil || !errors.Is(err, nilewire.ErrTransportMessageSize) {
		t.Fatalf("pre-handshake message at limit: len=%d %v", len(p), err)
	}
	if p, err := nilewire.EncodeTransportPayload(nilewire.AfterHandshake, 1, 1, make([]byte, limit)); p != nil || !errors.Is(err, nilewire.ErrTransportMessageSize) {
		t.Fatalf("at decoded limit (even though highly compressible): len=%d %v", len(p), err)
	}
	message := bytes.Repeat([]byte{0x42}, limit-1)
	block := snappy.Encode(nil, message) // positive large bound; fixed small decode vector is separate
	got, err := nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, wireBytes([]byte{0x08, 1}, 0x12, block))
	if err != nil || !bytes.Equal(got, message) {
		t.Fatalf("limit-1 decoded: len=%d %v", len(got), err)
	}
	// Manually declare exactly 5 MiB in a tiny envelope, with no Snappy
	// body. The length error must win before decoding/allocating the body.
	atLimit := []byte{0x08, 1, 0x12, 4, 0x80, 0x80, 0xc0, 2}
	if p, err := nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, atLimit); p != nil || !errors.Is(err, nilewire.ErrTransportMessageSize) {
		t.Fatalf("at decoded limit: len=%d %v", len(p), err)
	}

	// Deterministic incompressible bytes; the four-byte length plus type-0
	// data tag cost 5, so the exact *wire* limit is reachable below the
	// message limit. Check both sides without using the production encoder
	// to compute the expected lengths.
	r := rand.New(rand.NewPCG(1, 2))
	for i := 0; i+8 <= len(message); i += 8 {
		binary.LittleEndian.PutUint64(message[i:], r.Uint64())
	}
	below := message[:limit-6]
	if wire, err := nilewire.EncodeTransportPayload(nilewire.AfterHandshake, 1, 1, below); err != nil ||
		len(wire) != limit-1 || wire[0] != 0x12 {
		t.Fatalf("limit-1 wire: len=%d %v", len(wire), err)
	}
	at := message[:limit-5]
	if p, err := nilewire.EncodeTransportPayload(nilewire.AfterHandshake, 1, 1, at); p != nil || !errors.Is(err, nilewire.ErrFrameTooLarge) {
		t.Fatalf("at wire limit: len=%d %v", len(p), err)
	}
	if p, err := nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, wireBytes(nil, 0x12, at)); p != nil || !errors.Is(err, nilewire.ErrFrameTooLarge) {
		t.Fatalf("received at wire limit: len=%d %v", len(p), err)
	}
	t.Logf("decoded and wire lengths independently tested: %d accepted, %d rejected", limit-1, limit)
}

func TestTransportEnvelopeInvalidAndFreshStream(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire []byte
		want error
	}{
		{"bare_application_in_envelope_mode", []byte{0x20}, nilewire.ErrTransportEnvelope},
		{"bare_outer_hello_in_envelope_mode", []byte{0xfd}, nilewire.ErrTransportEnvelope},
		{"truncated_protobuf", []byte{0x12, 2, 0x20}, nilewire.ErrTransportEnvelope},
		{"unsupported_enum", []byte{0x08, 2, 0x12, 1, 0x20}, nilewire.ErrTransportEncoding},
		{"broken_snappy_length", []byte{0x08, 1, 0x12, 1, 0x80}, nilewire.ErrTransportSnappy},
		{"broken_snappy_body", []byte{0x08, 1, 0x12, 2, 0x10, 0x00}, nilewire.ErrTransportSnappy},
		{"missing_data", []byte{0x08, 0}, nilewire.ErrEmptyTransportMessage},
		{"empty_snappy_result", []byte{0x08, 1, 0x12, 1, 0x00}, nilewire.ErrEmptyTransportMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := append([]byte{byte(len(tc.wire))}, tc.wire...)
			bad, err := nilewire.NewDecoder(bytes.NewReader(original)).ReadFrame(nilewire.AfterHandshake)
			if err != nil {
				t.Fatal(err)
			}
			if p, err := nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, bad); p != nil || !errors.Is(err, tc.want) {
				t.Fatalf("bad envelope delivered %x %v, want %v", p, err, tc.want)
			}
			fresh := nilewire.NewDecoder(bytes.NewReader([]byte{7, 0x08, 0, 0x12, 1, 0x20, 0x78, 0x2a}))
			payload, err := fresh.ReadFrame(nilewire.AfterHandshake)
			if err != nil {
				t.Fatal(err)
			}
			p, err := nilewire.DecodeTransportPayload(nilewire.AfterHandshake, 1, 1, payload) // explicit type 0 plus unknown field
			if err != nil || !bytes.Equal(p, []byte{0x20}) {
				t.Fatalf("new stream: %x %v", p, err)
			}
		})
	}
	wantError(t, nilewire.NewDecoder(bytes.NewReader([]byte{3, 0x12, 1})), nilewire.AfterHandshake, io.ErrUnexpectedEOF)
	if p, err := nilewire.DecodeTransportPayload(0, 1, 1, []byte{1}); p != nil || !errors.Is(err, nilewire.ErrInvalidPhase) {
		t.Fatalf("unknown phase: %x %v", p, err)
	}
}
