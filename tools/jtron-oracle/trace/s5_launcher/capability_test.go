package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// In-process capability doubles only. These objects never go through the
// Linux attachment or become an entry review, refusal log, or launch receipt.
func witnessModel(a approvedInputs, abi int) capabilityWitness {
	r, err := a.forRole(control)
	if err != nil {
		panic(err)
	}
	w := capabilityWitness{
		Source: liveFeatureSource, Binding: capabilityBindingFor(a, r),
		Epoch: sha([]byte("pure model parent boot/domain")), ABI: abi, Captured: 1, Expires: 100,
	}
	for _, label := range resourceFeatures {
		w.Features = append(w.Features, featureFact{label, featureConfirmed})
	}
	return w
}

func installWitnessModel(g *capabilityGate, w capabilityWitness) {
	packet, err := json.Marshal(w)
	if err != nil {
		panic(err)
	}
	g.packet = packet
	g.approval = capabilityApproval{w.Binding, sha(packet)}
}

func defaultModelGate(a approvedInputs) *capabilityGate {
	w := witnessModel(a, minResourceLandlock)
	g := &capabilityGate{readParent: func(ctx context.Context) (parentSample, error) {
		return parentSample{w.Epoch, w.ABI, 10}, ctx.Err()
	}}
	installWitnessModel(g, w)
	return g
}

type capCounters struct {
	measure, opens, start, facts, guard, handoff, recheck int
}

type capRoleWire struct {
	m       *model
	fs      fstest.MapFS // only inert text in memory; no real path or archive operations
	counts  map[string]capCounters
	factABI int
}

func (w *capRoleWire) count(role string, update func(*capCounters)) {
	c := w.counts[role]
	update(&c)
	w.counts[role] = c
}

func (w *capRoleWire) readInert(r roleInput) error {
	w.count(r.Role, func(c *capCounters) { c.opens++ })
	h, err := w.fs.Open(r.Role + "/inert.txt")
	if err != nil {
		return err
	}
	return errors.Join(checkExactBytes(h, int64(r.bytes), r.Archive), h.Close())
}

func (w *capRoleWire) measure(ctx context.Context, r roleInput, p capabilityPermit) (measurement, error) {
	w.count(r.Role, func(c *capCounters) { c.measure++ })
	if err := w.readInert(r); err != nil {
		return measurement{}, err
	}
	return w.m.measure(ctx, r, p)
}

func (w *capRoleWire) startRestricted(ctx context.Context, r roleInput, m measurement, p capabilityPermit) (session, error) {
	w.count(r.Role, func(c *capCounters) { c.start++ })
	s, err := w.m.startRestricted(ctx, r, m, p)
	if err != nil {
		return nil, err
	}
	return &capRoleSession{session: s, w: w, r: r, m: m}, nil
}

func (w *capRoleWire) recheckOwnArchive(ctx context.Context, r roleInput, m measurement, p capabilityPermit) (string, error) {
	w.count(r.Role, func(c *capCounters) { c.recheck++ })
	if err := w.readInert(r); err != nil {
		return "", err
	}
	return w.m.recheckOwnArchive(ctx, r, m, p)
}

type capRoleSession struct {
	session
	w *capRoleWire
	r roleInput
	m measurement
}

func (s *capRoleSession) beforeLookup(ctx context.Context) (rawDenials, error) {
	d, err := s.session.beforeLookup(ctx)
	if err != nil {
		return d, err
	}
	d.LandlockABI = s.w.factABI
	s.w.count(s.r.Role, func(c *capCounters) { c.facts++ })
	return d, checkDenials(s.started(), s.r, s.m, d)
}

func (s *capRoleSession) handoff(ctx context.Context, f requestFrame) error {
	s.w.count(s.r.Role, func(c *capCounters) { c.handoff++ })
	return s.session.handoff(ctx, f)
}

type capModel struct {
	witness capabilityWitness
	parent  parentSample
	gate    *capabilityGate
	m       *model
	wire    *capRoleWire
	config  runConfig
	samples int
	onRead  func()
}

func capModelFixture() *capModel {
	a := modeledInputs()
	p := fstest.MapFS{}
	for _, role := range roles {
		raw := []byte("synthetic-" + role)
		p[role+"/inert.txt"] = &fstest.MapFile{Data: raw}
		arch := a.plan.Archives[role]
		arch.Bytes = len(raw)
		a.plan.Archives[role] = arch
	}
	c := &capModel{}
	c.m = &model{a: a}
	c.wire = &capRoleWire{m: c.m, counts: map[string]capCounters{}, fs: p, factABI: 8}
	c.config = c.m.config(time.Second)
	c.config.wire = c.wire
	c.gate = &capabilityGate{readParent: func(ctx context.Context) (parentSample, error) {
		c.samples++
		if c.onRead != nil {
			c.onRead()
		}
		return c.parent, ctx.Err()
	}}
	c.config.parent = c.gate
	c.witness = witnessModel(a, 8)
	c.parent = parentSample{c.witness.Epoch, 8, 10}
	installWitnessModel(c.gate, c.witness)
	base := c.config.guard
	c.config.guard = func(r roleInput, d rawDenials) ([]byte, error) {
		c.wire.count(r.Role, func(q *capCounters) { q.guard++ })
		return base(r, d)
	}
	return c
}

func TestG15CapabilityStopsBeforeTouch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		modify  func(c *capModel)
		want    capStatus
		samples int
	}{
		{"history-not-authority", func(c *capModel) {
			c.witness.Source = "G07-VPS-SYNTHETIC-20261221/history-only"
			c.witness.ABI = 4
			installWitnessModel(c.gate, c.witness)
		}, capUnreviewed, 0},
		{"simulated-current-abi-4", func(c *capModel) {
			c.witness.ABI = 4
			c.parent.abi = 4
			installWitnessModel(c.gate, c.witness)
		}, capUnsupported, 1},
		{"higher-abi-no-landlock-tsync", func(c *capModel) {
			c.witness.Features[1].State = featureUnsupported
			installWitnessModel(c.gate, c.witness)
		}, capUnsupported, 1},
		{"higher-abi-unknown-seccomp-tsync", func(c *capModel) {
			c.witness.Features[2].State = featureUnknown
			installWitnessModel(c.gate, c.witness)
		}, capUnavailable, 1},
		{"missing-feature", func(c *capModel) {
			c.witness.Features = c.witness.Features[:len(resourceFeatures)-1]
			installWitnessModel(c.gate, c.witness)
		}, capUnavailable, 1},
		{"sample-unavailable", func(c *capModel) {
			c.gate.readParent = func(context.Context) (parentSample, error) {
				c.samples++
				return parentSample{}, errors.New("modeled kernel sample unavailable")
			}
		}, capUnavailable, 1},
		{"empty-witness", func(c *capModel) { c.gate.packet = nil }, capUnavailable, 0},
		{"no-parent-gate", func(c *capModel) { c.config.parent = nil }, capUnavailable, 0},
		{"no-independent-pin", func(c *capModel) { c.gate.approval.pin = "" }, capUnreviewed, 0},
		{"profile-not-approved", func(c *capModel) {
			c.gate.approval.binding.Profile = sha([]byte("different model policy profile"))
		}, capUnreviewed, 0},
		{"witness-for-other-policy", func(c *capModel) {
			expected := c.gate.approval.binding
			c.witness.Binding.Policy = sha([]byte("different model policy"))
			installWitnessModel(c.gate, c.witness)
			c.gate.approval.binding = expected
		}, capContradicted, 0},
		{"tampered-witness", func(c *capModel) { c.gate.packet = append(c.gate.packet, ' ') }, capContradicted, 0},
		{"parent-witness-abi-disagree", func(c *capModel) { c.parent.abi++ }, capContradicted, 1},
		{"parent-epoch-disagrees", func(c *capModel) { c.parent.epoch = sha([]byte("another model parent")) }, capContradicted, 1},
		{"witness-expired", func(c *capModel) { c.parent.now = c.witness.Expires }, capExpired, 1},
		{"future-witness", func(c *capModel) {
			c.witness.Captured = c.parent.now + 1
			installWitnessModel(c.gate, c.witness)
		}, capContradicted, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := capModelFixture()
			tc.modify(c)
			err := runPair(context.Background(), c.config)
			if err == nil || !strings.Contains(err.Error(), string(tc.want)) ||
				c.samples != tc.samples || len(c.wire.counts) != 0 ||
				!slices.Equal(c.m.trace, []string{"record:control"}) ||
				c.m.events[0].stage != "parent capabilities before measurement" ||
				c.m.events[0].reap != "not-started" {
				t.Fatalf("not stopped before role work: err=%v samples=%d counts=%v calls=%v", err, c.samples, c.wire.counts, c.m.trace)
			}
			t.Logf("pure model first=%v samples=%d measure=0 opens=0 start=0 facts=0 guard=0 handoff=0 next=0",
				err, c.samples)
		})
	}
}

func TestG15ContinuityAndWorkerContradiction(t *testing.T) {
	for _, tc := range []struct {
		name       string
		want       capStatus
		checkpoint string
		samples    int
		control    capCounters
	}{
		{"change-before-start", capContradicted, "before startup", 2, capCounters{1, 1, 0, 0, 0, 0, 0}},
		{"expire-before-request", capExpired, "before request", 3, capCounters{1, 1, 1, 1, 0, 0, 0}},
		{"worker-abi-disagrees", capContradicted, "worker ABI", 3, capCounters{1, 1, 1, 1, 0, 0, 0}},
		{"expire-after-proof-builder", capExpired, "before handoff", 4, capCounters{1, 1, 1, 1, 1, 0, 0}},
		{"rewound-parent-clock", capContradicted, "before startup", 2, capCounters{1, 1, 0, 0, 0, 0, 0}},
		{"capability-changed-between-roles", capContradicted, "instrumented parent capabilities before measurement", 6, capCounters{1, 2, 1, 1, 1, 1, 1}},
		{"even-fresh-reviewed-context-cannot-change", capContradicted, "context changed during the serial pair", 6, capCounters{1, 2, 1, 1, 1, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := capModelFixture()
			c.onRead = func() {
				switch {
				case tc.name == "change-before-start" && c.samples == 2:
					c.parent.abi++
				case tc.name == "expire-before-request" && c.samples == 3:
					c.parent.now = c.witness.Expires
				case tc.name == "expire-after-proof-builder" && c.samples == 4:
					c.parent.now = c.witness.Expires
				case tc.name == "rewound-parent-clock" && c.samples == 2:
					c.parent.now--
				case tc.name == "capability-changed-between-roles" && c.samples == 6:
					c.parent.abi++
				}
			}
			if tc.name == "worker-abi-disagrees" {
				c.wire.factABI++
			}
			if tc.name == "even-fresh-reviewed-context-cannot-change" {
				rec := c.config.record
				c.config.record = func(e event) error {
					if e.role == control && e.err == nil {
						c.witness.ABI++
						c.witness.Epoch = sha([]byte("different, separately reviewed parent model"))
						c.parent.abi = c.witness.ABI
						c.parent.epoch = c.witness.Epoch
						installWitnessModel(c.gate, c.witness)
						// In isolation the new witness passes; it may not
						// replace an established serial-pair context.
						isolated := *c.gate
						isolated.readParent = func(context.Context) (parentSample, error) { return c.parent, nil }
						r, _ := c.m.a.forRole(instrumented)
						if _, err := isolated.admit(context.Background(), c.m.a, r); err != nil {
							t.Fatalf("test replacement must be independently adequate in isolation: %v", err)
						}
					}
					return rec(e)
				}
			}
			err := runPair(context.Background(), c.config)
			if err == nil || !strings.Contains(err.Error(), string(tc.want)) ||
				!strings.Contains(err.Error(), tc.checkpoint) || c.samples != tc.samples ||
				c.wire.counts[control] != tc.control || c.wire.counts[instrumented] != (capCounters{}) {
				t.Fatalf("incorrect phase gate: err=%v samples=%d counts=%v calls=%v", err, c.samples, c.wire.counts, c.m.trace)
			}
			if tc.control.start == 1 && tc.control.handoff == 0 &&
				!slices.Contains(c.m.trace, "abort/reap:control") {
				t.Fatal("parent refusal skipped G14 original-handle cleanup")
			}
			t.Logf("pure model first=%v samples=%d control=%+v next=0 calls=%v", err, c.samples, tc.control, c.m.trace)
		})
	}
}

func TestG15CleanRerunKeepsPriorFailure(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	firstPath := filepath.Join(base, "incompatible-model")
	fail, err := newAttempt(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	c := capModelFixture()
	c.witness.ABI, c.parent.abi = 4, 4
	installWitnessModel(c.gate, c.witness)
	c.m.out = fail
	if err := runPair(context.Background(), c.config); err == nil {
		t.Fatal("unsupported model unexpectedly advanced")
	}
	if err := fail.close(); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(firstPath, "control.diagnostic.json")
	before, err := os.ReadFile(first)
	var diagnostic struct {
		First string `json:"firstError"`
	}
	if err != nil || json.Unmarshal(before, &diagnostic) != nil || !strings.Contains(diagnostic.First, "ABI 4 < 5") {
		t.Fatalf("wrong stored first error: %q (%v)", diagnostic.First, err)
	}
	if again, err := newAttempt(firstPath); err == nil {
		again.close()
		t.Fatal("old blocked attempt reopened")
	}
	fresh, err := newAttempt(filepath.Join(base, "fresh-model"))
	if err != nil {
		t.Fatal(err)
	}
	c = capModelFixture()
	c.m.out = fresh
	if err := runPair(context.Background(), c.config); err != nil {
		t.Fatal(err)
	}
	if err := fresh.close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(first)
	want := capCounters{1, 2, 1, 1, 1, 1, 1}
	if err != nil || !bytes.Equal(before, after) || c.samples != 10 ||
		c.wire.counts[control] != want || c.wire.counts[instrumented] != want ||
		slices.Index(c.m.trace, "wait/reap:control") >= slices.Index(c.m.trace, "measure:instrumented") {
		t.Fatalf("fresh model did not preserve prior error or serial order: %v", c.m.trace)
	}
	t.Logf("fresh pure model only: samples=%d control=%+v instrumented=%+v prior diagnostic unchanged",
		c.samples, c.wire.counts[control], c.wire.counts[instrumented])
}

func TestG15PermitClockAndRole(t *testing.T) {
	c := capModelFixture()
	r, _ := c.m.a.forRole(control)
	p, err := c.gate.admit(context.Background(), c.m.a, r)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.require(c.gate, c.m.a, r, c.parent.now); err != nil {
		t.Fatal(err)
	}
	if err := p.require(c.gate, c.m.a, r, c.witness.Expires); err == nil || !strings.Contains(err.Error(), string(capExpired)) {
		t.Fatal("stale permit accepted at transport use")
	}
	other, _ := c.m.a.forRole(instrumented)
	if err := p.require(c.gate, c.m.a, other, c.parent.now); err == nil {
		t.Fatal("permit reused for another role")
	}
	r.Archive = sha([]byte("different archive in same role"))
	if err := p.require(c.gate, c.m.a, r, c.parent.now); err == nil {
		t.Fatal("permit reused for a different same-role artifact")
	}
	t.Logf("pure model permit: current binding accepts; expiry, wrong role and changed artifact reject; profile=%s", resourceProfilePin())
}
