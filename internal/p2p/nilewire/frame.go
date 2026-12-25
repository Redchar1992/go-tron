// Package nilewire delimits opaque Nile transport payloads. It does not
// perform the transport handshake or interpret message types. The transport
// HANDSHAKE_HELLO (0xfd) is not the application P2P_HELLO (0x20); in
// particular, a frame from this package is not input to ReceiveSession.
package nilewire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
)

// Phase is supplied by the transport owner for each frame. Neither the
// prefix nor any payload can change it. The zero value is not a valid phase.
type Phase uint8

const (
	BeforeHandshake Phase = iota + 1
	AfterHandshake
)

var (
	ErrInvalidPhase  = errors.New("nilewire: transport phase required")
	ErrInvalidLength = errors.New("nilewire: invalid Varint32 length")
	ErrFrameTooLarge = errors.New("nilewire: payload reaches or exceeds phase limit")
)

const readBufferSize = 4096

// The fixed Nile decoder rejects equality. These bounds apply to the
// entire opaque payload, excluding its length prefix.
func exclusiveLimit(phase Phase) (int, error) {
	switch phase {
	case BeforeHandshake:
		return 1024, nil
	case AfterHandshake:
		return 5 * 1024 * 1024, nil
	default:
		return 0, ErrInvalidPhase
	}
}

// Decoder owns one input stream, including prefetched bytes. Call ReadFrame
// serially and do not also read from the underlying stream. After an input
// error, use a new Decoder on a new stream rather than resynchronizing.
type Decoder struct {
	in       *bufio.Reader
	terminal error
}

func NewDecoder(r io.Reader) *Decoder {
	return &Decoder{in: bufio.NewReaderSize(r, readBufferSize)}
}

// ReadFrame waits for one complete payload, across any number of short
// reads. A zero-length frame is distinct from EOF. A partial frame produces
// no payload and reports io.ErrUnexpectedEOF at end of input. The returned
// slice belongs to the caller. Deadline and cancellation policy belong to r.
func (d *Decoder) ReadFrame(phase Phase) ([]byte, error) {
	if d.terminal != nil {
		return nil, d.terminal
	}
	limit, err := exclusiveLimit(phase)
	if err != nil {
		return nil, err // no input consumed
	}
	n, err := readLength(d.in, limit)
	if err != nil {
		d.terminal = err
		return nil, err
	}
	if n == 0 {
		return []byte{}, nil
	}
	var payload []byte
	for offset := 0; offset < n; {
		// Peek bounds the staging buffer and handles empty underlying reads
		// without spinning indefinitely. A bare prefix allocates no body.
		size := min(n-offset, readBufferSize)
		chunk, err := d.in.Peek(size)
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			d.terminal = err
			return nil, err
		}
		if payload == nil {
			payload = make([]byte, n)
		}
		copy(payload[offset:], chunk)
		_, _ = d.in.Discard(size) // Peek succeeded: these bytes are buffered.
		offset += size
	}
	return payload, nil
}

func readLength(in *bufio.Reader, limit int) (int, error) {
	var n uint32
	for shift := uint(0); shift <= 28; shift += 7 {
		b, err := in.ReadByte()
		if err != nil {
			if shift != 0 && err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if shift == 28 && b > 0x07 {
			// Only nonnegative signed lengths are meaningful. Do not let
			// a continuation or out-of-range bits truncate into a small n.
			return 0, ErrInvalidLength
		}
		n |= uint32(b&0x7f) << shift
		if b&0x80 == 0 {
			if n >= uint32(limit) {
				return 0, ErrFrameTooLarge
			}
			return int(n), nil
		}
	}
	return 0, ErrInvalidLength
}

// WriteFrame writes the shortest Varint32 prefix followed by the opaque
// payload. A phase/size rejection writes nothing. On a write error the
// stream may contain an incomplete frame: do not retry on that stream.
func WriteFrame(w io.Writer, phase Phase, payload []byte) error {
	limit, err := exclusiveLimit(phase)
	if err != nil {
		return err
	}
	if len(payload) >= limit {
		return ErrFrameTooLarge
	}
	var prefix [binary.MaxVarintLen32]byte
	n := binary.PutUvarint(prefix[:], uint64(len(payload)))
	if err := writeExact(w, prefix[:n]); err != nil || len(payload) == 0 {
		return err
	}
	return writeExact(w, payload)
}

func writeExact(w io.Writer, p []byte) error {
	n, err := w.Write(p)
	if err == nil && n != len(p) {
		return io.ErrShortWrite
	}
	return err
}
