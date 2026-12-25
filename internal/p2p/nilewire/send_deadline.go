package nilewire

import (
	"errors"
	"time"
)

var (
	ErrOutboundWriteDeadlineUnsupported = errors.New("nilewire: bounded write requires a dedicated deadline-capable stream")
	ErrOutboundWriteDeadlineRequired    = errors.New("nilewire: absolute outbound write deadline required")
)

// writeOutboundFrame takes an already validated, version-encoded payload.
// A nil deadline is reserved for the original untimed entry points.
func (s *outboundStream) writeOutboundFrame(payload []byte, until *time.Time) error {
	var d *outboundDeadline
	if until != nil {
		if s.deadlineSource == nil {
			return ErrOutboundWriteDeadlineUnsupported
		}
		if until.IsZero() {
			return ErrOutboundWriteDeadlineRequired
		}
		d = &outboundDeadline{
			outboundDeadlineSource: s.deadlineSource, at: *until, operation: "write", missing: ErrOutboundWriteDeadlineRequired,
		}
		if err := d.install(); err != nil {
			return s.stop(err)
		}
	}
	if err := WriteFrame(d.guardWriter(s.writer), AfterHandshake, payload); err != nil {
		return s.stop(err)
	}
	if s.terminal != nil {
		return s.terminal
	}
	if err := d.clear(); err != nil {
		return s.stop(err)
	}
	return nil
}
