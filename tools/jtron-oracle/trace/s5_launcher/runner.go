package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"
)

// This is evidence of identity from the trusted parent, never data from Java.
// The target adapter must derive it from canonical files/directories, compare
// the opened inodes, and hold their approved immutability boundary throughout.
type fileID struct{ dev, ino uint64 }

type measurement struct {
	roleBinding binding
	reviewRoot  string
	realCWD     string
	realClasses string
	realJar     string
	realPeer    string
	selfID      fileID
	peerID      fileID
	archive     string
	archiveSize int
	uid         int
	runner      string
	osRuntime   string
	source      string
	jdkTree     string
	classes     string
	policy      string
	offPath     string // existing inert regular file, outside the granted set
	writeTest   string // existing inert file; probe opens for write without truncating or writing
	secondTest  string // existing inert secondary JAR-shaped file, not an executable input
}

func requireMeasurement(a approvedInputs, r roleInput, m measurement) error {
	if !reflect.DeepEqual(m.roleBinding, r.binding) || m.reviewRoot != a.review.Root ||
		m.realCWD != r.View.Directory || m.realClasses != r.View.Launch[0] ||
		"file:"+m.realJar != r.View.Lookup[0] || m.realPeer != r.peer ||
		m.selfID.ino == 0 || m.peerID.ino == 0 || m.selfID == m.peerID {
		return errors.New("role paths or inode identity do not match; alias refused")
	}
	if m.archive != r.Archive || m.archiveSize != r.bytes {
		return errors.New("own archive changed or incomplete")
	}
	if m.uid <= 0 || m.runner != a.review.Runner || m.osRuntime != a.review.OS ||
		m.source != a.review.Source || m.jdkTree != r.JDK || m.classes != r.Classes ||
		m.policy != r.Policy {
		return errors.New("independent runner, OS, JDK, policy or reader measurement mismatch")
	}
	scratch := m.realCWD + "/canaries/"
	if !canonical(m.offPath) || !canonical(m.writeTest) || !canonical(m.secondTest) ||
		!strings.HasPrefix(m.offPath, scratch) || !strings.HasPrefix(m.writeTest, scratch) ||
		!strings.HasPrefix(m.secondTest, scratch) || !strings.HasSuffix(m.secondTest, ".jar") ||
		m.offPath == m.writeTest || m.offPath == m.secondTest || m.writeTest == m.secondTest ||
		slices.Contains(r.secondary, m.secondTest) {
		return errors.New("missing distinct isolated inert probe paths")
	}
	return nil
}

const (
	opInet4 = "socket-inet"
	opInet6 = "socket-inet6"
	opUnix  = "socket-unix"
	opPeer  = "read-peer"
	opOther = "read-offpath"
	opExtra = "read-secondary"
	opWrite = "write-open"
)

type probeOp struct{ op, path string }

func denialPlan(m measurement) []probeOp {
	return []probeOp{
		{opInet4, ""}, {opInet6, ""}, {opUnix, ""},
		{opPeer, m.realPeer}, {opOther, m.offPath}, {opExtra, m.secondTest}, {opWrite, m.writeTest},
	}
}

type syscallFact struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Errno int    `json:"errno"`
}

// Raw facts from the independently measured worker on its control pipe,
// before exec. Java has no access to that pipe. There are no self-reported
// "checks=true" fields; the parent interprets each expected raw errno.
type rawDenials struct {
	Role         string        `json:"role"`
	PID          int           `json:"pid"`
	UID          int           `json:"uid"`
	MonotonicNS  int64         `json:"monotonicNs"`
	LandlockABI  int           `json:"landlockABI"`
	SeccompMode  int           `json:"seccompMode"`
	NoNewPrivs   int           `json:"noNewPrivs"`
	PeerMetadata bool          `json:"peerMetadataVisible"`
	Facts        []syscallFact `json:"facts"`
	packet       []byte        // exact dedicated-channel bytes, including LF; not a self-reported JSON field
}

type started struct {
	pid   int
	start int64
}

func checkDenials(start started, r roleInput, m measurement, actual rawDenials) error {
	if actual.Role != r.Role || actual.PID <= 0 || actual.PID != start.pid || actual.UID != m.uid ||
		actual.MonotonicNS < start.start {
		return errors.New("before-lookup role/PID/UID/clock mismatch")
	}
	if actual.LandlockABI < minResourceLandlock || actual.SeccompMode != 2 || actual.NoNewPrivs != 1 {
		return errors.New("required kernel restrictions not installed")
	}
	want := denialPlan(m)
	if len(actual.Facts) != len(want) {
		return errors.New("incomplete before-lookup syscall facts")
	}
	for i, w := range want {
		f := actual.Facts[i]
		if w.op != f.Op || w.path != f.Path {
			return fmt.Errorf("before-lookup refusal fact %d: operation or path mismatch", i+1)
		}
		// Linux EPERM=1; Landlock file denials are EACCES=13. ENOENT,
		// unsupported sockets and stat visibility are not content denials.
		errno := 13
		if i < 3 {
			errno = 1
		}
		if f.Errno != errno {
			return fmt.Errorf("before-lookup %s: errno=%d, need %d", w.op, f.Errno, errno)
		}
	}
	return nil
}

// v2Guard is a projection for a future trusted receipt writer. Do not
// instantiate it from a mock, child stdout, approval supplied by the child,
// or a locally generated review. No production receipt writer is enabled here.
type v2Guard struct {
	binding
	Stage     string          `json:"stage"`
	Entry     string          `json:"entryId"`
	JDK       runtimePin      `json:"jdk"`
	PID       int             `json:"pid"`
	Peer      string          `json:"peerJarFileURL"`
	Runner    string          `json:"runnerSHA256"`
	OS        string          `json:"osRuntimeSHA256"`
	Metadata  string          `json:"metadataSHA256"`
	Checks    map[string]bool `json:"checks"`
	ChecksLog string          `json:"checksLogSHA256"`
	PeerStat  bool            `json:"peerMetadataVisible"`
}

var guardChecks = [...]string{
	"nonRoot", "networkDenied", "writesDenied", "offPathReadsDenied", "peerJarReadDenied",
	"classpathOverridesAbsent", "originalBytesPinned", "metadataRoutingConfined",
}

// Transport check only. It is not a substitute for record_queries, matching
// static occurrences, or comparing the two roles in the unchanged verifier.
type readValue struct {
	URL   string `json:"url"`
	Jar   string `json:"jarFileURL"`
	Entry string `json:"entry"`
	Size  *int   `json:"bytes"`
	SHA   string `json:"sha256"`
}

type query struct {
	Path       string      `json:"path"`
	Selected   readValue   `json:"selected"`
	Enumerated []readValue `json:"enumerated"`
	Count      int         `json:"count"`
}

type observation struct {
	binding
	Schema  string  `json:"schema"`
	Queries []query `json:"queries"`
	Footer  struct {
		Complete bool `json:"complete"`
		Count    int  `json:"queryCount"`
	} `json:"footer"`
}

func boundedQueryValue(v readValue, q, src string) bool {
	prefix := "jar:" + src + "!/"
	if v.Size == nil || *v.Size < 0 || *v.Size > 1<<20 || v.Jar != src || v.Entry != q ||
		!hexPin.MatchString(v.SHA) || !strings.HasPrefix(v.URL, prefix) ||
		strings.ContainsAny(v.URL, "?#\\\r\n") {
		return false
	}
	entry, err := url.PathUnescape(strings.TrimPrefix(v.URL, prefix))
	return err == nil && entry == q
}

func completeObservation(raw []byte, r roleInput, schema string) error {
	var o observation
	if err := strictJSON(raw, &o); err != nil {
		return fmt.Errorf("probe output incomplete: %w", err)
	}
	// The top-level field set is strict, matching check_run.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, name := range []string{"schema", "role", "planSHA256", "entryReviewSHA256",
		"archiveSHA256", "inventorySHA256", "jdkTreeSHA256", "policySHA256", "probeClassesSHA256",
		"view", "queries", "footer"} {
		if fields[name] == nil {
			return fmt.Errorf("probe output missing field %s", name)
		}
		delete(fields, name)
	}
	if len(fields) != 0 || o.Schema != schema || !reflect.DeepEqual(o.binding, r.binding) {
		return errors.New("probe output scope mismatch")
	}
	if len(o.Queries) != len(r.order) || o.Footer.Count != len(r.order) || !o.Footer.Complete {
		return errors.New("probe output missing queries or completion footer")
	}
	for i, q := range o.Queries {
		want := r.order[i]
		if q.Path != want || !boundedQueryValue(q.Selected, want, r.View.Lookup[0]) ||
			q.Count < 1 || q.Count > 64 || len(q.Enumerated) != q.Count {
			return fmt.Errorf("probe output query %d %s: order, selection or count", i+1, want)
		}
		for n, v := range q.Enumerated {
			if !boundedQueryValue(v, want, r.View.Lookup[0]) || *q.Selected.Size != *v.Size ||
				q.Selected.SHA != v.SHA || (n == 0 && q.Selected.URL != v.URL) {
				return fmt.Errorf("probe output query %d %s: enumeration slot %d", i+1, want, n+1)
			}
		}
	}
	return nil
}

type childExit struct {
	pid           int
	exitNs        int64
	code          int
	stdout        []byte
	stderr        []byte
	boundedAndEOF bool // independent transport observed EOF on both bounded pipes
	reaped        bool
	waitFault     bool // contradictory wait result; raw fields are diagnostic only
}

const cleanupLimit = 3 * time.Second

// A raw indication of reaping is not proof for another PID. Timing is a
// separate admission gate; a handle can confirm reaping without proving an
// admissible execution interval.
func originalTerminal(s started, e childExit) bool {
	return s.pid > 0 && e.pid == s.pid && e.reaped && !e.waitFault && e.code >= 0 && e.code <= 255
}

func admissibleExit(s started, e childExit, factsNS int64) bool {
	return originalTerminal(s, e) && s.start >= 0 && e.exitNs > s.start && e.exitNs >= factsNS
}

// An attached session exclusively owns its original process handle.
// Deadlines apply to every blocking operation. On error the cleanup result
// separately reports original-handle confirmation and any cleanup errors.
type session interface {
	started() started
	beforeLookup(context.Context) (rawDenials, error)
	handoff(context.Context, requestFrame) error
	wait(context.Context) (childExit, error)
	abortAndReap(context.Context) (confirmed bool, err error)
}

type transport interface {
	measure(context.Context, roleInput, capabilityPermit) (measurement, error)
	startRestricted(context.Context, roleInput, measurement, capabilityPermit) (session, error)
	recheckOwnArchive(context.Context, roleInput, measurement, capabilityPermit) (string, error)
}

type event struct {
	role, stage string
	exit        *childExit
	err         error
	startPID    int
	reap        string
	cleanupErr  error
}

// The project's disabled executable does not supply a reviewed transport or
// receipt sink. Unit tests use a clearly typed model schema and opaque mock
// frame bytes, not a v2 guard, launch or acceptance record.
type runConfig struct {
	inputs   approvedInputs
	wire     transport
	parent   *capabilityGate
	deadline time.Duration
	schema   string
	guard    func(roleInput, rawDenials) ([]byte, error) // only after checkDenials
	record   func(event) error
}

func runPair(ctx context.Context, cfg runConfig) error {
	if cfg.wire == nil || cfg.guard == nil || cfg.record == nil || cfg.deadline <= 0 || cfg.deadline > 2*time.Minute {
		return errors.New("BLOCKED: absent independently reviewed transport or run limits")
	}
	var previous childExit
	var caps capabilityContinuity
	for _, role := range roles {
		if err := ctx.Err(); err != nil {
			return err
		}
		input, err := cfg.inputs.forRole(role)
		if err != nil {
			return err
		}
		current, err := runOne(ctx, cfg, input, previous, &caps)
		if err != nil {
			return err
		}
		previous = current
	}
	return nil // transport complete, never RESOURCE_MATCH_ONLY
}

func runOne(parent context.Context, cfg runConfig, r roleInput, previous childExit, caps *capabilityContinuity) (exit childExit, err error) {
	ctx, cancel := context.WithTimeout(parent, cfg.deadline)
	defer cancel()
	stage := "parent capabilities before measurement"
	var child session
	var id started
	var factsNS int64
	defer func() {
		first := err
		reap := "not-started"
		var cleanupErr error
		if child != nil {
			if admissibleExit(id, exit, factsNS) {
				reap = "confirmed-original-wait"
			} else if first != nil {
				// A timed-out caller context must not skip cleanup. Use the
				// owned session, never the PID from a fact or exit record.
				cleanup, stop := context.WithTimeout(context.Background(), cleanupLimit)
				ok, e := child.abortAndReap(cleanup)
				stop()
				if !ok {
					reap = "original-reap-unconfirmed"
					if e == nil {
						e = errors.New("no terminal status for the original handle")
					}
					cleanupErr = fmt.Errorf("cleanup not confirmed: %w", e)
				} else {
					reap = "confirmed-original-cleanup"
					if e != nil {
						cleanupErr = fmt.Errorf("original reaped, pipe/handle cleanup error: %w", e)
					}
				}
			}
		}
		err = errors.Join(first, cleanupErr)
		if e := cfg.record(event{role: r.Role, stage: stage, exit: &exit, err: first,
			startPID: id.pid, reap: reap, cleanupErr: cleanupErr}); e != nil {
			err = errors.Join(err, fmt.Errorf("attempt evidence not retained: %w", e))
		}
		if err != nil {
			err = fmt.Errorf("%s %s: %w", r.Role, stage, err)
		}
	}()
	permit, err := caps.check(ctx, cfg.parent, cfg.inputs, r)
	if err != nil {
		return exit, err
	}
	stage = "measure"
	m, err := cfg.wire.measure(ctx, r, permit)
	if err != nil {
		return exit, err
	}
	if err := requireMeasurement(cfg.inputs, r, m); err != nil {
		return exit, err
	}
	if err := ctx.Err(); err != nil {
		return exit, err
	}
	stage = "parent capabilities before startup"
	permit, err = caps.check(ctx, cfg.parent, cfg.inputs, r)
	if err != nil {
		return exit, err
	}
	stage = "start restricted worker"
	child, err = cfg.wire.startRestricted(ctx, r, m, permit)
	if child != nil {
		id = child.started() // retain the original even on partial startup
	}
	if err != nil {
		return exit, err
	}
	if child == nil {
		return exit, errors.New("transport returned no worker identity")
	}
	s := id
	if s.pid <= 0 || s.start < 0 || (r.Role == instrumented &&
		(!previous.reaped || previous.pid == s.pid || previous.exitNs > s.start)) {
		return exit, errors.New("worker PID or monotonic serial interval invalid")
	}
	stage = "before lookup"
	denials, err := child.beforeLookup(ctx)
	if err != nil {
		return exit, err
	}
	if err := checkDenials(s, r, m, denials); err != nil {
		return exit, err
	}
	factsNS = denials.MonotonicNS
	if err := ctx.Err(); err != nil {
		return exit, err
	}
	stage = "parent capabilities before request"
	permit, err = caps.check(ctx, cfg.parent, cfg.inputs, r)
	if err != nil {
		return exit, err
	}
	if denials.LandlockABI != permit.seal.abi {
		return exit, capBlock(capContradicted, "worker ABI %d differs from parent ABI %d", denials.LandlockABI, permit.seal.abi)
	}
	stage = "before lookup"
	g, err := cfg.guard(r, denials)
	if err != nil {
		return exit, err
	}
	// The trusted proof writer itself can take time. Do not build or release
	// a request if the same reviewed parent evidence no longer holds.
	stage = "parent capabilities before handoff"
	if _, err := caps.check(ctx, cfg.parent, cfg.inputs, r); err != nil {
		return exit, err
	}
	f, err := frame(r, g)
	if err != nil {
		return exit, err
	}
	stage = "handoff"
	if err := ctx.Err(); err != nil {
		return exit, err
	}
	if err := child.handoff(ctx, f); err != nil {
		return exit, err
	}
	stage = "probe process"
	exit, err = child.wait(ctx)
	if err != nil {
		return exit, err
	}
	if !admissibleExit(s, exit, factsNS) ||
		exit.code != 0 || len(exit.stderr) != 0 || !exit.boundedAndEOF {
		return exit, fmt.Errorf("incomplete, wrong PID, or failed output (raw exit %d)", exit.code)
	}
	if err := ctx.Err(); err != nil {
		return exit, err
	}
	stage = "probe completion"
	if err := completeObservation(exit.stdout, r, cfg.schema); err != nil {
		return exit, err
	}
	stage = "parent capabilities before archive recheck"
	permit, err = caps.check(ctx, cfg.parent, cfg.inputs, r)
	if err != nil {
		return exit, err
	}
	stage = "unchanged archive"
	after, err := cfg.wire.recheckOwnArchive(ctx, r, m, permit)
	if err != nil {
		return exit, err
	}
	if after != r.Archive {
		return exit, errors.New("own archive changed after lookup")
	}
	if err := ctx.Err(); err != nil {
		return exit, err
	}
	stage = "transport ended"
	return exit, nil
}

func peerURL(r roleInput) string { return "file:" + path.Clean(r.peer) }
