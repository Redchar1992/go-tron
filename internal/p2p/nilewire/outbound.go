package nilewire

import (
	"errors"
	"fmt"
	"io"
	"time"
)

var (
	ErrOutboundOrder               = errors.New("nilewire: outbound operation out of order")
	ErrOutboundLocalHello          = errors.New("nilewire: outbound local HELLO requires NORMAL and an input and output stream")
	ErrOutboundAdmissionRequired   = errors.New("nilewire: explicit outbound admission required")
	ErrOutboundAdmissionRefused    = errors.New("nilewire: external outbound admission refused")
	ErrOutboundRepeatedHello       = errors.New("nilewire: repeated transport HELLO")
	ErrOutboundDisconnectRequested = errors.New("nilewire: local transport disconnect requested")
	ErrOutboundStoppedLocally      = errors.New("nilewire: outbound transport stopped locally")
)

// OutboundStage describes local codec progress, not a peer's live status.
type OutboundStage uint8

const (
	OutboundUninitialized OutboundStage = iota
	OutboundNew
	OutboundWritingHello
	OutboundReadingHello
	OutboundAdmissionPending
	OutboundPayloads
	OutboundStopped
)

// OutboundAdmission is supplied by the caller after the local protocol
// checks. Only true with a nil error permits payload reads. This component
// does not check liveness, authenticate, or register a peer.
// A synchronous callback must bound its own execution: the optional HELLO
// deadline is checked around the callback, but cannot interrupt it.
// The callback (like I/O) must not reenter operations on the stream.
type OutboundAdmission func(peer TransportHello) (allow bool, err error)

// OutboundTransport is a serial handle to one caller-owned I/O stream pair.
// It is not a connection. Keep it for the lifetime of the stream, including
// bytes prefetched during HELLO. Do not use the underlying I/O concurrently
// or reuse it after the handle stops. This type does not close either end.
type OutboundTransport struct{ stream *outboundStream }

type outboundStream struct {
	decoder                   *Decoder
	deadlineReader            *outboundDeadlineReader
	writer                    io.Writer
	localHello                []byte
	networkID                 int32
	localVersion, peerVersion int32
	admit                     OutboundAdmission
	staticPeer                *outboundStaticPeer
	deadline                  *outboundDeadline
	deadlineSource            *outboundDeadlineSource
	stage                     OutboundStage
	terminal                  error
}

// NewOutboundTransport takes the explicit local endpoint, version, network
// and timestamp from local. Its code must be NORMAL. No I/O is performed.
func NewOutboundTransport(r io.Reader, w io.Writer, local TransportHello, admit OutboundAdmission) (*OutboundTransport, error) {
	if r == nil || w == nil || local.Code != HelloNormal {
		return nil, ErrOutboundLocalHello
	}
	payload, err := EncodeTransportHello(BeforeHandshake, local)
	if err != nil {
		return nil, err
	}
	return &OutboundTransport{stream: &outboundStream{
		decoder: NewDecoder(r), writer: w, localHello: payload, networkID: local.NetworkID,
		localVersion: local.Version, admit: admit, stage: OutboundNew,
	}}, nil
}

func (o *OutboundTransport) Stage() OutboundStage {
	if o == nil || o.stream == nil {
		return OutboundUninitialized
	}
	return o.stream.stage
}

// StopLocally retires the shared transport, including all handle copies,
// without sending a notification, changing deadlines, or closing the caller's
// I/O. It returns the terminal cause: ErrOutboundStoppedLocally for a local
// stop, the original cause if already stopped, or ErrOutboundOrder for a
// nil or zero-value handle. Use it only between serial operations; it
// does not interrupt I/O or allow reentry from a callback.
func (o *OutboundTransport) StopLocally() error {
	if o == nil || o.stream == nil {
		return ErrOutboundOrder
	}
	return o.stream.stop(ErrOutboundStoppedLocally)
}

// ExchangeHello writes one pre-handshake HELLO before reading the peer's,
// enforcing the handshake deadline if bound by NewOutboundTransportWithDeadline.
// A parsed and matching peer HELLO alone never permits a payload read.
func (o *OutboundTransport) ExchangeHello() (TransportHello, error) {
	if err := o.expect(OutboundNew); err != nil {
		return TransportHello{}, err
	}
	s := o.stream
	s.stage = OutboundWritingHello
	if err := s.deadline.install(); err != nil {
		return TransportHello{}, s.stop(err)
	}
	if err := WriteFrame(s.deadline.guardWriter(s.writer), BeforeHandshake, s.localHello); err != nil {
		return TransportHello{}, s.stop(err)
	}
	if s.terminal != nil {
		return TransportHello{}, s.terminal
	}
	if err := s.deadline.check(); err != nil {
		return TransportHello{}, s.stop(err)
	}
	s.localHello = nil
	s.stage = OutboundReadingHello
	payload, err := s.readFrame(BeforeHandshake, s.deadline)
	if err != nil {
		return TransportHello{}, s.stop(err)
	}
	if err := s.deadline.check(); err != nil {
		return TransportHello{}, s.stop(err)
	}
	// A complete pre-handshake DISCONNECT is an explicit stop, not a bad
	// HELLO. This phase has no version envelope; do not skip to another frame.
	if len(payload) != 0 && payload[0] == transportDisconnectTag {
		return TransportHello{}, s.stop(transportDisconnectError(payload[1:]))
	}
	peer, err := DecodeTransportHello(BeforeHandshake, payload)
	if err == nil {
		err = CheckOutboundHello(peer, s.networkID)
	}
	if err != nil {
		return TransportHello{}, s.stop(err)
	}
	if err := s.deadline.check(); err != nil {
		return TransportHello{}, s.stop(err)
	}
	if err := s.staticPeer.check(peer.From.NodeID); err != nil {
		return TransportHello{}, s.stop(err)
	}
	s.stage = OutboundAdmissionPending
	if s.admit == nil {
		return TransportHello{}, s.stop(ErrOutboundAdmissionRequired)
	}
	allow, err := s.admit(peer)
	if err != nil {
		return TransportHello{}, s.stop(fmt.Errorf("nilewire: external outbound admission: %w", err))
	}
	if err := s.deadline.check(); err != nil {
		return TransportHello{}, s.stop(err)
	}
	if !allow {
		return TransportHello{}, s.stop(ErrOutboundAdmissionRefused)
	}
	if s.terminal != nil {
		return TransportHello{}, s.terminal
	}
	if err := s.deadline.clear(); err != nil {
		return TransportHello{}, s.stop(err)
	}
	s.deadline = nil
	s.admit = nil
	s.staticPeer = nil
	s.peerVersion = peer.Version
	s.stage = OutboundPayloads
	return peer, nil
}

// ReadPayload reads a complete post-HELLO message using the same decoder
// and the two versions fixed for this stream. A transport DISCONNECT stops
// both directions, without handing out its bytes. This compatibility path
// does not distinguish other transport controls from upper-layer payloads;
// use ReadClassified when that separation matters. A successful raw read
// is not evidence of application progress.
func (o *OutboundTransport) ReadPayload() ([]byte, error) {
	return o.readPayload(nil)
}

func (o *OutboundTransport) readPayload(d *outboundDeadline) ([]byte, error) {
	if err := o.expect(OutboundPayloads); err != nil {
		return nil, err
	}
	s := o.stream
	payload, err := s.readFrame(AfterHandshake, d)
	if err != nil {
		return nil, s.stop(err)
	}
	message, err := DecodeTransportPayload(AfterHandshake, s.localVersion, s.peerVersion, payload)
	if err != nil {
		return nil, s.stop(err)
	}
	switch message[0] {
	case transportHelloTag:
		return nil, s.stop(ErrOutboundRepeatedHello)
	case transportDisconnectTag:
		return nil, s.stop(transportDisconnectError(message[1:]))
	}
	return message, nil
}

// WritePayload writes one complete post-HELLO frame to the original writer
// with the versions fixed by ExchangeHello. Local message validation errors
// write nothing and allow a corrected message on the same stream. An error
// from the frame write stops both directions: do not retry or finish a
// potentially partial frame.
func (o *OutboundTransport) WritePayload(message []byte) error {
	return o.writePayload(message, nil)
}

// WritePayloadUntil sends one frame with an independent absolute deadline
// on the stream bound by NewOutboundTransportWithDeadline. The caller must
// not install other deadlines. An unsupported stream, zero deadline, or
// invalid message is a correctable local error with no I/O. An expired
// deadline or failed attempt stops both directions. An error after the
// write begins does not prove that the peer did not receive the frame.
func (o *OutboundTransport) WritePayloadUntil(message []byte, until time.Time) error {
	return o.writePayload(message, &until)
}

func (o *OutboundTransport) writePayload(message []byte, until *time.Time) error {
	if err := o.expect(OutboundPayloads); err != nil {
		return err
	}
	s := o.stream
	if len(message) != 0 {
		switch message[0] {
		case transportHelloTag:
			return ErrOutboundRepeatedHello
		case transportDisconnectTag:
			return ErrOutboundDisconnectWrite
		}
	}
	payload, err := EncodeTransportPayload(AfterHandshake, s.localVersion, s.peerVersion, message)
	if err != nil {
		return err
	}
	return s.writeOutboundFrame(payload, until)
}

// RequestDisconnect sends one transport REQUESTED notice on the admitted
// stream and stops the handle. Success means the frame was written, not
// that the peer received it. Subsequent operations report the local stop
// (ErrOutboundDisconnectRequested), or the first error if writing failed.
// This method does not close the caller's underlying I/O or wait for a reply.
func (o *OutboundTransport) RequestDisconnect() error {
	return o.requestDisconnect(nil)
}

// RequestDisconnectUntil writes at most one REQUESTED frame using the same
// deadline and failure rules as WritePayloadUntil. A completed request stops
// the local handle, including its copies. Neither success nor failure
// confirms what the peer received. It does not close the underlying I/O.
func (o *OutboundTransport) RequestDisconnectUntil(until time.Time) error {
	return o.requestDisconnect(&until)
}

func (o *OutboundTransport) requestDisconnect(until *time.Time) error {
	if err := o.expect(OutboundPayloads); err != nil {
		return err
	}
	s := o.stream
	// Connect.P2pDisconnectMessage: field 1 is a varint; REQUESTED is 15.
	payload, err := EncodeTransportPayload(AfterHandshake, s.localVersion, s.peerVersion, []byte{transportDisconnectTag, 0x08, 0x0f})
	if err != nil {
		return s.stop(err)
	}
	if err := s.writeOutboundFrame(payload, until); err != nil {
		return err
	}
	s.stop(ErrOutboundDisconnectRequested)
	return nil
}

func (o *OutboundTransport) expect(stage OutboundStage) error {
	if o == nil || o.stream == nil {
		return ErrOutboundOrder
	}
	s := o.stream
	if s.terminal != nil {
		return s.terminal
	}
	if s.stage != stage {
		return s.stop(ErrOutboundOrder)
	}
	return nil
}

func (s *outboundStream) stop(err error) error {
	if s.terminal == nil {
		s.terminal = err
		s.stage = OutboundStopped
		// The remaining prefetched bytes cannot be used after stopping.
		s.decoder, s.writer, s.localHello, s.admit = nil, nil, nil, nil
		s.deadlineReader = nil
		s.deadline = nil
		s.deadlineSource = nil
		s.staticPeer = nil
	}
	return s.terminal
}
