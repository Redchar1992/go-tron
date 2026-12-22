package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	minResourceLandlock = 5
	resourceProfile     = "s5-v2-linux-amd64-exact-leaf-landlock-tsync"
	liveFeatureSource   = "independently-reviewed-current-parent-probe"
	maxCapabilityAge    = int64(5 * time.Minute) // one bounded two-role run
	maxCapabilityPacket = 16 << 10
)

// These are prerequisites of this particular worker, not claims about a
// kernel version or a permission to relax the worker's deny checks.
var resourceFeatures = [...]string{
	"landlock-fs-with-device-ioctl",
	"landlock-tsync",
	"seccomp-tsync",
	"no-new-privs",
	"close-range-cloexec",
	"openat2-no-alias",
	"pidfd-owned-lifecycle",
}

func resourceProfilePin() string {
	raw, _ := json.Marshal(struct {
		ID       string
		Platform string
		MinABI   int
		Features []string
	}{resourceProfile, fixedPlatform, minResourceLandlock, resourceFeatures[:]})
	return sha(raw)
}

// An independently supplied capability approval must bind both the existing
// v2 policy identity and the prerequisites of the concrete launcher build.
// None of these pins comes from a probe's stdout or a child.
type capabilityBinding struct {
	Profile  string `json:"profileSHA256"`
	Plan     string `json:"planSHA256"`
	Review   string `json:"entryReviewSHA256"`
	Policy   string `json:"policySHA256"`
	Runner   string `json:"runnerSHA256"`
	OS       string `json:"osRuntimeSHA256"`
	JDK      string `json:"jdkTreeSHA256"`
	Platform string `json:"platform"`
}

func capabilityBindingFor(a approvedInputs, r roleInput) capabilityBinding {
	return capabilityBinding{resourceProfilePin(), r.Plan, r.Review, r.Policy,
		a.review.Runner, a.review.OS, r.JDK, fixedPlatform}
}

type capabilityApproval struct {
	binding capabilityBinding
	pin     string // digest of the capability packet independently accepted by the controller
}

const (
	featureConfirmed   = "confirmed"
	featureUnsupported = "unsupported"
	featureUnknown     = "unknown"
)

type featureFact struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// Private handoff from the audited attachment, NOT a v2 review/guard/launch
// receipt. The program doesn't discover this packet by file path and cannot
// create an approval for it. Epoch combines the measured parent and boot
// context; capture/expiry use that parent's kernel monotonic clock.
type capabilityWitness struct {
	Source   string            `json:"source"`
	Binding  capabilityBinding `json:"binding"`
	Epoch    string            `json:"epochSHA256"`
	ABI      int               `json:"landlockABI"`
	Captured int64             `json:"capturedNS"`
	Expires  int64             `json:"expiresNS"`
	Features []featureFact     `json:"features"`
}

type parentSample struct {
	epoch string
	abi   int
	now   int64
}

// /proc/self/stat field 22 is the process start time in boot clock ticks.
// It prevents numeric PID reuse within the witness window from matching a
// previous parent. comm can contain spaces and closing parentheses.
func parentStartTicks(stat string, pid int) (uint64, error) {
	open, close := strings.IndexByte(stat, '('), strings.LastIndex(stat, ") ")
	if open <= 0 || close <= open || strings.TrimSpace(stat[:open]) != strconv.Itoa(pid) || pid <= 0 {
		return 0, fmt.Errorf("parent stat PID/command fields not established")
	}
	tail := strings.Fields(stat[close+2:])
	// Tail starts at field 3 (state), so field 22 is tail[19].
	if len(tail) <= 19 || len(tail[0]) != 1 {
		return 0, fmt.Errorf("parent stat missing start-time field")
	}
	ticks, err := strconv.ParseUint(tail[19], 10, 64)
	if err != nil || ticks == 0 {
		return 0, fmt.Errorf("parent start-time ticks not established")
	}
	return ticks, nil
}

type capabilityGate struct {
	approval capabilityApproval
	packet   []byte
	// No role/path input: sample only the parent kernel/runtime context.
	// The Linux attachment uses its own local syscall adapter here.
	readParent func(context.Context) (parentSample, error)
}

type capStatus string

const (
	capUnavailable  capStatus = "CAPABILITY_UNAVAILABLE"
	capUnreviewed   capStatus = "CAPABILITY_UNREVIEWED"
	capContradicted capStatus = "CAPABILITY_CONTRADICTION"
	capExpired      capStatus = "CAPABILITY_EXPIRED"
	capUnsupported  capStatus = "CAPABILITY_UNSUPPORTED"
)

func capBlock(status capStatus, msg string, arg ...any) error {
	return fmt.Errorf("BLOCKED %s: %s", status, fmt.Sprintf(msg, arg...))
}

type capabilitySeal struct {
	approval capabilityApproval
	epoch    string
	abi      int
	expires  int64
}

// Unexported role token, issued only after a parent check. Not encoded into
// the G12 request and never reconstructed from the worker's claims.
type capabilityPermit struct {
	seal capabilitySeal
	role string
	task string
	now  int64
}

func capabilityTaskPin(r roleInput) string {
	raw, _ := json.Marshal(struct {
		Binding   binding
		Size      int
		Order     []string
		Peer      string
		Secondary []string
		Metadata  string
	}{r.binding, r.bytes, r.order, r.peer, r.secondary, r.metadata})
	return sha(raw)
}

func (g *capabilityGate) admit(ctx context.Context, a approvedInputs, r roleInput) (capabilityPermit, error) {
	if err := ctx.Err(); err != nil {
		return capabilityPermit{}, err
	}
	if g == nil || g.readParent == nil {
		return capabilityPermit{}, capBlock(capUnavailable, "no trusted local parent capability source")
	}
	if len(g.packet) == 0 {
		return capabilityPermit{}, capBlock(capUnavailable, "no current reviewed parent feature witness")
	}
	expected := capabilityBindingFor(a, r)
	for _, pin := range []string{expected.Policy, expected.Review, expected.Plan, expected.Runner, expected.OS, expected.JDK} {
		if !hexPin.MatchString(pin) {
			return capabilityPermit{}, capBlock(capUnreviewed, "incomplete approved policy and build identity")
		}
	}
	if g.approval.binding != expected || !hexPin.MatchString(g.approval.pin) {
		return capabilityPermit{}, capBlock(capUnreviewed, "approved policy/launcher capability profile or independent witness pin differs")
	}
	if len(g.packet) > maxCapabilityPacket || sha(g.packet) != g.approval.pin {
		return capabilityPermit{}, capBlock(capContradicted, "capability witness bytes do not match the independent pin")
	}
	var witness capabilityWitness
	if err := strictJSON(g.packet, &witness); err != nil {
		return capabilityPermit{}, capBlock(capContradicted, "invalid pinned capability witness: %v", err)
	}
	if witness.Source != liveFeatureSource {
		return capabilityPermit{}, capBlock(capUnreviewed, "not a reviewed current parent probe; history and child reports do not authorize")
	}
	if witness.Binding != expected {
		return capabilityPermit{}, capBlock(capContradicted, "pinned witness is for a different entry, launcher or policy")
	}
	obs, err := g.readParent(ctx)
	if err != nil {
		return capabilityPermit{}, fmt.Errorf("BLOCKED %s: parent kernel sample failed: %w", capUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return capabilityPermit{}, err
	}
	if obs.abi <= 0 || obs.now < 0 || !hexPin.MatchString(obs.epoch) {
		return capabilityPermit{}, capBlock(capUnavailable, "parent ABI/monotonic epoch could not be determined")
	}
	if witness.Epoch != obs.epoch || witness.ABI != obs.abi {
		return capabilityPermit{}, capBlock(capContradicted,
			"current parent epoch or Landlock ABI differs from reviewed witness (parent ABI %d, witness %d)", obs.abi, witness.ABI)
	}
	if witness.Captured < 0 || witness.Captured > obs.now || witness.Expires <= witness.Captured ||
		witness.Expires-witness.Captured > maxCapabilityAge {
		return capabilityPermit{}, capBlock(capContradicted, "invalid monotonic capability witness interval")
	}
	if obs.now >= witness.Expires {
		return capabilityPermit{}, capBlock(capExpired, "parent feature witness expired")
	}
	if obs.abi < minResourceLandlock {
		return capabilityPermit{}, capBlock(capUnsupported, "Landlock ABI %d < %d (exact policy includes device IOCTL handling; no fallback)",
			obs.abi, minResourceLandlock)
	}
	facts := make(map[string]string, len(witness.Features))
	for _, fact := range witness.Features {
		if _, seen := facts[fact.Name]; seen {
			return capabilityPermit{}, capBlock(capContradicted, "repeated feature fact")
		}
		facts[fact.Name] = fact.State
	}
	for _, feature := range resourceFeatures {
		switch facts[feature] {
		case featureConfirmed:
		case featureUnsupported:
			return capabilityPermit{}, capBlock(capUnsupported, "required %s not supported (ABI %d alone is insufficient)", feature, obs.abi)
		case "", featureUnknown:
			return capabilityPermit{}, capBlock(capUnavailable, "required %s not established (ABI %d alone is insufficient)", feature, obs.abi)
		default:
			return capabilityPermit{}, capBlock(capContradicted, "invalid state for required feature %s", feature)
		}
	}
	if len(facts) != len(resourceFeatures) {
		return capabilityPermit{}, capBlock(capContradicted, "unexpected feature fact for the fixed policy")
	}
	return capabilityPermit{
		seal: capabilitySeal{g.approval, obs.epoch, obs.abi, witness.Expires},
		role: r.Role, task: capabilityTaskPin(r), now: obs.now,
	}, nil
}

// One serial pair must use the same independently approved evidence and
// epoch, even if newly presented capabilities would pass in isolation.
type capabilityContinuity struct{ last capabilityPermit }

func (c *capabilityContinuity) check(ctx context.Context, g *capabilityGate, a approvedInputs, r roleInput) (capabilityPermit, error) {
	next, err := g.admit(ctx, a, r)
	if err != nil {
		return capabilityPermit{}, err
	}
	if c.last.role != "" && (next.seal != c.last.seal || next.now < c.last.now) {
		return capabilityPermit{}, capBlock(capContradicted, "parent capability context changed during the serial pair (%s to %s)",
			c.last.role, r.Role)
	}
	c.last = next
	return next, nil
}

func (p capabilityPermit) require(g *capabilityGate, a approvedInputs, r roleInput, now int64) error {
	if g == nil || p.role != r.Role || p.task != capabilityTaskPin(r) || p.seal.abi < minResourceLandlock ||
		p.seal.approval != g.approval || p.seal.approval.binding != capabilityBindingFor(a, r) ||
		len(g.packet) > maxCapabilityPacket || sha(g.packet) != p.seal.approval.pin {
		return capBlock(capUnreviewed, "missing or stale role capability permit")
	}
	if now < p.now {
		return capBlock(capContradicted, "parent monotonic clock moved backwards")
	}
	if now >= p.seal.expires {
		return capBlock(capExpired, "role capability permit expired")
	}
	return nil
}
