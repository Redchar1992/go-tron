package nilewire

import (
	"errors"
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"
)

const transportDisconnectTag = 0xfb

var (
	ErrTransportDisconnected        = errors.New("nilewire: peer sent transport DISCONNECT")
	ErrMalformedTransportDisconnect = errors.New("nilewire: malformed transport DISCONNECT")
	ErrOutboundDisconnectWrite      = errors.New("nilewire: WritePayload does not send transport DISCONNECT")
)

// TransportDisconnectError contains only the peer's reported Connect
// DisconnectReason. HasReason is false for an omitted proto3 field: its
// numeric default of zero is not evidence that the peer gave a reason.
// This value can be inspected with errors.As; it does not retain frame bytes.
type TransportDisconnectError struct {
	Reason    int32
	HasReason bool
}

var disconnectNames = [...]string{
	0:  "PEER_QUITING",
	1:  "BAD_PROTOCOL",
	2:  "TOO_MANY_PEERS",
	3:  "DUPLICATE_PEER",
	4:  "DIFFERENT_VERSION",
	5:  "RANDOM_ELIMINATION",
	6:  "EMPTY_MESSAGE",
	7:  "PING_TIMEOUT",
	8:  "DISCOVER_MODE",
	10: "NO_SUCH_MESSAGE",
	11: "BAD_MESSAGE",
	12: "TOO_MANY_PEERS_WITH_SAME_IP",
	13: "RECENT_DISCONNECT",
	14: "DUP_HANDSHAKE",
	15: "REQUESTED",
}

// ReasonName reports an explicitly present enum member. The declared
// UNKNOWN (255) is distinct from an unrecognized numeric value.
func (e TransportDisconnectError) ReasonName() (string, bool) {
	if !e.HasReason {
		return "", false
	}
	if e.Reason == 255 {
		return "UNKNOWN", true
	}
	if e.Reason < 0 || int(e.Reason) >= len(disconnectNames) {
		return "", false
	}
	name := disconnectNames[e.Reason]
	return name, name != ""
}

func (e TransportDisconnectError) Error() string {
	if !e.HasReason {
		return "nilewire: peer sent transport DISCONNECT (reason omitted)"
	}
	if name, ok := e.ReasonName(); ok {
		return fmt.Sprintf("nilewire: peer sent transport DISCONNECT (%s, %d)", name, e.Reason)
	}
	return fmt.Sprintf("nilewire: peer sent transport DISCONNECT (unrecognized reason %d)", e.Reason)
}

func (e TransportDisconnectError) Unwrap() error { return ErrTransportDisconnected }

// transportDisconnectError consumes the protobuf body after the tag. The
// fixed sources do not include P2pDisconnectMessage.valid(). Locally stop
// for every DISCONNECT tag, but distinguish malformed bodies from reasons.
func transportDisconnectError(body []byte) error {
	var notice TransportDisconnectError
	err := walkHelloFields(body, func(f helloField) error {
		if f.number != 1 {
			return nil // structurally valid unknown fields are discarded
		}
		if f.kind != protowire.VarintType {
			return ErrMalformedTransportDisconnect
		}
		reason := int32(f.value)
		// Preserve signed enum values without silently truncating overwide
		// input into a known reason. Canonical negative varints sign extend.
		if f.value > 0xffffffff && f.value != uint64(int64(reason)) {
			return ErrMalformedTransportDisconnect
		}
		notice.Reason, notice.HasReason = reason, true
		return nil
	})
	if err != nil {
		return ErrMalformedTransportDisconnect
	}
	return notice
}
