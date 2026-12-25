package nilewire

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

var ErrOutboundHelloDeadlineRequired = errors.New("nilewire: absolute outbound HELLO deadline required")

// OutboundDeadlineStream is both ends of one caller-owned stream. SetDeadline
// must promptly apply an absolute deadline to both reads and writes; a zero
// time clears that deadline.
type OutboundDeadlineStream interface {
	io.ReadWriter
	SetDeadline(time.Time) error
}

// NewOutboundTransportWithDeadline binds one absolute HELLO deadline to an
// exclusive stream with no existing deadlines. It performs no I/O. The
// stream must honor SetDeadline even for pending I/O. ExchangeHello installs
// the deadline before the first write and clears it before enabling payload
// I/O; a zero or expired deadline stops the handle without transferring bytes.
// Expiration detected by this handle reports os.ErrDeadlineExceeded. After
// failure the handle neither cleans up deadlines nor closes the stream; the
// caller owns disposal and must not reuse it. The caller must independently
// bound the synchronous admission callback.
func NewOutboundTransportWithDeadline(stream OutboundDeadlineStream, local TransportHello, admit OutboundAdmission, deadline time.Time) (*OutboundTransport, error) {
	return newOutboundTransportWithDeadline(stream, local, admit, deadline, time.Now)
}

func newOutboundTransportWithDeadline(stream OutboundDeadlineStream, local TransportHello, admit OutboundAdmission, deadline time.Time, now func() time.Time) (*OutboundTransport, error) {
	reader := &outboundDeadlineReader{reader: stream}
	o, err := NewOutboundTransport(reader, stream, local, admit)
	if err != nil {
		return nil, err
	}
	source := &outboundDeadlineSource{set: stream.SetDeadline, now: now}
	o.stream.deadlineReader = reader
	o.stream.deadlineSource = source
	o.stream.deadline = &outboundDeadline{
		outboundDeadlineSource: source, at: deadline, operation: "HELLO", missing: ErrOutboundHelloDeadlineRequired,
	}
	return o, nil
}

type outboundDeadlineSource struct {
	set func(time.Time) error
	now func() time.Time
}

type outboundDeadline struct {
	*outboundDeadlineSource
	at        time.Time
	operation string
	missing   error
}

func (d *outboundDeadline) check() error {
	if d == nil {
		return nil // the original, explicitly untimed constructor
	}
	if d.at.IsZero() {
		return d.missing
	}
	if !d.now().Before(d.at) {
		return os.ErrDeadlineExceeded
	}
	return nil
}

func (d *outboundDeadline) install() error {
	if err := d.check(); err != nil || d == nil {
		return err
	}
	if err := d.set(d.at); err != nil {
		return fmt.Errorf("nilewire: set outbound %s deadline: %w", d.operation, err)
	}
	return d.check()
}

func (d *outboundDeadline) clear() error {
	if err := d.check(); err != nil || d == nil {
		return err
	}
	if err := d.set(time.Time{}); err != nil {
		return fmt.Errorf("nilewire: clear outbound %s deadline: %w", d.operation, err)
	}
	return d.check()
}

// The guard sits under the original buffered decoder for the lifetime of
// the stream. Only actual underlying reads consult the active frame budget;
// already buffered bytes and the decoder itself are not replaced.
type outboundDeadlineReader struct {
	reader   io.Reader
	deadline *outboundDeadline
}

func (r *outboundDeadlineReader) Read(p []byte) (int, error) {
	if err := r.deadline.check(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func (s *outboundStream) readFrame(phase Phase, d *outboundDeadline) ([]byte, error) {
	if d == nil {
		return s.decoder.ReadFrame(phase)
	}
	r := s.deadlineReader
	r.deadline = d
	defer func() { r.deadline = nil }()
	return s.decoder.ReadFrame(phase)
}

func (d *outboundDeadline) guardWriter(w io.Writer) io.Writer {
	if d == nil {
		return w
	}
	return outboundDeadlineWriter{writer: w, deadline: d}
}

type outboundDeadlineWriter struct {
	writer   io.Writer
	deadline *outboundDeadline
}

func (w outboundDeadlineWriter) Write(p []byte) (int, error) {
	// A prefix reported as written at the deadline must not start a payload
	// write. WriteFrame still owns framing and the original short-write policy.
	if err := w.deadline.check(); err != nil {
		return 0, err
	}
	return w.writer.Write(p)
}
