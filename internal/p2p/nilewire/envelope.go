package nilewire

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/golang/snappy"
	"google.golang.org/protobuf/encoding/protowire"
)

var (
	ErrEmptyTransportMessage = errors.New("nilewire: empty transport message")
	ErrTransportMessageSize  = errors.New("nilewire: original or decoded message reaches or exceeds phase limit")
	ErrTransportEnvelope     = errors.New("nilewire: malformed transport envelope")
	ErrTransportEncoding     = errors.New("nilewire: unsupported transport envelope encoding")
	ErrTransportSnappy       = errors.New("nilewire: malformed Snappy block")
)

func usesEnvelope(phase Phase, localVersion, peerVersion int32) bool {
	return phase == AfterHandshake && localVersion >= 1 && peerVersion >= 1
}

// EncodeTransportPayload produces one opaque payload for WriteFrame. State
// and both versions come from the caller, not from sniffing message bytes.
// In envelope mode even uncompressed data uses Connect.CompressMessage.
func EncodeTransportPayload(phase Phase, localVersion, peerVersion int32, message []byte) ([]byte, error) {
	limit, err := exclusiveLimit(phase)
	if err != nil {
		return nil, err
	}
	if err := checkMessageSize(len(message), limit); err != nil {
		return nil, err
	}
	if !usesEnvelope(phase, localVersion, peerVersion) {
		return bytes.Clone(message), nil
	}
	// Source compares the two data lengths, not the encoded envelope sizes.
	// The input bound above also bounds Snappy's temporary output buffer.
	block := snappy.Encode(nil, message)
	data, compressed := message, len(block) < len(message)
	size := 1 // field 2 tag
	if compressed {
		data = block
		size += 2 // field 1 tag and enum value 1
	}
	size += protowire.SizeBytes(len(data))
	if size >= limit {
		return nil, ErrFrameTooLarge
	}
	out := make([]byte, 0, size)
	if compressed {
		out = protowire.AppendVarint(protowire.AppendTag(out, 1, protowire.VarintType), 1)
	}
	// Type 0 is the proto3 default and need not be serialized.
	return protowire.AppendBytes(protowire.AppendTag(out, 2, protowire.BytesType), data), nil
}

// DecodeTransportPayload reads a single deframed payload. Wire size is
// checked separately from decoded size. It returns no bytes on failure and
// makes no admission or message-type decision. Do not feed opaque P43
// payloads directly to an application dispatcher.
func DecodeTransportPayload(phase Phase, localVersion, peerVersion int32, payload []byte) ([]byte, error) {
	limit, err := exclusiveLimit(phase)
	if err != nil {
		return nil, err
	}
	if len(payload) >= limit {
		return nil, ErrFrameTooLarge
	}
	if len(payload) == 0 {
		return nil, ErrEmptyTransportMessage
	}
	if !usesEnvelope(phase, localVersion, peerVersion) {
		return bytes.Clone(payload), nil
	}

	var kind int32
	var data []byte
	if err := walkHelloFields(payload, func(f helloField) error {
		switch {
		case f.number == 1 && f.kind == protowire.VarintType:
			kind = int32(f.value) // protobuf enum field
		case f.number == 2 && f.kind == protowire.BytesType:
			data = f.data
		}
		return nil
	}); err != nil {
		return nil, ErrTransportEnvelope
	}

	switch kind {
	case 0:
		if err := checkMessageSize(len(data), limit); err != nil {
			return nil, err
		}
		return bytes.Clone(data), nil
	case 1:
		// DecodedLen only reads the block header. Check it before letting
		// Decode allocate, and never hand out a partially decoded message.
		n, err := snappy.DecodedLen(data)
		if err != nil {
			return nil, ErrTransportSnappy
		}
		if err := checkMessageSize(n, limit); err != nil {
			return nil, err
		}
		decoded, err := snappy.Decode(nil, data)
		if err != nil || len(decoded) != n {
			return nil, ErrTransportSnappy
		}
		return decoded, nil
	default:
		// Local fail-closed policy for undefined CompressType values.
		return nil, fmt.Errorf("%w: %d", ErrTransportEncoding, kind)
	}
}

func checkMessageSize(n, limit int) error {
	if n == 0 {
		return ErrEmptyTransportMessage
	}
	if n >= limit {
		return ErrTransportMessageSize
	}
	return nil
}
