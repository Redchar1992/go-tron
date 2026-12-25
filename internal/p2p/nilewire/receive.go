package nilewire

import (
	"errors"
	"time"
)

var (
	ErrOutboundReadDeadlineUnsupported = errors.New("nilewire: bounded read requires a dedicated deadline-capable stream")
	ErrOutboundReadDeadlineRequired    = errors.New("nilewire: absolute outbound read deadline required")
)

// TransportControlKind identifies a transport control by its first byte.
// These are not the upper-layer keepalive tags.
type TransportControlKind byte

const (
	TransportPing   TransportControlKind = 0xff
	TransportPong   TransportControlKind = 0xfe
	TransportStatus TransportControlKind = 0xfc
)

// TransportControl holds only a tag classification and the opaque bytes
// after that tag. No body field or peer state has been validated.
type TransportControl struct {
	Kind TransportControlKind
	Body []byte
}

// ClassifiedMessage holds exactly one of Control or UpperPayload on a
// successful read. UpperPayload is untouched and unverified; its presence
// does not establish application progress. On error neither is present.
type ClassifiedMessage struct {
	Control      *TransportControl
	UpperPayload []byte
}

// ReadClassified reads a single frame from the same admitted stream as
// ReadPayload. It keeps terminal HELLO/DISCONNECT handling and separates
// non-terminal controls after version decoding. It never answers controls,
// reads a clock, or updates peer state. Each read consumes exactly one frame
// on success, even when the result is a control with no upper-layer bytes.
func (o *OutboundTransport) ReadClassified() (ClassifiedMessage, error) {
	return o.readClassified(nil)
}

func (o *OutboundTransport) readClassified(d *outboundDeadline) (ClassifiedMessage, error) {
	message, err := o.readPayload(d)
	if err != nil {
		return ClassifiedMessage{}, err
	}
	switch kind := TransportControlKind(message[0]); kind {
	case TransportPing, TransportPong, TransportStatus:
		return ClassifiedMessage{Control: &TransportControl{Kind: kind, Body: message[1:]}}, nil
	default:
		return ClassifiedMessage{UpperPayload: message}, nil
	}
}

// ReadClassifiedUntil reads one classified frame with an absolute deadline
// on the same stream bound by NewOutboundTransportWithDeadline. The caller
// must not install other deadlines. The HELLO deadline is not reused.
// An unsupported stream or zero deadline is a local call error without I/O
// or a state change. An expired deadline or failed attempt stops the handle
// (including copies); the caller must dispose of the stream. The deadline is
// cleared before a successful result is returned, including for cached frames.
func (o *OutboundTransport) ReadClassifiedUntil(until time.Time) (ClassifiedMessage, error) {
	if err := o.expect(OutboundPayloads); err != nil {
		return ClassifiedMessage{}, err
	}
	s := o.stream
	if s.deadlineSource == nil {
		return ClassifiedMessage{}, ErrOutboundReadDeadlineUnsupported
	}
	if until.IsZero() {
		return ClassifiedMessage{}, ErrOutboundReadDeadlineRequired
	}
	d := outboundDeadline{
		outboundDeadlineSource: s.deadlineSource, at: until, operation: "read", missing: ErrOutboundReadDeadlineRequired,
	}
	if err := d.install(); err != nil {
		return ClassifiedMessage{}, s.stop(err)
	}
	message, err := o.readClassified(&d)
	if err != nil {
		return ClassifiedMessage{}, err // preserve the stream's first read/protocol cause
	}
	if err := d.clear(); err != nil {
		return ClassifiedMessage{}, s.stop(err)
	}
	return message, nil
}
