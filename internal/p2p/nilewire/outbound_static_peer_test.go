package nilewire

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"slices"
	"testing"
	"time"
)

// This fixed vector uses the same manually assembled HELLO fixture as P52,
// with the peer fields replaced at their audited wire offsets. No encoder
// under test constructs the bytes supplied to the reader.
func staticPeerHello(id [HelloNodeIDSize]byte, network, code, ipLast byte, shortID bool) []byte {
	_, wire := helloDeadlineVector(1)
	wire[14] = ipLast                        // last digit of the IPv4 text
	copy(wire[19:19+HelloNodeIDSize], id[:]) // endpoint field #3
	wire[84] = network                       // HELLO field #2
	if code != 0 {
		wire = append(wire, 0x18, code) // optional HELLO field #3
		wire[0] += 2
	}
	if shortID {
		wire = append(wire[:82], wire[83:]...)
		wire[0]--  // frame length
		wire[3]--  // endpoint length
		wire[18]-- // node ID length
	}
	return wire
}

func staticPeerTestIO(wire []byte) *sendDeadlineIO {
	return &sendDeadlineIO{receiveDeadlineIO: &receiveDeadlineIO{
		now: time.Unix(100, 0), chunks: [][]byte{wire},
	}}
}

func TestOutboundStaticPeerInvalidConfigurationDoesNotUseIO(t *testing.T) {
	h, hello := helloDeadlineVector(1)
	var other [HelloNodeIDSize]byte
	other[len(other)-1] = 9
	normalAdmission := func(TransportHello) (bool, error) {
		t.Error("invalid policy invoked external admission")
		return false, nil
	}
	for _, tc := range []struct {
		name     string
		id       []byte
		local    [HelloNodeIDSize]byte
		gate     OutboundAdmission
		noStream bool
		want     error
	}{
		{"absent_target", nil, h.From.NodeID, normalAdmission, false, ErrOutboundStaticPeerIDRequired},
		{"short_target", other[1:], h.From.NodeID, normalAdmission, false, ErrOutboundStaticPeerIDRequired},
		{"long_target", append(bytes.Clone(other[:]), 1), h.From.NodeID, normalAdmission, false, ErrOutboundStaticPeerIDRequired},
		{"zero_target", make([]byte, HelloNodeIDSize), h.From.NodeID, normalAdmission, false, ErrOutboundStaticPeerIDRequired},
		{"zero_local", other[:], [HelloNodeIDSize]byte{}, normalAdmission, false, ErrOutboundStaticLocalIDRequired},
		{"self_target", h.From.NodeID[:], h.From.NodeID, normalAdmission, false, ErrOutboundStaticPeerSelf},
		{"no_external_admission", other[:], h.From.NodeID, nil, false, ErrOutboundAdmissionRequired},
		{"no_stream", other[:], h.From.NodeID, normalAdmission, true, ErrOutboundLocalHello},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := staticPeerTestIO(hello)
			var stream OutboundDeadlineStream = s
			if tc.noStream {
				stream = nil
			}
			local := h
			local.From.NodeID = tc.local
			o, cause := NewOutboundTransportForStaticPeer(stream, local, tc.id, tc.gate, time.Unix(105, 0))
			if o != nil || cause != tc.want || len(s.events) != 0 || s.out.Len() != 0 || len(s.chunks) != 1 || s.closes != 0 {
				t.Fatalf("configuration did not fail before I/O: handle=%v err=%v want=%v events=%v", o, cause, tc.want, s.events)
			}
			t.Logf("cause=%v io=0 admission=0", cause)
		})
	}
}

func TestOutboundStaticPeerChecksDeclarationsBeforeExternalAdmission(t *testing.T) {
	local, localWire := helloDeadlineVector(1)
	target := local.From.NodeID
	target[63] = 9 // shares the local ID's 63-byte prefix
	mismatch := target
	mismatch[63] = 8
	prefetch := []byte{5, 0x12, 3, 0x20, 1, 2}
	gateErr := errors.New("test gate failed")
	at := time.Unix(105, 0)
	for _, tc := range []struct {
		name    string
		id      [HelloNodeIDSize]byte
		network byte
		code    byte
		shortID bool
		admit   string
		want    error
		refused bool
		calls   int
		trace   []string
	}{
		{"exact", target, 17, 0, false, "allow", nil, false, 1, []string{"set", "write", "write", "read", "gate", "clear"}},
		{"mismatch_last", mismatch, 17, 0, false, "allow", ErrOutboundStaticPeerMismatch, false, 0, []string{"set", "write", "write", "read"}},
		{"self_reflection", local.From.NodeID, 17, 0, false, "allow", ErrOutboundStaticPeerSelf, false, 0, []string{"set", "write", "write", "read"}},
		{"zero_declaration", [HelloNodeIDSize]byte{}, 17, 0, false, "allow", ErrOutboundStaticPeerMismatch, false, 0, []string{"set", "write", "write", "read"}},
		{"malformed_id_before_network", mismatch, 18, 0, true, "allow", ErrHelloEndpoint, false, 0, []string{"set", "write", "write", "read"}},
		{"network_before_mismatch", mismatch, 18, 0, false, "allow", ErrHelloNetwork, false, 0, []string{"set", "write", "write", "read"}},
		{"network_before_self", local.From.NodeID, 18, 0, false, "allow", ErrHelloNetwork, false, 0, []string{"set", "write", "write", "read"}},
		{"preserve_peer_refusal", mismatch, 17, 1, false, "allow", nil, true, 0, []string{"set", "write", "write", "read"}},
		{"gate_refused", target, 17, 0, false, "refuse", ErrOutboundAdmissionRefused, false, 1, []string{"set", "write", "write", "read", "gate"}},
		{"gate_error", target, 17, 0, false, "error", gateErr, false, 1, []string{"set", "write", "write", "read", "gate"}},
		{"gate_late", target, 17, 0, false, "late", os.ErrDeadlineExceeded, false, 1, []string{"set", "write", "write", "read", "gate"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The same policy allows an exact target at a different declared IP.
			peerWire := staticPeerHello(tc.id, tc.network, tc.code, '2', tc.shortID)
			s := staticPeerTestIO(append(peerWire, prefetch...))
			calls := 0
			expect := bytes.Clone(target[:])
			localInput := local
			o, err := newOutboundTransportForStaticPeer(s, localInput, expect, func(peer TransportHello) (bool, error) {
				s.events = append(s.events, "gate")
				calls++
				if peer.From.NodeID != target || peer.From.IPv4 != "192.0.2.2" || !s.active.Equal(at) ||
					!bytes.Equal(s.out.Bytes(), localWire) {
					t.Fatalf("gate called out of order or with an unbound view; active=%v hello_matches=%v", s.active, bytes.Equal(s.out.Bytes(), localWire))
				}
				switch tc.admit {
				case "refuse":
					return false, nil
				case "error":
					return false, gateErr
				case "late":
					s.now = at.Add(time.Second)
				}
				return true, nil
			}, at, func() time.Time { return s.now })
			if err != nil || len(s.events) != 0 || o.Stage() != OutboundNew {
				t.Fatalf("construction: error=%v events=%v", err, s.events)
			}
			// Both caller inputs are repurposed after construction: a check
			// against the mutable values would mislabel this peer as self or
			// accept the wrong target with the same 63-byte prefix.
			copy(expect, mismatch[:])
			localInput.From.NodeID = target
			localInput.NetworkID = 22
			alias := *o
			got, cause := alias.ExchangeHello()
			if tc.want == nil && !tc.refused {
				if cause != nil || got.From.NodeID != target || o.Stage() != OutboundPayloads ||
					!s.active.IsZero() || !slices.Equal(s.deadlines, []time.Time{at, {}}) {
					t.Fatalf("matching peer handshake: err=%v stage=%v deadline history=%v", cause, o.Stage(), s.deadlines)
				}
				if p, err := o.ReadPayload(); err != nil || !bytes.Equal(p, []byte{0x20, 1, 2}) {
					t.Fatalf("prefetched application bytes: %x %v", p, err)
				}
				if _, err := o.ExchangeHello(); err != ErrOutboundOrder {
					t.Fatalf("replayed HELLO: %v", err)
				}
			} else {
				if tc.refused {
					var reason *HelloRefusedError
					if !errors.As(cause, &reason) || reason.Code != HelloTooManyPeers {
						t.Fatalf("peer refusal lost: %v", cause)
					}
				} else if !errors.Is(cause, tc.want) {
					t.Fatalf("stop cause=%v want=%v", cause, tc.want)
				}
				if got != (TransportHello{}) || !slices.Equal(s.deadlines, []time.Time{at}) {
					t.Fatalf("failed handshake returned a declaration or cleared the deadline")
				}
				assertSendDeadlineStopped(t, o, cause)
				assertSendDeadlineStopped(t, &alias, cause)
				if _, err := alias.ExchangeHello(); err != cause {
					t.Fatalf("stop reason not sticky: %v", err)
				}
			}
			if calls != tc.calls || !slices.Equal(s.events, tc.trace) || !slices.Equal(s.readDeadlines, []time.Time{at}) ||
				!slices.Equal(s.writeDeadlines, []time.Time{at, at}) || !bytes.Equal(s.out.Bytes(), localWire) ||
				len(s.chunks) != 0 || s.closes != 0 {
				t.Fatalf("calls=%d events=%v deadline=%v read=%v write=%v written=%d buffered=%d", calls, s.events, s.deadlines, s.readDeadlines, s.writeDeadlines, s.out.Len(), len(s.chunks))
			}
			delivered := 0
			if cause == nil {
				delivered = 1
			}
			t.Logf("events=%v hello_bytes=%d hello_sha256=%x local_matches=true admission=%d prefetch=%d deliveries=%d cause=%v",
				s.events, s.out.Len(), sha256.Sum256(s.out.Bytes()), calls, len(prefetch), delivered, cause)
			if tc.want == ErrOutboundStaticPeerMismatch && tc.id == mismatch && tc.network == 17 {
				fresh := staticPeerTestIO(append(staticPeerHello(target, 17, 0, '2', false), prefetch...))
				freshGate := 0
				next, err := newOutboundTransportForStaticPeer(fresh, local, target[:], func(TransportHello) (bool, error) {
					fresh.events = append(fresh.events, "gate")
					freshGate++
					return true, nil
				}, at, func() time.Time { return fresh.now })
				if err != nil {
					t.Fatal(err)
				}
				if _, err := next.ExchangeHello(); err != nil || freshGate != 1 {
					t.Fatalf("fresh handle restore: gate=%d err=%v", freshGate, err)
				}
				if p, err := next.ReadPayload(); err != nil || !bytes.Equal(p, []byte{0x20, 1, 2}) {
					t.Fatalf("fresh handle did not deliver the expected payload: %x %v", p, err)
				}
				t.Log("explicit fresh flow (matching target, admission=1) delivered 200102")
			}
		})
	}
}
