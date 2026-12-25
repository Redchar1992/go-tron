package nilewire

import (
	"errors"
	"fmt"
	"time"
)

var ErrOutboundUpperTransportTag = errors.New("nilewire: transport tag is not an upper-layer payload")

// WriteUpperPayloadUntil sends one opaque upper-layer message via the
// existing bounded write. It rejects known transport tags before encoding
// or setting a deadline, without stopping an admitted stream. It does not
// inspect body bytes or validate the application message. A stopped
// transport still returns its original terminal cause.
func (o *OutboundTransport) WriteUpperPayloadUntil(message []byte, until time.Time) error {
	if err := o.expect(OutboundPayloads); err != nil {
		return err
	}
	if len(message) != 0 {
		switch message[0] {
		case byte(TransportPing), byte(TransportPong), byte(TransportStatus), transportHelloTag, transportDisconnectTag:
			return fmt.Errorf("%w: 0x%02x", ErrOutboundUpperTransportTag, message[0])
		}
	}
	return o.WritePayloadUntil(message, until)
}
