package nilewire

import (
	"errors"
	"time"
)

var (
	ErrOutboundStaticPeerIDRequired  = errors.New("nilewire: static target requires a nonzero 64-byte node ID")
	ErrOutboundStaticLocalIDRequired = errors.New("nilewire: static target requires a nonzero local node ID")
	ErrOutboundStaticPeerSelf        = errors.New("nilewire: static target or peer declaration uses the local node ID")
	ErrOutboundStaticPeerMismatch    = errors.New("nilewire: peer node ID declaration does not match the static target")
)

// NewOutboundTransportForStaticPeer opts into checking a static target's
// declared node ID on an exclusive deadline-capable stream. The full target
// ID is copied on construction and compared against the same local identity
// sent in HELLO. A match is not authentication and still requires explicit
// admission. The absolute deadline has the same contract as
// NewOutboundTransportWithDeadline. Construction performs no I/O.
func NewOutboundTransportForStaticPeer(stream OutboundDeadlineStream, local TransportHello, expectedPeerID []byte, admit OutboundAdmission, deadline time.Time) (*OutboundTransport, error) {
	return newOutboundTransportForStaticPeer(stream, local, expectedPeerID, admit, deadline, time.Now)
}

func newOutboundTransportForStaticPeer(stream OutboundDeadlineStream, local TransportHello, expectedPeerID []byte, admit OutboundAdmission, deadline time.Time, now func() time.Time) (*OutboundTransport, error) {
	if len(expectedPeerID) != HelloNodeIDSize {
		return nil, ErrOutboundStaticPeerIDRequired
	}
	expected := [HelloNodeIDSize]byte(expectedPeerID)
	var zero [HelloNodeIDSize]byte
	if expected == zero {
		return nil, ErrOutboundStaticPeerIDRequired
	}
	if local.From.NodeID == zero {
		return nil, ErrOutboundStaticLocalIDRequired
	}
	if expected == local.From.NodeID {
		return nil, ErrOutboundStaticPeerSelf
	}
	if admit == nil {
		return nil, ErrOutboundAdmissionRequired
	}
	o, err := newOutboundTransportWithDeadline(stream, local, admit, deadline, now)
	if err != nil {
		return nil, err
	}
	o.stream.staticPeer = &outboundStaticPeer{local: local.From.NodeID, expected: expected}
	return o, nil
}

type outboundStaticPeer struct {
	local, expected [HelloNodeIDSize]byte
}

func (p *outboundStaticPeer) check(declared [HelloNodeIDSize]byte) error {
	if p == nil {
		return nil // existing constructors do not impose a static target
	}
	if declared == p.local {
		return ErrOutboundStaticPeerSelf
	}
	if declared != p.expected {
		return ErrOutboundStaticPeerMismatch
	}
	return nil
}
