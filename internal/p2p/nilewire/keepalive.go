package nilewire

import (
	"errors"
	"os"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

var (
	ErrTransportKeepAliveProto     = errors.New("nilewire: malformed transport keepalive protobuf")
	ErrTransportKeepAliveTimestamp = errors.New("nilewire: invalid transport keepalive timestamp")
)

const keepAliveFutureMillis = 1000

// ValidatedKeepAlive is a Ping or Pong whose body and claimed timestamp
// passed the local checks. It is not a liveness or synchronization proof.
type ValidatedKeepAlive struct {
	Kind            TransportControlKind
	TimestampMillis int64
}

// ValidatedClassifiedMessage has exactly one populated field on success.
// Status remains an unverified control classification, and upper-layer
// bytes remain opaque. KeepAlive is only for validated transport Ping/Pong.
type ValidatedClassifiedMessage struct {
	KeepAlive         *ValidatedKeepAlive
	UnverifiedControl *TransportControl
	UpperPayload      []byte
}

// ReadValidatedClassifiedUntil consumes one frame on the same admitted
// stream as ReadClassifiedUntil. For Ping and Pong it samples the stream's
// local clock as soon as the classified read completes, before clearing
// the deadline. It does not reply or change any synchronization state.
func (o *OutboundTransport) ReadValidatedClassifiedUntil(until time.Time) (ValidatedClassifiedMessage, error) {
	if err := o.expect(OutboundPayloads); err != nil {
		return ValidatedClassifiedMessage{}, err
	}
	s := o.stream
	if s.deadlineSource == nil {
		return ValidatedClassifiedMessage{}, ErrOutboundReadDeadlineUnsupported
	}
	if until.IsZero() {
		return ValidatedClassifiedMessage{}, ErrOutboundReadDeadlineRequired
	}
	d := outboundDeadline{
		outboundDeadlineSource: s.deadlineSource, at: until, operation: "read", missing: ErrOutboundReadDeadlineRequired,
	}
	if err := d.install(); err != nil {
		return ValidatedClassifiedMessage{}, s.stop(err)
	}
	m, err := o.readClassified(&d)
	if err != nil {
		return ValidatedClassifiedMessage{}, err
	}
	var result ValidatedClassifiedMessage
	var validationErr error
	switch {
	case m.Control == nil:
		result.UpperPayload = m.UpperPayload
	case m.Control.Kind == TransportPing || m.Control.Kind == TransportPong:
		arrived := d.now()
		if !arrived.Before(until) {
			return ValidatedClassifiedMessage{}, s.stop(os.ErrDeadlineExceeded)
		}
		var timestamp int64
		timestamp, validationErr = validateKeepAliveTimestamp(m.Control.Body, arrived)
		if validationErr == nil {
			result.KeepAlive = &ValidatedKeepAlive{Kind: m.Control.Kind, TimestampMillis: timestamp}
		}
	default:
		result.UnverifiedControl = m.Control
	}
	// Keep the classified read's timeout and deadline-reset errors ahead
	// of body validation. No classified or validated result escapes either.
	if err := d.clear(); err != nil {
		return ValidatedClassifiedMessage{}, s.stop(err)
	}
	if validationErr != nil {
		return ValidatedClassifiedMessage{}, s.stop(validationErr)
	}
	return result, nil
}

func validateKeepAliveTimestamp(body []byte, arrived time.Time) (int64, error) {
	var timestamp int64
	err := walkHelloFields(body, func(f helloField) error {
		if f.number == 1 && f.kind == protowire.VarintType {
			// Proto3 singular scalar: the last matching field wins.
			timestamp = int64(f.value)
		}
		return nil // well-formed unknown fields are ignored
	})
	if err != nil {
		return 0, ErrTransportKeepAliveProto
	}
	// For a positive timestamp this subtraction cannot overflow, and the
	// comparison is equivalent to timestamp <= localUnixMillis + 1000.
	if timestamp <= 0 || arrived.Before(time.UnixMilli(timestamp-keepAliveFutureMillis)) {
		return 0, ErrTransportKeepAliveTimestamp
	}
	return timestamp, nil
}
