package nilewire

import (
	"errors"
	"time"
)

var ErrOutboundPingClock = errors.New("nilewire: Ping requires a positive, representable local Unix millisecond")

// WritePingUntil explicitly writes one bounded transport Ping using the
// stream's local wall clock. It neither waits for a reply nor infers
// liveness. WritePayloadUntil owns deadline, framing and stop semantics.
func (o *OutboundTransport) WritePingUntil(until time.Time) error {
	timestamp, err := o.keepAliveWriteTimestamp(until, ErrOutboundPingClock)
	if err != nil {
		return err
	}
	return o.WritePayloadUntil(helloVarint([]byte{byte(TransportPing)}, 1, timestamp), until)
}
