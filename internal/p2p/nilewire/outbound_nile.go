package nilewire

import (
	"errors"
	"fmt"
	"time"

	"github.com/Redchar1992/go-tron/internal/config"
)

var (
	ErrOutboundNileConfigRequired = errors.New("nilewire: an explicit Nile network configuration is required")
	ErrOutboundNileHelloNetwork   = errors.New("nilewire: local transport HELLO network does not match the verified Nile configuration")
)

// NewNileOutboundTransportForStaticPeer validates the caller's in-memory Nile
// configuration and requires local.NetworkID to equal its verified P2PVersion
// before constructing a timed static-peer flow. No configuration is retained
// or corrected. HELLO.Version, the RPC chain ID, genesis ID and node IDs are
// distinct fields. This local check does not verify the peer's network or
// replace external admission. Construction performs no transport I/O.
func NewNileOutboundTransportForStaticPeer(stream OutboundDeadlineStream, cfg *config.Config, local TransportHello, expectedPeerID []byte, admit OutboundAdmission, deadline time.Time) (*OutboundTransport, error) {
	return newNileOutboundTransportForStaticPeer(stream, cfg, local, expectedPeerID, admit, deadline, time.Now)
}

func newNileOutboundTransportForStaticPeer(stream OutboundDeadlineStream, cfg *config.Config, local TransportHello, expectedPeerID []byte, admit OutboundAdmission, deadline time.Time, now func() time.Time) (*OutboundTransport, error) {
	if cfg == nil {
		return nil, ErrOutboundNileConfigRequired
	}
	identity, err := cfg.NetworkIdentity()
	if err != nil {
		return nil, fmt.Errorf("nilewire: invalid Nile network configuration: %w", err)
	}
	if identity == nil || identity.Network != "nile" {
		return nil, ErrOutboundNileConfigRequired
	}
	if int(local.NetworkID) != identity.P2PVersion {
		return nil, fmt.Errorf("%w: got %d, want %d", ErrOutboundNileHelloNetwork, local.NetworkID, identity.P2PVersion)
	}
	// The static constructor encodes local by value and copies the target ID.
	// The existing flow subsequently compares against that encoded NetworkID.
	return newOutboundTransportForStaticPeer(stream, local, expectedPeerID, admit, deadline, now)
}
