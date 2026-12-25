package p2p

import (
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	nileDepartureMessage byte = 0x21

	NileSyncInvalidDeparture NileSyncReason = "invalid_nile_disconnect"
)

// NilePeerDeparture is the local disposition for an already retired,
// exactly named connection. It is not a wire reply. Stage is that
// connection's previous role. HasReason distinguishes an omitted proto3
// default from an explicit zero; KnownReason means defined in the enum,
// not that the peer's statement is true.
type NilePeerDeparture struct {
	Source      NileSyncSource
	Stage       NileSourceStage
	Reason      core.ReasonCode
	HasReason   bool
	KnownReason bool
}

func (d NilePeerDeparture) Error() string {
	if !d.HasReason {
		return "peer departed (REQUESTED default)"
	}
	if !d.KnownReason {
		return fmt.Sprintf("peer departed (unrecognized reason %d)", d.Reason)
	}
	return fmt.Sprintf("peer departed (%s)", d.Reason)
}

func decodeNileDeparture(message []byte) (NilePeerDeparture, error) {
	invalid := func() (NilePeerDeparture, error) {
		return NilePeerDeparture{}, nileSyncReject(NileSyncInvalidDeparture, NileIgnoreSyncMessage,
			"expected the proto3 default or one canonical nonnegative int32 reason field")
	}
	// One type byte, one field tag and at most five bytes for a positive int32.
	// Java's decoder need not apply these local canonical-shape limits.
	if len(message) == 0 || len(message) > 7 || message[0] != nileDepartureMessage {
		return invalid()
	}
	if len(message) == 1 {
		return NilePeerDeparture{Reason: core.ReasonCode_REQUESTED, KnownReason: true}, nil
	}
	if message[1] != 0x08 { // DisconnectMessage.reason, field 1, varint
		return invalid()
	}
	code, n := protowire.ConsumeVarint(message[2:])
	if n != len(message)-2 || n != protowire.SizeVarint(code) || code >= 1<<31 {
		return invalid()
	}
	reason := core.ReasonCode(code)
	return NilePeerDeparture{Reason: reason, HasReason: true,
		KnownReason: reason.Descriptor().Values().ByNumber(reason.Number()) != nil}, nil
}

func (c *NileSourceCoordinator) receiveDeparture(source NileSyncSource, message []byte) (NileSessionMessages, error) {
	d, err := decodeNileDeparture(message)
	if err != nil {
		return NileSessionMessages{}, err
	}
	stage, err := c.departureStage(source)
	if err != nil {
		return NileSessionMessages{}, err
	}
	d.Source, d.Stage = source, stage
	// The cause is a copy for diagnostic status. Retirement, backoff and
	// saved-announcement recovery are exactly the same as on connection loss.
	if err := c.disconnectSource(source, d); err != nil {
		return NileSessionMessages{}, err
	}
	return NileSessionMessages{Departure: &d}, nil
}

// Both pending HELLO and admitted peers have a registered connection that
// can leave. Unlike a sync claim, this does not require reading chain state.
// Do not reclassify an already due timeout as peer departure. For a
// buffered limited candidate, the due local stop can also be observed here.
func (c *NileSourceCoordinator) departureStage(source NileSyncSource) (NileSourceStage, error) {
	expired := func() (NileSourceStage, error) {
		return "", nileSyncReject(NileSyncTimedOut, NileIgnoreSyncMessage, "departure arrived at or after the applicable deadline")
	}
	if w := c.announcements; w != nil {
		peer, err := c.lookupAnnouncer(w, source)
		if err != nil {
			return "", err
		}
		now := c.sync.now()
		h := c.announcementHandoff
		if h != nil && (h.closed || !now.Before(h.due)) {
			return expired()
		}
		if !peer.helloDue.IsZero() {
			if !now.Before(peer.helloDue) {
				return expired()
			}
			return NileSourceHello, nil
		}
		if h != nil {
			return NileSourceConsumer, nil
		}
		if f := w.fetch; f != nil && source == f.source {
			if !now.Before(f.until) {
				_ = c.checkBufferedAnnouncementDeadline(w, now)
				return expired()
			}
			if f.batch.received != 0 {
				return NileSourceBatch, nil
			}
			return NileSourceBlocks, nil
		}
		return NileSourceAnnouncements, nil
	}
	a, err := c.current(source)
	if err != nil {
		return "", err
	}
	if !c.sync.now().Before(a.deadline) {
		return expired()
	}
	if stage := nileSourceStage(a.phase); stage != NileSourcePaused {
		return stage, nil
	}
	return "", nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "not an attached history phase")
}
