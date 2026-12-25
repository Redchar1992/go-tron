package nilewire_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

const idHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f" +
	"202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f"

// Hand assembled from Connect.proto:12–18 and Discover.proto:6–11.
// This fixture does not call the encoder under test or import protowire.
const helloHex = "fd0a5e0a093139322e302e322e3110c893011a40" + idHex +
	"220b323030313a6462383a3a3110e756207b2801"

func helloUnhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTransportHelloFixedVectorThroughFrames(t *testing.T) {
	wire := helloUnhex(t, "68"+helloHex)
	d := nilewire.NewDecoder(cappedReader{bytes.NewReader(wire), 1})
	payload, err := d.ReadFrame(nilewire.BeforeHandshake)
	if err != nil || !bytes.Equal(payload, wire[1:]) {
		t.Fatalf("fragmented frame: len=%d, %v", len(payload), err)
	}
	h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, payload)
	want := nilewire.TransportHello{From: nilewire.HelloEndpoint{IPv4: "192.0.2.1", IPv6: "2001:db8::1", Port: 18888,
		NodeID: [64]byte(helloUnhex(t, idHex))}, NetworkID: 11111, Timestamp: 123, Version: 1}
	if err != nil || h != want {
		t.Fatalf("HELLO got %+v, %v; want %+v", h, err, want)
	}
	if err := nilewire.CheckOutboundHello(h, 11111); err != nil {
		t.Fatal(err)
	}
	encoded, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, want)
	if err != nil || !bytes.Equal(encoded, wire[1:]) {
		t.Fatalf("encode: %x %v, want %x", encoded, err, wire[1:])
	}
	var out bytes.Buffer
	if err := nilewire.WriteFrame(&out, nilewire.BeforeHandshake, encoded); err != nil || !bytes.Equal(out.Bytes(), wire) {
		t.Fatalf("frame: %x %v", out.Bytes(), err)
	}
	clear(payload)
	if h != want || !bytes.Equal(out.Bytes(), wire) {
		t.Fatal("decoded observations are not owned values")
	}
	wantError(t, d, nilewire.BeforeHandshake, io.EOF)
	t.Logf("fixed wire len=%d prefix=%02x type=fd net=%d code=%d ts=%d v=%d port=%d", len(wire), wire[0], h.NetworkID, h.Code, h.Timestamp, h.Version, h.From.Port)
}

func wireBytes(p []byte, tag byte, s []byte) []byte {
	p = append(p, tag)
	p = binary.AppendUvarint(p, uint64(len(s)))
	return append(p, s...)
}

func sourceEndpoint(ip4, ip6 string, port int64, idLen int) []byte {
	ep := wireBytes(nil, 0x0a, []byte(ip4))
	ep = binary.AppendUvarint(append(ep, 0x10), uint64(port))
	ep = wireBytes(ep, 0x1a, make([]byte, idLen))
	return wireBytes(ep, 0x22, []byte(ip6))
}

func TestTransportHelloEndpointPolicy(t *testing.T) {
	longest := "ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255"
	for _, tc := range []struct {
		name, ip4, ip6 string
		port           int64
		idLen          int
		want4, want6   string
	}{
		{"low_port_v4", "255.255.255.255", "", 1, 64, "255.255.255.255", ""},
		{"high_port_v6", "", longest, 65535, 64, "", longest},
		{"fallback", "not-an-ip", "::1", 18888, 64, "", "::1"},
		{"zero_first_octet", "0.1.2.3", "::1", 18888, 64, "", "::1"},
		{"scoped_dropped", "192.0.2.1", "fe80::1%en0", 18888, 64, "192.0.2.1", ""},
		{"scoped_only", "", "fe80::1%en0", 18888, 64, "", ""},
		{"scoped_over_limit", "192.0.2.1", "fe80::1%" + strings.Repeat("a", 38), 18888, 64, "", ""},
		{"both_absent", "", "", 18888, 64, "", ""},
		{"long_v4_with_v6", strings.Repeat("x", 16), "::1", 18888, 64, "", ""},
		{"bad_v6_with_v4", "192.0.2.1", "bad-v6", 18888, 64, "", ""},
		{"mapped_ipv6_outside_supported_subset", "192.0.2.1", "::ffff:192.0.2.1", 18888, 64, "", ""},
		{"hostname_is_not_address", "example.org", "", 18888, 64, "", ""},
		{"zero_port", "192.0.2.1", "", 0, 64, "", ""},
		{"negative_port", "192.0.2.1", "", -1, 64, "", ""},
		{"overflow_port", "192.0.2.1", "", 65536, 64, "", ""},
		{"short_id", "192.0.2.1", "", 1, 63, "", ""},
		{"long_id", "192.0.2.1", "", 1, 65, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := wireBytes([]byte{0xfd}, 0x0a, sourceEndpoint(tc.ip4, tc.ip6, tc.port, tc.idLen))
			h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, payload)
			if tc.want4 == "" && tc.want6 == "" {
				if !errors.Is(err, nilewire.ErrHelloEndpoint) {
					t.Fatalf("wanted endpoint rejection, got %+v %v", h, err)
				}
				return
			}
			if err != nil || h.From.IPv4 != tc.want4 || h.From.IPv6 != tc.want6 || h.From.Port != uint16(tc.port) {
				t.Fatalf("endpoint = %+v %v", h.From, err)
			}
			// All missing scalars default to zero; the caller must still choose
			// an expected network ID, including a deliberate zero if applicable.
			if h.NetworkID != 0 || h.Code != 0 || h.Timestamp != 0 || h.Version != 0 ||
				!errors.Is(nilewire.CheckOutboundHello(h, 11111), nilewire.ErrHelloNetwork) {
				t.Fatalf("proto3 defaults or network check differed: %+v", h)
			}
		})
	}
}

func TestTransportHelloOutboundChecks(t *testing.T) {
	base := helloUnhex(t, helloHex)
	for _, tc := range []struct {
		code  nilewire.HelloCode
		known bool
	}{
		{0, true}, {1, true}, {2, true}, {3, true}, {4, true}, {5, true}, {256, true}, {42, false}, {-1, false},
	} {
		// Duplicate scalar: proto3's last value wins. Wrong-network
		// precedence is pinned by HandshakeService.java:41–59.
		p := binary.AppendUvarint(append(bytes.Clone(base), 0x18), uint64(int64(tc.code)))
		h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, p)
		if err != nil || h.Code != tc.code || h.Code.Known() != tc.known {
			t.Fatalf("refusal is still structurally valid: code=%d got=%+v %v", tc.code, h, err)
		}
		wantEncoded := p
		if tc.code == 0 {
			wantEncoded = base
		} else {
			// Code (field 3) belongs before timestamp/version in our encoder.
			wantEncoded = append(bytes.Clone(base[:len(base)-4]), p[len(base):]...)
			wantEncoded = append(wantEncoded, base[len(base)-4:]...)
		}
		if got, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, h); err != nil || !bytes.Equal(got, wantEncoded) {
			t.Fatalf("code=%d did not encode as the source field: %x %v", tc.code, got, err)
		}
		if err := nilewire.CheckOutboundHello(h, 7); !errors.Is(err, nilewire.ErrHelloNetwork) {
			t.Fatalf("network check did not precede refusal: %v", err)
		}
		err = nilewire.CheckOutboundHello(h, 11111)
		if tc.code == 0 {
			if err != nil {
				t.Fatal(err)
			}
		} else {
			var refusal *nilewire.HelloRefusedError
			if !errors.As(err, &refusal) || refusal.Code != tc.code {
				t.Fatalf("wanted original code %d, got %v", tc.code, err)
			}
		}
	}
	// No proven positive-version or freshness rule. int32/int64 -1 are
	// expressed by ten-byte sign-extended protobuf varints, not ZigZag.
	signed := append(bytes.Clone(base), helloUnhex(t, "20ffffffffffffffffff0128ffffffffffffffffff01")...)
	h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, signed)
	if err != nil || h.Timestamp != -1 || h.Version != -1 || nilewire.CheckOutboundHello(h, 11111) != nil {
		t.Fatalf("invented a value range or misread signed fields: %+v %v", h, err)
	}
	encoded, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, h)
	if err != nil || !bytes.Equal(encoded, append(bytes.Clone(base[:len(base)-4]), signed[len(base):]...)) {
		t.Fatalf("non-proto3 signed encoding: %x %v", encoded, err)
	}
}

func TestTransportHelloUnknownAndMissingFields(t *testing.T) {
	base := helloUnhex(t, helloHex)
	// Append unknown outer and nested fields within the transport size cap.
	// Also split Endpoint over two appearances (protobuf message merge).
	ep := append(bytes.Clone(base[3:3+0x5e]), 0x78, 0x42)
	wire := wireBytes([]byte{0xfd}, 0x0a, ep[:11])
	wire = wireBytes(wire, 0x0a, ep[11:])
	wire = append(wire, base[3+0x5e:]...)
	wire = append(wire, 0xc2, 0x3e, 2, 0xcc, 0xdd) // field 1000, bytes
	h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, wire)
	if err != nil {
		t.Fatal(err)
	}
	got, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, h)
	if err != nil || !bytes.Equal(got, base) {
		t.Fatalf("unknown fields or merged endpoint changed known fields: %x %v", got, err)
	}
	for _, p := range [][]byte{{0xfd}, {0xfd, 0x0a, 0}, wireBytes([]byte{0xfd}, 0x0a, []byte{0x10, 1})} {
		if _, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, p); !errors.Is(err, nilewire.ErrHelloEndpoint) {
			t.Fatalf("accepted missing endpoint data in %x: %v", p, err)
		}
	}
}

func TestTransportHelloRejectsWrongLayerDamageAndRecovers(t *testing.T) {
	base := helloUnhex(t, helloHex)
	for _, tc := range []struct {
		name    string
		payload []byte
		want    error
	}{
		{"application_hello", append([]byte{0x20}, base[1:]...), nilewire.ErrHelloType},
		{"truncated_nested_message", []byte{0xfd, 0x0a, 4, 0x10, 1}, nilewire.ErrHelloProto},
		{"truncated_unknown", append(bytes.Clone(base), 0xc2, 0x3e, 2, 0xff), nilewire.ErrHelloProto},
		{"bad_tag", []byte{0xfd, 0x00}, nilewire.ErrHelloProto},
		{"empty", nil, nilewire.ErrHelloType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := append([]byte{byte(len(tc.payload))}, tc.payload...) // all below 128
			payload, err := nilewire.NewDecoder(bytes.NewReader(wire)).ReadFrame(nilewire.BeforeHandshake)
			if err != nil {
				t.Fatal(err)
			}
			if h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, payload); h != (nilewire.TransportHello{}) || !errors.Is(err, tc.want) {
				t.Fatalf("wanted no decoded HELLO, %v; got %+v %v", tc.want, h, err)
			}
			fresh := nilewire.NewDecoder(bytes.NewReader(helloUnhex(t, "68"+helloHex)))
			payload, err = fresh.ReadFrame(nilewire.BeforeHandshake)
			if err != nil {
				t.Fatal(err)
			}
			h, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, payload)
			if err != nil || nilewire.CheckOutboundHello(h, 11111) != nil {
				t.Fatalf("fresh stream did not recover: %+v %v", h, err)
			}
		})
	}
	if _, err := nilewire.DecodeTransportHello(nilewire.AfterHandshake, base); !errors.Is(err, nilewire.ErrInvalidPhase) {
		t.Fatalf("decoded transport HELLO without pre-handshake phase: %v", err)
	}
	if _, err := nilewire.EncodeTransportHello(nilewire.AfterHandshake, nilewire.TransportHello{}); !errors.Is(err, nilewire.ErrInvalidPhase) {
		t.Fatalf("encoded transport HELLO without pre-handshake phase: %v", err)
	}
	if payload, err := nilewire.EncodeTransportHello(nilewire.BeforeHandshake, nilewire.TransportHello{}); payload != nil || !errors.Is(err, nilewire.ErrHelloEndpoint) {
		t.Fatalf("missing endpoint encoded a partial HELLO: %x %v", payload, err)
	}
	if _, err := nilewire.DecodeTransportHello(nilewire.BeforeHandshake, append(bytes.Clone(base), make([]byte, 1024-len(base))...)); !errors.Is(err, nilewire.ErrFrameTooLarge) {
		t.Fatalf("direct decoder exceeded pre-handshake limit: %v", err)
	}
	wantError(t, nilewire.NewDecoder(bytes.NewReader([]byte{0x68, 0xfd})), nilewire.BeforeHandshake, io.ErrUnexpectedEOF)
}
