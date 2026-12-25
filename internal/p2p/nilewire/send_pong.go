package nilewire

import (
	"errors"
	"math"
	"time"
)

var ErrOutboundPongClock = errors.New("nilewire: Pong requires a positive, representable local Unix millisecond")

// WritePongUntil explicitly writes one bounded transport Pong with the
// stream's local wall clock. It accepts no incoming timestamp or body and
// does not infer liveness or schedule a response. A missing deadline or
// unusable clock is a local error without I/O; a failed write follows the
// same terminal and uncertain-delivery rules as WritePayloadUntil.
func (o *OutboundTransport) WritePongUntil(until time.Time) error {
	timestamp, err := o.keepAliveWriteTimestamp(until, ErrOutboundPongClock)
	if err != nil {
		return err
	}
	return o.WritePayloadUntil(helloVarint([]byte{byte(TransportPong)}, 1, timestamp), until)
}

func (o *OutboundTransport) keepAliveWriteTimestamp(until time.Time, invalidClock error) (int64, error) {
	if err := o.expect(OutboundPayloads); err != nil {
		return 0, err
	}
	source := o.stream.deadlineSource
	if source == nil {
		return 0, ErrOutboundWriteDeadlineUnsupported
	}
	if until.IsZero() {
		return 0, ErrOutboundWriteDeadlineRequired
	}
	if source.now == nil {
		return 0, invalidClock
	}
	now := source.now()
	// Check before UnixMilli: an unrepresentable time must not yield a
	// wrapped positive timestamp. Sub-millisecond fractions are truncated.
	if now.Before(time.UnixMilli(1)) || !now.Before(time.UnixMilli(math.MaxInt64).Add(time.Millisecond)) {
		return 0, invalidClock
	}
	return now.UnixMilli(), nil
}
