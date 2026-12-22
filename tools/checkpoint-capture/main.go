//go:build linux || darwin

// checkpoint-capture scans a predeclared mainnet interval or prepares
// two offline LevelDB inputs. Neither operation is a sign-off.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/tools/jtron-oracle/trace"
)

type plan struct {
	Network       string            `json:"network"`
	Source        checkpoint.Anchor `json:"source"`
	Parent        checkpoint.Anchor `json:"parent"`
	Child         checkpoint.Anchor `json:"child"`
	ParentSigner  string            `json:"parentSigningAddress,omitempty"`
	JavaSHA       string            `json:"javaSHA256"`
	JavaVersion   string            `json:"javaVersion"`
	JarSHA        string            `json:"fullNodeSHA256"`
	ConfigSHA     string            `json:"configSHA256"`
	TraceRevision string            `json:"traceRevision,omitempty"`
	TraceHookSHA  string            `json:"traceHookSHA256,omitempty"`
}

type options struct {
	source, file, java, jar, config, out string
	handoff, probes, expect, traceFile   string
	bundle, verifyBundle, scan, solidSHA string
	review                               scanReview
	inspect, execute                     bool
	timeout                              time.Duration
}

type stage struct {
	Launch    bool                  `json:"requiresJava"`
	ConfigSHA string                `json:"effectiveConfigSHA256,omitempty"`
	ExitCode  *int                  `json:"exitCode,omitempty"`
	Tip       *checkpoint.NativeTip `json:"observed,omitempty"`
	Database  *databaseDigest       `json:"database,omitempty"`
	Trace     *trace.Summary        `json:"javaTrace,omitempty"`
}

type report struct {
	Status string               `json:"status"`
	Source checkpoint.NativeTip `json:"source"`
	Plan   *plan                `json:"plan,omitempty"`
	Scan   *scanProof           `json:"scan,omitempty"`
	Parent *stage               `json:"parent,omitempty"`
	Child  *stage               `json:"child,omitempty"`
}

func main() {
	var o options
	flag.StringVar(&o.source, "source", "", "dedicated offline mainnet LevelDB database directory")
	flag.BoolVar(&o.inspect, "inspect", false, "only inspect the native source tip (no plan or Java required)")
	flag.StringVar(&o.handoff, "handoff", "", "sealed frozen/ pair for offline handoff or bundle verification")
	flag.StringVar(&o.traceFile, "trace", "", "sealed child/trace.json for a trace-enabled -handoff")
	flag.StringVar(&o.probes, "verify-probes", "", "recheck exported probe reads offline (requires -expect-sha256)")
	flag.StringVar(&o.scan, "scan", "", "scan a sealed offline mainnet archive (requires both pins and new -out)")
	flag.StringVar(&o.solidSHA, "solid-sha256", "", "independently trusted solid.json SHA-256 for -scan")
	flag.StringVar(&o.review.dir, "verify-scan", "", "sealed scan result for new-target capture or read-only -verify-bundle")
	flag.StringVar(&o.review.archive, "scan-archive", "", "original offline interval for -verify-scan")
	flag.StringVar(&o.review.pin, "scan-report-sha256", "", "independently trusted report.json SHA-256 for -verify-scan")
	flag.StringVar(&o.bundle, "bundle", "", "build a replay fixture from sealed inputs (requires -handoff and new -out)")
	flag.StringVar(&o.verifyBundle, "verify-bundle", "", "rebuild and compare a sealed fixture offline (requires -handoff)")
	flag.StringVar(&o.expect, "expect-sha256", "", "trusted SHA-256 of registration.json (-scan), manifest.json, handoff.json (-verify-probes), recipe.json (-bundle) or bundle.json (-verify-bundle)")
	flag.StringVar(&o.file, "plan", "", "predeclared JSON anchors and toolchain pins")
	flag.StringVar(&o.java, "java", "", "trusted java executable")
	flag.StringVar(&o.jar, "jar", "", "trusted FullNode.jar")
	flag.StringVar(&o.config, "config", "", "standalone, key-free mainnet HOCON config")
	flag.StringVar(&o.out, "out", "", "new private directory for scan, capture, optional handoff probes or bundle")
	flag.DurationVar(&o.timeout, "timeout", 30*time.Minute, "total deadline including scan review, both copies and Java runs")
	flag.BoolVar(&o.execute, "execute", false, "opt in to running Java and P2P on isolated linux/amd64 (default: dry run)")
	flag.Parse()
	// Even if all three shell variables expand to empty strings, a
	// requested scan review must never become an unreviewed operation.
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "verify-scan", "scan-archive", "scan-report-sha256":
			if f.Value.String() == "" {
				os.Exit(printScan(os.Stdout, nil, fmt.Errorf("%w: empty -%s", missingScanInput, f.Name)))
			}
		}
	})
	if flag.NArg() != 0 || o.timeout <= 0 || (o.inspect && o.execute) {
		flag.Usage()
		os.Exit(2)
	}
	if o.execute && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
		fmt.Fprintln(os.Stderr, "execution requires isolated linux/amd64 for java-tron LevelDB")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	r, err := run(ctx, o)
	cancel()
	stop()
	if o.scan != "" || o.review != (scanReview{}) || errors.Is(err, missingScanInput) {
		os.Exit(printScan(os.Stdout, r, err))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkpoint-capture:", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o options) (any, error) {
	if o.review != (scanReview{}) {
		capturing := o.source != "" && o.file != "" && o.handoff == ""
		if o.inspect || o.scan != "" || o.solidSHA != "" || o.bundle != "" || o.probes != "" ||
			(!capturing && o.verifyBundle == "") {
			return nil, errors.New("scan review requires -source and -plan or read-only -verify-bundle")
		}
	}
	if o.scan != "" || o.solidSHA != "" {
		return runScan(ctx, o)
	}
	if o.bundle != "" || o.verifyBundle != "" {
		return runBundle(ctx, o)
	}
	if o.traceFile != "" && o.handoff == "" {
		return nil, errors.New("-trace is only an input for -handoff")
	}
	if o.handoff == "" && o.probes == "" {
		if o.expect != "" {
			return nil, errors.New("-expect-sha256 requires -handoff or -verify-probes")
		}
		return capture(ctx, o, originalTarget)
	}
	if o.execute || o.inspect || o.source != "" || o.java != "" || o.jar != "" || o.config != "" ||
		(o.handoff != "" && o.probes != "") {
		return nil, errors.New("offline handoff and probe verification cannot be combined with another mode")
	}
	if o.handoff != "" {
		return verifyHandoff(ctx, o)
	}
	if o.out != "" || o.file != "" {
		return nil, errors.New("-verify-probes is read-only and uses only the pinned handoff report")
	}
	return verifyProbes(ctx, o.probes, o.expect)
}

func readPlan(path string) (*plan, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, errors.New("plan must be a small regular JSON file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parsePlan(raw)
}

func parsePlan(raw []byte) (*plan, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p plan
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if dec.Decode(new(any)) != io.EOF || p.Network != "mainnet" || p.JavaVersion == "" {
		return nil, errors.New("expected one mainnet plan with pinned javaVersion")
	}
	if p.ParentSigner != "" {
		if _, err := p.signer(); err != nil {
			return nil, err
		}
	}
	// Old plans omit both pins. Explicit null/empty pins are not a request
	// to downgrade to an untraced capture.
	var pins struct {
		Revision json.RawMessage `json:"traceRevision"`
		Hook     json.RawMessage `json:"traceHookSHA256"`
	}
	if err := json.Unmarshal(raw, &pins); err != nil {
		return nil, err
	}
	if pins.Revision != nil || pins.Hook != nil {
		if err := trace.CheckSource(p.TraceRevision, p.TraceHookSHA); err != nil {
			return nil, err
		}
	}
	for _, a := range []checkpoint.Anchor{p.Source, p.Parent, p.Child} {
		if err := a.Validate(); err != nil {
			return nil, err
		}
		if a.Number == 0 || a.Timestamp == 0 {
			return nil, errors.New("capture requires positive heights and timestamps")
		}
	}
	if p.Child.Number-1 != p.Parent.Number || p.Child.Timestamp <= p.Parent.Timestamp ||
		p.Source.Number > p.Parent.Number ||
		(p.Source.Number == p.Parent.Number && p.Source != p.Parent) ||
		(p.Source.Number < p.Parent.Number && p.Source.Timestamp >= p.Parent.Timestamp) {
		return nil, errors.New("require S <= H-1, consecutive parent and child, and ordered timestamps")
	}
	return &p, nil
}

func (p plan) signer() ([]byte, error) {
	key, err := hex.DecodeString(p.ParentSigner)
	if err != nil || len(key) != 21 || key[0] != 0x41 || hex.EncodeToString(key) != p.ParentSigner {
		return nil, errors.New("handoff requires an independently pinned H-2 parentSigningAddress (41-prefixed hex)")
	}
	return key, nil
}

func digest(b []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func checkFile(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return fmt.Errorf("SHA-256 mismatch for %s", path)
	}
	return nil
}

func (o *options) paths(src *coldTree) error {
	for _, p := range []*string{&o.java, &o.jar, &o.config, &o.out} {
		if *p == "" {
			return errors.New("require -java, -jar, -config and -out")
		}
		abs, err := filepath.Abs(*p)
		if err != nil {
			return err
		}
		*p = abs
	}
	for _, path := range []string{o.java, o.jar, o.config, o.file} {
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() || st.Size() == 0 || (path == o.java && st.Mode().Perm()&0111 == 0) {
			return fmt.Errorf("expected nonempty regular file (executable for Java): %s", path)
		}
	}
	// Reject aliases before reading a potentially large interval. Resolve
	// the destination against all protected trees in the same path check.
	for _, root := range []string{o.review.dir, o.review.archive} {
		if root == "" {
			continue
		}
		if err := checkScanDir(root); err != nil {
			return err
		}
		if err := o.newOutput(root); err != nil {
			return err
		}
	}
	return o.newOutput(o.source, src)
}

// Use the same resolved destination for validation and creation. Also guard
// against output aliases through a case-insensitive volume or bind mount.
func (o *options) newOutput(root string, sources ...*coldTree) error {
	abs, err := filepath.Abs(o.out)
	if err != nil {
		return err
	}
	if err := checkpoint.ValidateExport(abs, root); err != nil {
		return err
	}
	if _, err := os.Lstat(abs); err == nil {
		return errors.New("refusing existing output; use a new directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return err
	}
	dst, err := os.Stat(parent)
	if err != nil {
		return err
	}
	st, err := os.Stat(root)
	if err != nil {
		return err
	}
	if os.SameFile(st, dst) {
		return errors.New("output must be outside the protected directory")
	}
	for _, src := range sources {
		for _, st := range src.files {
			if st.IsDir() && os.SameFile(st, dst) {
				return errors.New("output must be outside the source database")
			}
		}
	}
	o.out = filepath.Join(parent, filepath.Base(abs))
	return nil
}

func capture(ctx context.Context, o options, fixed fixedTarget) (*report, error) {
	if o.source == "" || (o.inspect && o.execute) {
		return nil, errors.New("require -source and only one capture mode")
	}
	source, err := filepath.EvalSymlinks(o.source)
	if err != nil {
		return nil, err
	}
	o.source, err = filepath.Abs(source)
	if err != nil {
		return nil, err
	}
	src, err := lockTree(ctx, o.source)
	if err != nil {
		return nil, err
	}
	defer src.close()
	tip, err := checkpoint.InspectLevelDB(o.source)
	if err != nil {
		return nil, fmt.Errorf("inspect offline source: %w", err)
	}
	if err = src.walk(ctx, nil); err != nil {
		return nil, err
	}
	r := &report{Status: "INSPECTED", Source: tip}
	if o.inspect {
		return r, nil
	}
	if err = o.paths(src); err != nil {
		return nil, err
	}
	p, err := readPlan(o.file)
	if err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	if p.Source != tip.Anchor {
		return nil, fmt.Errorf("source tip differs from plan: got %+v", tip.Anchor)
	}
	if err = checkFile(o.java, p.JavaSHA); err != nil {
		return nil, err
	}
	if err = checkFile(o.jar, p.JarSHA); err != nil {
		return nil, err
	}
	base, err := os.ReadFile(o.config)
	if err != nil {
		return nil, err
	}
	if digest(base) != p.ConfigSHA {
		return nil, errors.New("base config SHA-256 mismatch")
	}
	if err = checkConfig(base); err != nil {
		return nil, err
	}
	// Both dry run and execution must independently establish the target.
	// Nothing below may rely on a PLANNED receipt from an earlier invocation.
	scan, err := o.review.preflight(ctx, p, fixed)
	if err != nil {
		return nil, err
	}
	if scan != nil {
		// Reading the entire interval can take hours. Recheck the locked
		// source before creating even the output directory or version log.
		if err := src.walk(ctx, nil); err != nil {
			return nil, err
		}
		if err := o.review.recheck(ctx, scan); err != nil {
			return nil, err
		}
		r.Scan = scan.proof("SCAN_PRECHECKED")
	}
	r.Status, r.Plan = "PLANNED", p
	r.Parent = &stage{Launch: p.Source != p.Parent}
	if r.Parent.Launch {
		r.Parent.ConfigSHA = digest(configFor(base, p.Parent.Number))
	}
	r.Child = &stage{Launch: true, ConfigSHA: digest(configFor(base, p.Child.Number))}
	if !o.execute {
		return r, ctx.Err()
	}
	job := captureRun{options: o, selected: scan}
	if err = job.executePlan(ctx, src, base, r); err != nil {
		return nil, err
	}
	return r, nil
}
