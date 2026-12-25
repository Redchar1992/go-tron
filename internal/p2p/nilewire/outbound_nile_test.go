package nilewire

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/config"
)

func nileOutboundExample(t *testing.T) *config.Config {
	t.Helper()
	raw, err := os.ReadFile("../../../configs/nile.example.json")
	if err != nil {
		t.Fatal(err)
	}
	// Decode the repository fixture into memory without invoking a launcher,
	// loader validation or a live network.
	var cfg config.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return &cfg
}

func nileOutboundFixture(localVersion byte) (TransportHello, [HelloNodeIDSize]byte) {
	local, _ := helloDeadlineVector(localVersion)
	local.NetworkID = 201910292
	target := local.From.NodeID
	target[63] = 9
	return local, target
}

const nileOutboundNetworkField = "\x94\xd0\xa3\x60" // int32(201910292), unsigned base-128 chunks
const defaultOutboundNetworkField = "\xe7\x56"      // int32(11111)

func nileOutboundWire(id [HelloNodeIDSize]byte, ipLast, version byte, networkVarint string) []byte {
	// The P55 wire fixture has field #2's tag at offset 83 and its old
	// one-byte value at 84. Replace just that value using independent bytes.
	wire := staticPeerHello(id, 17, 0, ipLast, false)
	if version == 0 {
		wire = wire[:len(wire)-2] // omit HELLO.Version, *not* NetworkID
		wire[0] -= 2
	}
	p := append(bytes.Clone(wire[:84]), networkVarint...)
	p = append(p, wire[85:]...)
	p[0] += byte(len(networkVarint) - 1)
	return p
}

func TestNileOutboundStaticPeerRejectsNonNileConfigurationBeforeIO(t *testing.T) {
	nile, target := nileOutboundFixture(1)
	for _, tc := range []struct {
		name   string
		change func(*config.Config) *config.Config
		net    int32
		field  string
		want   error
	}{
		{"nil", func(*config.Config) *config.Config { return nil }, 201910292, "", ErrOutboundNileConfigRequired},
		{"legacy_default", func(*config.Config) *config.Config { return config.Default() }, 11111, "", ErrOutboundNileConfigRequired},
		{"half_bound", func(c *config.Config) *config.Config { c.Network = ""; return c }, 201910292, "explicit network", nil},
		{"unlabelled_genesis", func(c *config.Config) *config.Config {
			c.Network, c.ChainID, c.Net.P2PVersion = "", "", 11111
			return c
		}, 11111, "genesis requires an explicit Nile profile", nil},
		{"unknown_network", func(c *config.Config) *config.Config { c.Network = "test"; return c }, 201910292, "unsupported network", nil},
		{"bad_config_p2p_even_when_hellos_equal", func(c *config.Config) *config.Config {
			c.Net.P2PVersion = 11111
			return c
		}, 11111, "net.p2pVersion", nil},
		{"wrong_rpc_chain_id", func(c *config.Config) *config.Config { c.ChainID = "0x2b6653dc"; return c }, 201910292, "chainId", nil},
		{"missing_rpc_chain_id", func(c *config.Config) *config.Config { c.ChainID = ""; return c }, 201910292, "chainId", nil},
		{"missing_genesis", func(c *config.Config) *config.Config { c.Genesis = nil; return c }, 201910292, "genesis block 0 required", nil},
		{"wrong_genesis_height", func(c *config.Config) *config.Config { c.Genesis.Number = 1; return c }, 201910292, "genesis block 0 required", nil},
		{"wrong_genesis_id_with_same_tx_root", func(c *config.Config) *config.Config { c.Genesis.Timestamp++; return c }, 201910292, "genesis block ID", nil},
		{"wrong_genesis_tx_root", func(c *config.Config) *config.Config { c.Genesis.Assets[0].Balance++; return c }, 201910292, "genesis txTrieRoot", nil},
		{"valid_config_but_hellos_equal_at_default", nil, 11111, "", ErrOutboundNileHelloNetwork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := nileOutboundExample(t)
			if tc.change != nil {
				cfg = tc.change(cfg)
			}
			local := nile
			local.NetworkID = tc.net
			wireNet := nileOutboundNetworkField
			if tc.net == 11111 {
				wireNet = defaultOutboundNetworkField
			}
			peer := nileOutboundWire(target, '2', 1, wireNet) // both HELLO claims agree
			s := staticPeerTestIO(append(peer, 5, 0x12, 3, 0x20, 1, 2))
			admissions := 0
			o, err := NewNileOutboundTransportForStaticPeer(s, cfg, local, target[:], func(TransportHello) (bool, error) {
				admissions++
				return true, nil
			}, time.Unix(105, 0))
			if o != nil || err == nil || (tc.want != nil && !errors.Is(err, tc.want)) ||
				(tc.field != "" && !strings.Contains(err.Error(), tc.field)) ||
				len(s.events) != 0 || s.out.Len() != 0 || admissions != 0 || !s.active.IsZero() {
				t.Fatalf("constructor did not reject safely: handle=%v err=%v want=%v field=%q events=%v admission=%d",
					o, err, tc.want, tc.field, s.events, admissions)
			}
			t.Logf("equal_hello_network=%d network_check=%s rejected=true writes=0 bytes=0 reads=0 setters=0 gates=0", tc.net, tc.name)
		})
	}
}

func TestNileOutboundStaticPeerFreezesCheckedConfigurationAndUsesOriginalStream(t *testing.T) {
	for _, tc := range []struct {
		name        string
		local, peer byte
		queued      []byte
	}{
		{"legacy_envelope_version", 0, 1, []byte{3, 0x20, 1, 2}},
		{"v1_envelope_version", 1, 1, []byte{5, 0x12, 3, 0x20, 1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := nileOutboundExample(t)
			local, target := nileOutboundFixture(tc.local)
			var encoded [5]byte
			n := 0
			for u := uint32(201910292); ; u >>= 7 {
				encoded[n] = byte(u & 127)
				n++
				if u < 128 {
					break
				}
				encoded[n-1] |= 128
			}
			if string(encoded[:n]) != nileOutboundNetworkField {
				t.Fatalf("bad fixed varint: %x", encoded[:n])
			}
			wantLocalWire := nileOutboundWire(local.From.NodeID, '1', tc.local, nileOutboundNetworkField)
			peerWire := nileOutboundWire(target, '2', tc.peer, nileOutboundNetworkField)
			s := staticPeerTestIO(append(peerWire, tc.queued...))
			at := time.Unix(105, 0)
			calls := 0
			wantNetwork := local.NetworkID
			o, err := newNileOutboundTransportForStaticPeer(s, cfg, local, target[:], func(h TransportHello) (bool, error) {
				calls++
				s.events = append(s.events, "gate")
				return h.NetworkID == wantNetwork && h.Version == int32(tc.peer) &&
					bytes.Equal(s.out.Bytes(), wantLocalWire) && s.active.Equal(at), nil
			}, at, func() time.Time { return s.now })
			if err != nil || len(s.events) != 0 || o.Stage() != OutboundNew {
				t.Fatalf("constructor: err=%v events=%v", err, s.events)
			}
			cfg.Genesis.Timestamp++
			cfg.Genesis.Assets[0].Balance++
			cfg.Network, cfg.ChainID, cfg.Net.P2PVersion = "", "0x2b6653dc", 11111
			local.NetworkID, local.Version, target[63] = 11111, 26, 8
			h, err := o.ExchangeHello()
			if err != nil || h.NetworkID != 201910292 || h.Version != int32(tc.peer) ||
				calls != 1 || !slices.Equal(s.events, []string{"set", "write", "write", "read", "gate", "clear"}) ||
				!slices.Equal(s.deadlines, []time.Time{at, {}}) || !slices.Equal(s.writeDeadlines, []time.Time{at, at}) ||
				!bytes.Equal(s.out.Bytes(), wantLocalWire) || o.Stage() != OutboundPayloads || !s.active.IsZero() ||
				len(s.chunks) != 0 {
				t.Fatalf("checked snapshot was not used: err=%v gate=%d events=%v wire_len=%d", err, calls, s.events, s.out.Len())
			}
			if msg, err := o.ReadClassified(); err != nil || msg.Control != nil ||
				!bytes.Equal(msg.UpperPayload, []byte{0x20, 1, 2}) || len(s.readDeadlines) != 1 {
				t.Fatalf("expected cached payload without another read: %+v %v reads=%d", msg, err, len(s.readDeadlines))
			}
			t.Logf("hello_bytes=%d hello_sha256=%x network_field=%x local_version=%d peer_version=%d events=%v prefetched=%d deliveries=1",
				s.out.Len(), sha256.Sum256(s.out.Bytes()), nileOutboundNetworkField, tc.local, tc.peer, s.events, len(tc.queued))
		})
	}
}

func TestNileOutboundStaticPeerRetainsAdmissionDeadlineAndRecovery(t *testing.T) {
	local, target := nileOutboundFixture(1)
	mismatch := target
	mismatch[63]--
	wantLocalWire := nileOutboundWire(local.From.NodeID, '1', 1, nileOutboundNetworkField)
	at := time.Unix(105, 0)
	for _, tc := range []struct {
		name     string
		net      string
		id       [HelloNodeIDSize]byte
		gateMode string
		cause    error
		calls    int
		trace    []string
		sent     int
	}{
		{"peer_default", defaultOutboundNetworkField, target, "", ErrHelloNetwork, 0, []string{"set", "write", "write", "read"}, len(wantLocalWire)},
		{"wrong_target", nileOutboundNetworkField, mismatch, "", ErrOutboundStaticPeerMismatch, 0, []string{"set", "write", "write", "read"}, len(wantLocalWire)},
		{"missing_gate", nileOutboundNetworkField, target, "missing", ErrOutboundAdmissionRequired, 0, nil, 0},
		{"gate_denies", nileOutboundNetworkField, target, "denied", ErrOutboundAdmissionRefused, 1, []string{"set", "write", "write", "read", "gate"}, len(wantLocalWire)},
		{"gate_returns_late", nileOutboundNetworkField, target, "late", os.ErrDeadlineExceeded, 1, []string{"set", "write", "write", "read", "gate"}, len(wantLocalWire)},
		{"prefix_at_deadline", nileOutboundNetworkField, target, "prefix", os.ErrDeadlineExceeded, 0, []string{"set", "write"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := nileOutboundExample(t)
			peer := nileOutboundWire(tc.id, '2', 1, tc.net)
			s := fragmentDeadlineTestIO(append(peer, 5, 0x12, 3, 0x20, 1, 2))
			gates := 0
			var gate OutboundAdmission = func(TransportHello) (bool, error) {
				s.events = append(s.events, "gate")
				gates++
				if tc.gateMode == "late" {
					s.now = at.Add(time.Second)
				}
				return tc.gateMode != "denied", nil
			}
			if tc.gateMode == "missing" {
				gate = nil
			}
			if tc.gateMode == "prefix" {
				s.writeCut = 1
			}
			o, cause := newNileOutboundTransportForStaticPeer(s, cfg, local, target[:], gate, at, func() time.Time { return s.now })
			if gate != nil {
				if cause != nil {
					t.Fatal(cause)
				}
				alias := *o
				h, err := alias.ExchangeHello()
				cause = err
				if h != (TransportHello{}) || cause == nil {
					t.Fatal("rejected HELLO unexpectedly delivered")
				}
				assertSendDeadlineStopped(t, o, cause)
				assertSendDeadlineStopped(t, &alias, cause)
			} else if o != nil {
				t.Fatal("missing gate returned a flow")
			}
			if !errors.Is(cause, tc.cause) || gates != tc.calls || !slices.Equal(s.events, tc.trace) ||
				!bytes.Equal(s.out.Bytes(), wantLocalWire[:tc.sent]) || s.lateCalls != 0 || s.closes != 0 {
				t.Fatalf("err=%v want=%v gates=%d trace=%v written=%d late=%d", cause, tc.cause, gates, s.events, s.out.Len(), s.lateCalls)
			}
			t.Logf("trace=%v hello_bytes=%d gates=%d delivered=0 late_calls=0 cause=%v", s.events, s.out.Len(), gates, cause)
			if tc.name == "peer_default" {
				right := nileOutboundWire(target, '2', 1, nileOutboundNetworkField)
				fresh := staticPeerTestIO(append(right, 5, 0x12, 3, 0x20, 1, 2))
				freshGate := 0
				next, err := newNileOutboundTransportForStaticPeer(fresh, cfg, local, target[:], func(TransportHello) (bool, error) {
					freshGate++
					return true, nil
				}, at, func() time.Time { return fresh.now })
				if err != nil {
					t.Fatal(err)
				}
				if _, err := next.ExchangeHello(); err != nil || freshGate != 1 {
					t.Fatalf("fresh flow: err=%v gate=%d", err, freshGate)
				}
				if p, err := next.ReadPayload(); err != nil || !bytes.Equal(p, []byte{0x20, 1, 2}) {
					t.Fatalf("fresh flow: delivered=%x err=%v", p, err)
				}
				t.Log("corrected peer declaration, independent new flow, gate=1 delivered=200102")
			}
		})
	}
}
