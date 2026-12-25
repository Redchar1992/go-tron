package nilewire

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"unicode"

	"google.golang.org/protobuf/encoding/protowire"
)

const (
	transportHelloTag = 0xfd
	HelloNodeIDSize   = 64
)

var (
	ErrHelloType     = errors.New("nilewire: expected transport HELLO (0xfd)")
	ErrHelloProto    = errors.New("nilewire: malformed transport HELLO protobuf")
	ErrHelloEndpoint = errors.New("nilewire: invalid transport HELLO endpoint")
	ErrHelloNetwork  = errors.New("nilewire: transport HELLO network mismatch")
)

// HelloCode is the raw HelloMessage.code, not Connect.DisconnectReason.
type HelloCode int32

const (
	HelloNormal            HelloCode = 0
	HelloTooManyPeers      HelloCode = 1
	HelloDifferentVersion  HelloCode = 2
	HelloTimeBanned        HelloCode = 3
	HelloDuplicatePeer     HelloCode = 4
	HelloTooManyWithSameIP HelloCode = 5
	HelloUnknown           HelloCode = 256
)

func (c HelloCode) Known() bool {
	return (c >= HelloNormal && c <= HelloTooManyWithSameIP) || c == HelloUnknown
}

type HelloRefusedError struct{ Code HelloCode }

func (e *HelloRefusedError) Error() string {
	return fmt.Sprintf("nilewire: transport HELLO refused (code %d)", e.Code)
}

// HelloEndpoint contains usable textual IP literals and the advertised ID
// and port. An advertised ID is not authenticated by decoding this message.
type HelloEndpoint struct {
	IPv4, IPv6 string
	Port       uint16
	NodeID     [HelloNodeIDSize]byte
}

// TransportHello is the pre-handshake HELLO. The scalars retain the signed
// proto3 types and zero defaults. Version and Timestamp are observations,
// not a negotiated version or a clock/latency assertion.
type TransportHello struct {
	From      HelloEndpoint
	NetworkID int32
	Code      HelloCode
	Timestamp int64
	Version   int32
}

// CheckOutboundHello applies only the visible outbound network and refusal
// gates, in that order. A nil result allows further admission checks; it
// does not establish a connection or complete the transport handshake.
func CheckOutboundHello(h TransportHello, expectedNetworkID int32) error {
	if _, err := usableEndpoint(h.From.IPv4, h.From.IPv6, int32(h.From.Port), h.From.NodeID[:]); err != nil {
		return err
	}
	if h.NetworkID != expectedNetworkID {
		return fmt.Errorf("%w: expected %d, got %d", ErrHelloNetwork, expectedNetworkID, h.NetworkID)
	}
	if h.Code != HelloNormal {
		return &HelloRefusedError{Code: h.Code}
	}
	return nil
}

// DecodeTransportHello reads one already deframed payload. It validates the
// endpoint and preserves the network and refusal code even when an outbound
// client must stop. Unknown protobuf fields are not retained.
func DecodeTransportHello(phase Phase, payload []byte) (TransportHello, error) {
	if phase != BeforeHandshake {
		return TransportHello{}, ErrInvalidPhase
	}
	limit, _ := exclusiveLimit(phase)
	if len(payload) >= limit {
		return TransportHello{}, ErrFrameTooLarge
	}
	if len(payload) == 0 || payload[0] != transportHelloTag {
		return TransportHello{}, ErrHelloType
	}
	var h TransportHello
	var ip4, ip6, nodeID []byte
	var port int32
	if err := walkHelloFields(payload[1:], func(f helloField) error {
		if f.number == 1 && f.kind == protowire.BytesType {
			// Singular proto3 submessages merge if repeated. Keep raw fields
			// until the merge is complete and validate the resulting endpoint.
			return walkHelloFields(f.data, func(e helloField) error {
				switch {
				case e.number == 1 && e.kind == protowire.BytesType:
					ip4 = e.data
				case e.number == 2 && e.kind == protowire.VarintType:
					port = int32(e.value)
				case e.number == 3 && e.kind == protowire.BytesType:
					nodeID = e.data
				case e.number == 4 && e.kind == protowire.BytesType:
					ip6 = e.data
				}
				return nil
			})
		}
		if f.kind == protowire.VarintType {
			switch f.number {
			case 2:
				h.NetworkID = int32(f.value)
			case 3:
				h.Code = HelloCode(f.value)
			case 4:
				h.Timestamp = int64(f.value)
			case 5:
				h.Version = int32(f.value)
			}
		}
		return nil
	}); err != nil {
		return TransportHello{}, err
	}
	var err error
	h.From, err = usableEndpoint(string(ip4), string(ip6), port, nodeID)
	if err != nil {
		return TransportHello{}, err
	}
	return h, nil
}

// EncodeTransportHello returns an opaque payload including 0xfd, but not the
// P43 size prefix. Caller supplies all scalars, including the network ID.
// Optional unusable addresses are omitted by endpoint normalization.
func EncodeTransportHello(phase Phase, h TransportHello) ([]byte, error) {
	if phase != BeforeHandshake {
		return nil, ErrInvalidPhase
	}
	ep, err := usableEndpoint(h.From.IPv4, h.From.IPv6, int32(h.From.Port), h.From.NodeID[:])
	if err != nil {
		return nil, err
	}
	var endpoint []byte
	if ep.IPv4 != "" {
		endpoint = helloBytes(endpoint, 1, []byte(ep.IPv4))
	}
	endpoint = helloVarint(endpoint, 2, int64(ep.Port))
	endpoint = helloBytes(endpoint, 3, ep.NodeID[:])
	if ep.IPv6 != "" {
		endpoint = helloBytes(endpoint, 4, []byte(ep.IPv6))
	}
	data := helloBytes([]byte{transportHelloTag}, 1, endpoint)
	data = helloVarint(data, 2, int64(h.NetworkID))
	data = helloVarint(data, 3, int64(h.Code))
	data = helloVarint(data, 4, h.Timestamp)
	data = helloVarint(data, 5, int64(h.Version))
	return data, nil // endpoint bounds and fixed-width scalars keep this below 1024
}

func usableEndpoint(ip4, ip6 string, port int32, nodeID []byte) (HelloEndpoint, error) {
	if len(ip4) > 15 || len(ip6) > 45 || port < 1 || port > 65535 || len(nodeID) != HelloNodeIDSize {
		return HelloEndpoint{}, ErrHelloEndpoint
	}
	if a, err := netip.ParseAddr(ip4); err != nil || !a.Is4() || a.As4()[0] == 0 {
		ip4 = "" // bounded invalid IPv4 may fall back to valid IPv6
	}
	if ip6 != "" {
		a, err := netip.ParseAddr(ip6)
		if err != nil || !a.Is6() || strings.IndexFunc(a.Zone(), unicode.IsSpace) >= 0 {
			return HelloEndpoint{}, ErrHelloEndpoint
		}
		if a.Zone() != "" {
			ip6 = "" // the sender's interface name is not usable remotely
		} else if a.Is4In6() {
			// Do not normalize a mapped literal into a different address
			// family using JVM-specific rules. Outside the verified subset.
			return HelloEndpoint{}, ErrHelloEndpoint
		}
	}
	if ip4 == "" && ip6 == "" {
		return HelloEndpoint{}, ErrHelloEndpoint
	}
	ep := HelloEndpoint{IPv4: ip4, IPv6: ip6, Port: uint16(port)}
	copy(ep.NodeID[:], nodeID)
	return ep, nil
}

type helloField struct {
	number protowire.Number
	kind   protowire.Type
	value  uint64
	data   []byte
}

func walkHelloFields(data []byte, visit func(helloField) error) error {
	for len(data) > 0 {
		number, kind, n := protowire.ConsumeTag(data)
		if n < 0 || !number.IsValid() {
			return ErrHelloProto
		}
		data = data[n:]
		f := helloField{number: number, kind: kind}
		switch kind {
		case protowire.BytesType:
			f.data, n = protowire.ConsumeBytes(data)
		case protowire.VarintType:
			f.value, n = protowire.ConsumeVarint(data)
		default:
			n = protowire.ConsumeFieldValue(number, kind, data)
		}
		if n < 0 {
			return ErrHelloProto
		}
		if err := visit(f); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func helloBytes(dst []byte, number protowire.Number, data []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(dst, number, protowire.BytesType), data)
}

func helloVarint(dst []byte, number protowire.Number, v int64) []byte {
	if v == 0 {
		return dst // proto3 scalar default
	}
	return protowire.AppendVarint(protowire.AppendTag(dst, number, protowire.VarintType), uint64(v))
}
