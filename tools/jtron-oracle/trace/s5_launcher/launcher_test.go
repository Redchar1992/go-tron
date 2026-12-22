package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const modeledSchema = "g13-model-observation-not-a-v2-receipt"

func modeledInputs() approvedInputs {
	res := approvedInputs{
		pins: independentPins{sha([]byte("model-plan")), sha([]byte("model-review-not-approval"))},
		review: entryReview{Root: "/model/unusable-g13", Policy: sha([]byte("model-policy")),
			Runner: sha([]byte("model-runner")), OS: sha([]byte("model-os")),
			Source: sha([]byte("model-source")), Classes: sha([]byte("model-classes"))},
		plan: plan{Inventory: sha([]byte("model-inventory")), JDK: runtimePin{Tree: sha([]byte("model-jdk"))},
			URLs: map[string]string{}, Archives: map[string]archive{}},
	}
	for i := 267; i > 0; i-- { // intentionally not lexical order
		res.plan.Order = append(res.plan.Order, fmt.Sprintf("g13/model/%03d.txt", i))
	}
	for _, role := range roles {
		res.plan.URLs[role] = "file:/inert-model/" + role + "/not-real.jar"
		const m, idx = "META-INF/MANIFEST.MF", "META-INF/INDEX.LIST"
		occ := func(n string, pos int, raw string) occurrence {
			return occurrence{Name: n, Bytes: len(raw), Pos: pos, Offset: 1, Review: n == idx,
				Digest: sha([]byte(raw)), Raw: base64.StdEncoding.EncodeToString([]byte(raw))}
		}
		a := archive{SHA256: sha([]byte("synthetic-" + role)), Bytes: 31, Metadata: map[string][]occurrence{
			m: {occ(m, 1, "Manifest-Version: 1.0\r\nMain-Class: org.tron.program.FullNode\r\n\r\n")},
		}}
		for i := 1; i <= 13; i++ {
			raw := fmt.Sprintf("JarIndex-Version: 1.0\n\nside-%d.jar\ng13/model\n\n", i)
			a.Metadata[idx] = append(a.Metadata[idx], occ(idx, i+1, raw))
		}
		res.plan.Archives[role] = a
	}
	return res
}

func TestDefaultBlocked(t *testing.T) {
	var b bytes.Buffer
	if got := defaultEntry(&b); got != 3 || !strings.Contains(b.String(), "no lookup started") {
		t.Fatalf("live entry not blocked: exit=%d %s", got, &b)
	}
	t.Logf("entry return=3 (no worker invoked): %s", &b)
}

func TestIndependentPinAndFrozenRouting(t *testing.T) {
	if _, err := bindReviewed(nil, nil, independentPins{}); err == nil || !strings.Contains(err.Error(), "independent") {
		t.Fatal("missing independent pins accepted")
	}
	if err := verifyPins(independentPins{sha(nil), sha(nil)}, []byte("changed"), nil); err == nil {
		t.Fatal("changed pinned bytes accepted")
	}
	var discarded any
	if err := strictJSON([]byte("{\"role\":\"x\",\"Role\":\"y\"}"), &discarded); err == nil {
		t.Fatal("ambiguous input key accepted")
	}
	if _, err := roleArtifact("file:/a/../b.jar"); err == nil {
		t.Fatal("path spelling alias accepted")
	}
	// Only the already frozen JSON is read, never its source JAR paths.
	f := os.Getenv("G13_STATIC_PLAN")
	if f == "" {
		t.Skip("explicit read-only frozen JSON path not provided")
	}
	info, err := os.Stat(f)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxJSON {
		t.Fatalf("frozen JSON unavailable: %v", err)
	}
	raw, err := os.ReadFile(f)
	const digest = "99ed769208d441d6c368b77d05192e6fa64af43c493e451788697bb6ffa02a6d"
	if err != nil || sha(raw) != digest {
		t.Fatalf("wrong v2 static-plan bytes: %v", err)
	}
	p, err := unpackPlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	willNotApprove := []byte("{\"schema\":\"g13-model-not-an-entry-review\"}")
	if _, err := bindReviewed(raw, willNotApprove, independentPins{digest, sha(willNotApprove)}); err == nil {
		t.Fatal("self-described review with matching digest accepted")
	}
	for _, role := range roles {
		jar, _ := roleArtifact(p.URLs[role])
		second, err := routes(p.Archives[role], jar)
		metadata, mdErr := metadataDigest(raw, role)
		if err != nil || mdErr != nil || !hexPin.MatchString(metadata) || len(second) != 13 {
			t.Fatalf("unexpected bindings for %s: %v %v", role, err, mdErr)
		}
		t.Logf("%s: frozen JSON only, 267 ordered paths, 13 secondary basenames, metadata=%s", role, metadata)
	}
	bad := p.Archives[control]
	first := &bad.Metadata["META-INF/INDEX.LIST"][0]
	b := []byte("JarIndex-Version: 1.0\n\n../rt.jar\ng13/test\n\n")
	first.Bytes, first.Digest, first.Raw = len(b), sha(b), base64.StdEncoding.EncodeToString(b)
	if _, err := routes(bad, "/inert-model/control/not-real.jar"); err == nil {
		t.Fatal("traversing metadata route accepted")
	}
}

type capturePipe struct {
	bytes.Buffer
	closeN int
	short  bool
}

func (p *capturePipe) Close() error { p.closeN++; return nil }
func (p *capturePipe) Write(b []byte) (int, error) {
	if p.short {
		return len(b) - 1, nil
	}
	return p.Buffer.Write(b)
}

func TestReleasePreservesRequestAndRawProof(t *testing.T) {
	r, err := modeledInputs().forRole(control)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("G13 MODEL OPAQUE BYTES, NOT A GUARD\r\nkept verbatim  \n")
	f, err := frame(r, raw)
	if err != nil {
		t.Fatal(err)
	}
	head, tail, found := bytes.Cut(f.Bytes, []byte("\n\n"))
	if !found || !bytes.Equal(tail, raw) || sha(append(bytes.Clone(head), '\n')) != f.RequestSHA ||
		sha(tail) != f.GuardSHA {
		t.Fatal("unexpected LF framing or digest coverage")
	}
	lines := strings.Split(string(head), "\n")
	keys := []string{"mode", "role", "planSHA256", "inventorySHA256", "entryReviewSHA256", "archiveSHA256",
		"archiveBytes", "jdkTreeSHA256", "policySHA256", "probeClassesSHA256", "beforeLookupSHA256",
		"workingDirectory", "launchClasspath", "lookupFileURL", "queryCount"}
	if lines[0] != "G07-RESOURCE-READ-V2" || len(lines) != 16+267 ||
		!slices.Equal(lines[16:], r.order) || lines[11] != "beforeLookupSHA256="+sha(raw) {
		t.Fatal("request prefix/order or before-lookup pin differs from G12 contract")
	}
	for i, k := range keys {
		if !strings.HasPrefix(lines[i+1], k+"=") {
			t.Fatalf("G12 input field %d: %s", i+1, lines[i+1])
		}
	}
	p := &capturePipe{}
	if err := writeRelease(p, f); err != nil || p.closeN != 1 {
		t.Fatalf("handoff/EOF: %v (%d closes)", err, p.closeN)
	}
	req, guard, err := readReleaseHeader(p)
	if err != nil || req != f.RequestSHA || guard != f.GuardSHA || !bytes.Equal(p.Bytes(), f.Bytes) {
		t.Fatal("worker release header consumed/reencoded Java stdin")
	}
	f.Bytes[len(f.Bytes)-1] ^= 1
	bad := &capturePipe{}
	if err := writeRelease(bad, f); err == nil || bad.Len() != 0 || bad.closeN != 1 {
		t.Fatal("bad proof bytes reached stdin, or pipe was left open")
	}
	if _, _, err := readReleaseHeader(strings.NewReader(releasePrefix)); err == nil {
		t.Fatal("truncated release header accepted")
	}
	f.Bytes[len(f.Bytes)-1] ^= 1
	s := &capturePipe{short: true}
	if err := writeRelease(s, f); !errors.Is(err, io.ErrShortWrite) || s.closeN != 1 {
		t.Fatal("failed write not propagated/closed")
	}
	b := bufio.NewReader(strings.NewReader("{\"role\":\"g13-model-facts\"}\nNEXT"))
	_, exact, err := readFacts(b)
	rest, _ := io.ReadAll(b)
	if err != nil || string(exact) != "{\"role\":\"g13-model-facts\"}\n" || string(rest) != "NEXT" {
		t.Fatal("fact pipe lost post-exec bytes")
	}
	if _, _, err := readFacts(bufio.NewReader(strings.NewReader("{\"role\":\"interrupted"))); err == nil {
		t.Fatal("unterminated kernel report accepted")
	}
}

// The model never invokes OS policy, creates a child process, or emits a
// guard/launch/review. Errors model raw transport/syscall returns.
type model struct {
	a          approvedInputs
	trace      []string
	events     []event
	alter      string
	cancel     context.CancelFunc
	closureErr error
	out        *attempt
}

func (m *model) hit(x, role string) { m.trace = append(m.trace, x+":"+role) }

func (m *model) measure(_ context.Context, r roleInput, _ capabilityPermit) (measurement, error) {
	m.hit("measure", r.Role)
	p, _ := roleArtifact(r.View.Lookup[0])
	v := measurement{roleBinding: r.binding, reviewRoot: m.a.review.Root,
		realCWD: r.View.Directory, realClasses: r.View.Launch[0], realJar: p, realPeer: r.peer,
		selfID: fileID{1, 2}, peerID: fileID{1, 3}, archive: r.Archive, archiveSize: r.bytes, uid: 123,
		runner: m.a.review.Runner, osRuntime: m.a.review.OS, source: m.a.review.Source,
		jdkTree: r.JDK, classes: r.Classes, policy: r.Policy, offPath: r.View.Directory + "/canaries/r.txt",
		secondTest: r.View.Directory + "/canaries/unlisted.jar", writeTest: r.View.Directory + "/canaries/w.txt"}
	switch m.alter {
	case "alias":
		v.realJar = "/resolved/elsewhere/not-real.jar"
	case "same-inode":
		v.selfID = v.peerID
	case "swap-before":
		v.archive = sha([]byte("same-size other input"))
	case "wrong-policy":
		v.policy = sha([]byte("unreviewed policy"))
	}
	return v, nil
}

func (m *model) startRestricted(_ context.Context, r roleInput, info measurement, _ capabilityPermit) (session, error) {
	m.hit("start", r.Role)
	s := started{pid: 345, start: 10}
	if r.Role == instrumented {
		s = started{pid: 346, start: 30}
		switch m.alter {
		case "pid-reuse":
			s.pid = 345
		case "overlap":
			s.start = 19
		}
	}
	return &modelChild{m, r, info, s}, nil
}

func (m *model) recheckOwnArchive(_ context.Context, r roleInput, _ measurement, _ capabilityPermit) (string, error) {
	m.hit("recheck", r.Role)
	if m.alter == "swap-after" && r.Role == control {
		return sha([]byte("changed after observation")), nil
	}
	return r.Archive, nil
}

type modelChild struct {
	m    *model
	r    roleInput
	info measurement
	s    started
}

func (c *modelChild) started() started { return c.s }

func (c *modelChild) beforeLookup(ctx context.Context) (rawDenials, error) {
	c.m.hit("facts", c.r.Role)
	report := rawDenials{Role: c.r.Role, PID: c.s.pid, UID: c.info.uid, MonotonicNS: c.s.start + 1,
		LandlockABI: 5, SeccompMode: 2, NoNewPrivs: 1, PeerMetadata: true}
	for i, o := range denialPlan(c.info) {
		e := 13
		if i < 3 {
			e = 1
		}
		report.Facts = append(report.Facts, syscallFact{o.op, o.path, e})
	}
	switch c.m.alter {
	case "wrong-role":
		report.Role = instrumented
	case "wrong-fact-pid":
		report.PID++
	case "facts-early":
		report.MonotonicNS = c.s.start - 1
	case "lack-policy":
		report.SeccompMode = 0
	case "partial-denials":
		report.Facts = report.Facts[:6]
	case "peer-missing":
		report.Facts[3].Errno = 2
	case "read-allowed":
		report.Facts[3].Errno = 0
	case "wrong-denial-path":
		report.Facts[3].Path = "/different/missing.jar"
	case "timeout":
		<-ctx.Done()
		return rawDenials{}, ctx.Err()
	case "interrupted":
		c.m.cancel()
	}
	return report, nil
}

func (c *modelChild) handoff(_ context.Context, f requestFrame) error {
	c.m.hit("handoff", c.r.Role)
	_, proof, found := bytes.Cut(f.Bytes, []byte("\n\n"))
	if !found || !bytes.HasPrefix(proof, []byte("G13 MODEL opaque; not a receipt\n")) {
		return errors.New("saw non-model frame")
	}
	if c.m.alter == "handoff-error" {
		return io.ErrShortWrite
	}
	return nil
}

func modelOutput(r roleInput, alter string) []byte {
	v := observation{Schema: modeledSchema, binding: r.binding}
	n := 15
	for _, p := range r.order {
		x := readValue{Jar: r.View.Lookup[0], Entry: p, URL: "jar:" + r.View.Lookup[0] + "!/" + p,
			Size: &n, SHA: sha([]byte("inert modeled bytes"))}
		v.Queries = append(v.Queries, query{Path: p, Selected: x, Enumerated: []readValue{x}, Count: 1})
	}
	v.Footer.Complete, v.Footer.Count = true, len(r.order)
	switch alter {
	case "reordered-output":
		v.Queries[0], v.Queries[1] = v.Queries[1], v.Queries[0]
	case "no-footer":
		v.Footer.Complete = false
	case "same-bytes-peer":
		v.Queries[0].Enumerated[0].URL = "jar:" + peerURL(r) + "!/" + r.order[0]
	}
	b, _ := json.Marshal(v)
	if alter == "cut-output" {
		b = b[:len(b)-9]
	}
	return b
}

func (c *modelChild) wait(_ context.Context) (childExit, error) {
	c.m.hit("wait/reap", c.r.Role)
	x := childExit{pid: c.s.pid, exitNs: c.s.start + 10, reaped: true, boundedAndEOF: true,
		stdout: modelOutput(c.r, c.m.alter)}
	switch c.m.alter {
	case "control-exit":
		x.code, x.stdout, x.stderr = 7, []byte("partial model"), []byte("first model failure")
	case "stderr":
		x.stderr = []byte("unexpected stderr")
	case "incomplete-pipe":
		x.boundedAndEOF = false
	case "wrong-exit-pid":
		x.pid++
	}
	return x, nil
}

func (c *modelChild) abortAndReap(ctx context.Context) (bool, error) {
	c.m.hit("abort/reap", c.r.Role)
	if ctx.Err() != nil {
		return false, errors.New("cleanup inherited canceled context")
	}
	return c.m.closureErr == nil, c.m.closureErr
}

func (m *model) config(deadline time.Duration) runConfig {
	return runConfig{inputs: m.a, wire: m, parent: defaultModelGate(m.a), deadline: deadline, schema: modeledSchema,
		guard: func(r roleInput, raw rawDenials) ([]byte, error) {
			m.hit("encode model proof", r.Role)
			return []byte(fmt.Sprintf("G13 MODEL opaque; not a receipt\npid=%d;role=%s\n", raw.PID, raw.Role)), nil
		},
		record: func(e event) error {
			m.hit("record", e.role)
			m.events = append(m.events, e)
			if m.alter == "sink-error" {
				return errors.New("model output unavailable")
			}
			if m.out != nil {
				return m.out.record(e)
			}
			return nil
		}}
}

func TestBoundaryCases(t *testing.T) {
	tests := []struct {
		alter, reason string
		passedStage   string
		reaped        bool
	}{
		{"alias", "alias refused", "measure", false},
		{"same-inode", "alias refused", "measure", false},
		{"swap-before", "archive changed", "measure", false},
		{"wrong-policy", "measurement mismatch", "measure", false},
		{"wrong-role", "role/PID/UID/clock mismatch", "facts", false},
		{"wrong-fact-pid", "role/PID/UID/clock mismatch", "facts", false},
		{"facts-early", "role/PID/UID/clock mismatch", "facts", false},
		{"lack-policy", "kernel restrictions not installed", "facts", false},
		{"partial-denials", "incomplete before-lookup", "facts", false},
		{"peer-missing", "read-peer: errno=2", "facts", false},
		{"read-allowed", "read-peer: errno=0", "facts", false},
		{"wrong-denial-path", "operation or path mismatch", "facts", false},
		{"timeout", "deadline exceeded", "facts", false},
		{"interrupted", "context canceled", "facts", false},
		{"handoff-error", "short write", "handoff", false},
		{"control-exit", "raw exit 7", "wait/reap", true},
		{"stderr", "incomplete, wrong PID, or failed", "wait/reap", true},
		{"incomplete-pipe", "incomplete, wrong PID, or failed", "wait/reap", true},
		{"wrong-exit-pid", "incomplete, wrong PID, or failed", "wait/reap", false},
		{"cut-output", "probe output incomplete", "wait/reap", true},
		{"no-footer", "missing queries or completion", "wait/reap", true},
		{"reordered-output", "query 1", "wait/reap", true},
		{"same-bytes-peer", "enumeration slot 1", "wait/reap", true},
		{"swap-after", "changed after lookup", "recheck", true},
		{"sink-error", "attempt evidence not retained", "recheck", true},
	}
	wantSteps := []string{"measure", "start", "facts", "encode model proof", "handoff", "wait/reap", "recheck"}
	for _, tt := range tests {
		t.Run(tt.alter, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m := &model{a: modeledInputs(), alter: tt.alter, cancel: cancel}
			deadline := time.Second
			if tt.alter == "timeout" {
				deadline = 10 * time.Millisecond
			}
			err := runPair(ctx, m.config(deadline))
			if err == nil || !strings.Contains(err.Error(), tt.reason) || len(m.events) != 1 {
				t.Fatalf("wrong terminal result %v: %v", err, m.trace)
			}
			var want []string
			for _, step := range wantSteps {
				want = append(want, step+":control")
				if step == tt.passedStage {
					break
				}
			}
			if tt.passedStage != "measure" && !tt.reaped {
				want = append(want, "abort/reap:control")
			}
			want = append(want, "record:control")
			if !slices.Equal(m.trace, want) {
				t.Fatalf("unexpected call footprint: got %v, want %v", m.trace, want)
			}
			if tt.alter == "control-exit" && (m.events[0].exit.code != 7 ||
				string(m.events[0].exit.stderr) != "first model failure") {
				t.Fatal("lost child's raw first failure")
			}
			t.Logf("refused: %v | calls=%v", err, m.trace)
		})
	}
}

func TestSerialRecoveryAndFirstFailureEvidence(t *testing.T) {
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir()) // /var -> /private/var on this Mac
	if err != nil {
		t.Fatal(err)
	}
	badDir := filepath.Join(base, "first")
	first, err := newAttempt(badDir)
	if err != nil {
		t.Fatal(err)
	}
	m := &model{a: modeledInputs(), alter: "read-allowed", out: first}
	if err := runPair(ctx, m.config(time.Second)); err == nil {
		t.Fatal("inert denied open failure accepted")
	}
	if err := first.close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(badDir, "control.diagnostic.json")
	old, _ := os.ReadFile(file)
	want, err := newAttempt(badDir)
	if err == nil {
		want.close()
		t.Fatal("existing diagnostic directory reused")
	}
	secondDir := filepath.Join(base, "corrected-new")
	second, err := newAttempt(secondDir)
	if err != nil {
		t.Fatal(err)
	}
	m = &model{a: modeledInputs(), out: second}
	if err := runPair(ctx, m.config(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := second.close(); err != nil {
		t.Fatal(err)
	}
	reread, _ := os.ReadFile(file)
	files, err := os.ReadDir(secondDir)
	if len(old) == 0 || !bytes.Equal(old, reread) || err != nil || len(files) != 2 ||
		files[0].Name() != "control.diagnostic.json" || files[1].Name() != "instrumented.diagnostic.json" ||
		!strings.Contains(string(old), "read-peer") ||
		slices.Index(m.trace, "wait/reap:control") >= slices.Index(m.trace, "start:instrumented") ||
		slices.Index(m.trace, "recheck:control") >= slices.Index(m.trace, "start:instrumented") {
		t.Fatalf("no fresh serial recovery, or first evidence lost: %v", m.trace)
	}
	t.Logf("model recovery preserved first failure, 2 serial role diagnostics: %v", m.trace)
	for _, fault := range []string{"pid-reuse", "overlap"} {
		m := &model{a: modeledInputs(), alter: fault}
		if err := runPair(ctx, m.config(time.Second)); err == nil ||
			slices.Contains(m.trace, "facts:instrumented") || slices.Contains(m.trace, "handoff:instrumented") ||
			!slices.Contains(m.trace, "abort/reap:instrumented") {
			t.Fatalf("%s did not stop before 2nd-role handoff: %v %v", fault, err, m.trace)
		}
		t.Logf("%s: instrumented has no facts/request; aborted/reaped model worker", fault)
	}
	m = &model{a: modeledInputs(), alter: "read-allowed", closureErr: errors.New("model cleanup refusal")}
	err = runPair(ctx, m.config(time.Second))
	if err == nil || !strings.Contains(err.Error(), "read-peer") || !strings.Contains(err.Error(), "cleanup not confirmed") {
		t.Fatalf("first error or unconfirmed cleanup swallowed: %v", err)
	}
}

func fields(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			out = append(out, fields(f.Type)...)
		} else {
			out = append(out, strings.Split(f.Tag.Get("json"), ",")[0])
		}
	}
	slices.Sort(out)
	return out
}

func TestV2ReceiptFieldProjectionOnly(t *testing.T) {
	base := []string{"role", "planSHA256", "entryReviewSHA256", "inventorySHA256", "archiveSHA256",
		"view", "jdkTreeSHA256", "policySHA256", "probeClassesSHA256"}
	guard := append(slices.Clone(base), "stage", "entryId", "jdk", "pid", "peerJarFileURL",
		"runnerSHA256", "osRuntimeSHA256", "metadataSHA256", "checks", "checksLogSHA256", "peerMetadataVisible")
	launch := append(slices.Clone(base), "schema", "pid", "startNs", "exitNs", "beforeLookupSHA256",
		"afterArchiveSHA256", "exitCode", "stdoutSHA256", "stderrSHA256")
	for _, check := range []struct{ got, want []string }{
		{fields(reflect.TypeFor[v2Guard]()), guard}, {fields(reflect.TypeFor[v2Launch]()), launch},
	} {
		slices.Sort(check.want)
		if !slices.Equal(check.got, check.want) {
			t.Fatalf("v2 receipt shape differs: %v", check.got)
		}
	}
	t.Log("v2 field names only; no formal receipt constructed")
}

func TestActualInertPinnedBytes(t *testing.T) {
	old := []byte("inert A\n")
	tmp := t.TempDir()
	f := filepath.Join(tmp, "owned-contained-test.txt")
	for i, v := range []struct {
		bytes []byte
		ok    bool
	}{
		{old, true}, {[]byte("inert B\n"), false}, {old[:len(old)-1], false},
		{append(bytes.Clone(old), 'X'), false}, {old, true},
	} {
		if err := os.WriteFile(f, v.bytes, 0600); err != nil {
			t.Fatal(err)
		}
		s, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		err = errors.Join(checkExactBytes(s, int64(len(old)), sha(old)), s.Close())
		if (err == nil) != v.ok {
			t.Fatalf("inert parent identity step %d: %v", i, err)
		}
	}
	t.Log("actual inert test file: original and recovery match; same-size mutation, truncation and extra byte reject")
}
