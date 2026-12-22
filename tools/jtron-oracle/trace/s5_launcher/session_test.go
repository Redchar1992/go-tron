package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// This fixture exercises the actual session over in-process io.Pipe
// endpoints. No child process, signal, Linux syscall or formal receipt.
type inertHandle struct {
	mu         sync.Mutex
	id         started
	fault      string
	notice     chan struct{}
	noticeOnce sync.Once
	end        bool
	signal     func()
	stops      int
	waits      int
	reaped     int
	releases   int
	terminal   childExit
}

func (h *inertHandle) identity() started { return h.id }
func (h *inertHandle) poll() (childExit, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.end {
		return childExit{}, false, nil
	}
	return h.terminal, true, nil
}
func (h *inertHandle) finish(e childExit) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stops != 0 {
		return
	}
	h.terminal = e
	switch h.fault {
	case "wrong-exit-pid", "contradictory-wait", "invalid-exit-status":
		// A wrong event was delivered; the original has not exited.
	default:
		h.end = true
	}
	h.noticeOnce.Do(func() { close(h.notice) })
}
func (h *inertHandle) wait(ctx context.Context) (childExit, error) {
	h.mu.Lock()
	h.waits++
	if h.stops > 0 && h.fault == "cleanup-failed" {
		h.mu.Unlock()
		return childExit{}, errors.New("model original handle wait not confirmed")
	}
	h.mu.Unlock()
	select {
	case <-ctx.Done():
		return childExit{}, ctx.Err()
	case <-h.notice:
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stops > 0 && h.fault == "cleanup-failed" {
		return childExit{}, errors.New("model original handle wait not confirmed")
	}
	e := h.terminal
	if h.stops == 0 {
		switch h.fault {
		case "wrong-exit-pid":
			e.pid++
		case "contradictory-wait":
			return e, errors.New("model wait error with a claimed terminal state")
		case "invalid-exit-status":
			e.code = -1
		case "bad-exit-clock":
			e.exitNs = h.id.start
		}
	}
	if e.pid == h.id.pid && e.reaped && e.code >= 0 {
		h.reaped++
	}
	return e, nil
}
func (h *inertHandle) terminate() error {
	h.mu.Lock()
	if h.end {
		h.mu.Unlock()
		return errors.New("test attempted to terminate an already confirmed handle")
	}
	h.stops++
	h.end = h.fault != "cleanup-failed"
	h.terminal = childExit{pid: h.id.pid, exitNs: h.id.start + 10, code: 137, reaped: h.end}
	h.noticeOnce.Do(func() { close(h.notice) })
	h.mu.Unlock()
	h.signal()
	if h.fault == "cleanup-failed" {
		return errors.New("model termination not confirmed")
	}
	return nil
}
func (h *inertHandle) release() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.releases++
	if h.releases != 1 {
		return errors.New("test original handle closed twice")
	}
	return nil
}

type injectWriter struct {
	*io.PipeWriter
	mode      string
	writes    int
	closes    int
	bodyStart chan struct{}
}

func (w *injectWriter) Write(b []byte) (int, error) {
	w.writes++
	if w.writes == 2 {
		close(w.bodyStart)
		if w.mode == "short-write" {
			return w.PipeWriter.Write(b[:7]) // short n with no error
		}
	}
	return w.PipeWriter.Write(b)
}

func (w *injectWriter) Close() error {
	w.closes++
	return w.PipeWriter.Close()
}

type flight struct {
	h          *inertHandle
	writer     *injectWriter
	input      []byte
	readEOF    bool
	done       chan struct{}
	bodyStart  chan struct{}
	stdoutSent []byte
	factPacket []byte
}

type memoryWire struct {
	m       *model
	alter   string
	flights map[string]*flight
	cancel  context.CancelFunc
}

func (w *memoryWire) measure(ctx context.Context, r roleInput, p capabilityPermit) (measurement, error) {
	return w.m.measure(ctx, r, p)
}
func (w *memoryWire) recheckOwnArchive(ctx context.Context, r roleInput, m measurement, p capabilityPermit) (string, error) {
	return w.m.recheckOwnArchive(ctx, r, m, p)
}
func (w *memoryWire) startRestricted(_ context.Context, r roleInput, m measurement, _ capabilityPermit) (session, error) {
	w.m.hit("start", r.Role)
	alter := w.alter
	id := started{pid: 345, start: 10}
	if r.Role == instrumented {
		alter = ""
		id = started{pid: 346, start: 30}
	}
	factR, factW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	inR, inW := io.Pipe()
	end := func() {
		inR.Close()
		factW.Close()
		outW.Close()
		errW.Close()
	}
	h := &inertHandle{id: id, fault: alter, notice: make(chan struct{}), signal: end}
	f := &flight{h: h, done: make(chan struct{}), bodyStart: make(chan struct{})}
	w.flights[r.Role] = f
	writer := &injectWriter{PipeWriter: inW, mode: alter, bodyStart: f.bodyStart}
	f.writer = writer
	s, err := attachPipes(h, r, m, parentPipes{factR, outR, errR, writer})
	if err != nil {
		end()
		close(f.done)
		return s, err
	}
	go w.speak(r, m, w.cancel, alter, f, inR, factW, outW, errW, end)
	if alter == "partial-start" {
		return s, errors.New("model post-spawn attachment failed")
	}
	return s, nil
}

func writeSlices(w io.Writer, b []byte, slice int) error {
	for len(b) != 0 {
		got := min(slice, len(b))
		n, err := w.Write(b[:got])
		if err != nil {
			return err
		}
		if n != got {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func (w *memoryWire) speak(r roleInput, m measurement, cancel context.CancelFunc, alter string, f *flight,
	in *io.PipeReader, facts, out, stderr *io.PipeWriter, end func()) {
	defer close(f.done)
	defer end()
	h := f.h
	a := rawDenials{Role: r.Role, PID: h.id.pid, UID: m.uid, MonotonicNS: h.id.start + 1,
		LandlockABI: 5, SeccompMode: 2, NoNewPrivs: 1, PeerMetadata: true}
	for i, x := range denialPlan(m) {
		errno := 13
		if i < 3 {
			errno = 1
		}
		a.Facts = append(a.Facts, syscallFact{x.op, x.path, errno})
	}
	switch alter {
	case "wrong-fact-pid":
		a.PID++
	case "peer-missing":
		a.Facts[3].Errno = 2
	case "read-allowed", "cleanup-failed":
		a.Facts[3].Errno = 0
	}
	packet, _ := json.Marshal(a)
	packet = append(packet, '\n')
	f.factPacket = bytes.Clone(packet) // before any of these bytes crosses the pipe
	switch alter {
	case "stdout-fact-spoof":
		_, _ = out.Write(packet)
		// No fact on its actual channel.
		facts.Close()
	case "facts-open":
		// Valid line, intentionally no EOF. Parent must not release G12.
		if err := writeSlices(facts, packet, 23); err != nil {
			return
		}
	case "timeout", "partial-start":
		// Intentionally no fact or EOF until cancellation.
	default:
		switch alter {
		case "extra-facts":
			packet = append(packet, []byte("untrusted model log\n")...)
		case "fact-overflow":
			packet = bytes.Repeat([]byte{'x'}, maxGuard+2)
		case "fact-truncated":
			packet = packet[:len(packet)-1]
		case "fact-extra-field":
			packet = append(bytes.Clone(packet[:len(packet)-2]), []byte(",\"claimedApproval\":true}\n")...)
		}
		if err := writeSlices(facts, packet, 19); err != nil {
			return
		}
		facts.Close()
	}
	if alter == "backpressure" {
		header := make([]byte, releaseLen)
		n, _ := io.ReadFull(in, header)
		f.input = header[:n]
		if n != releaseLen {
			return
		}
		<-f.bodyStart // ensure the body write has reached the blocked boundary
		cancel()
		// Abort closes the original read endpoint; there is no body read.
		return
	}
	var err error
	f.input, err = io.ReadAll(in)
	f.readEOF = err == nil
	if err != nil || len(f.input) <= releaseLen || alter == "short-write" {
		return
	}
	if alter == "cancel-at-eof" {
		cancel()
		return
	}
	exit := childExit{pid: h.id.pid, exitNs: h.id.start + 10, reaped: true}
	switch alter {
	case "control-exit":
		exit.code = 7
		if _, err := stderr.Write([]byte("first model error")); err != nil {
			return
		}
		f.stdoutSent = []byte("partial output")
	case "stdout-overflow":
		f.stdoutSent = bytes.Repeat([]byte("m"), maxJSON+2)
	default:
		f.stdoutSent = modelOutput(r, alter)
	}
	if err := writeSlices(out, f.stdoutSent, 271); err != nil {
		return
	}
	out.Close()
	stderr.Close()
	h.finish(exit)
}

func configuredWire(t *testing.T, alter string, timeout time.Duration) (context.Context, *memoryWire, runConfig) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := &model{a: modeledInputs()}
	w := &memoryWire{m: m, cancel: cancel, alter: alter, flights: map[string]*flight{}}
	cfg := m.config(timeout)
	cfg.wire = w
	cfg.guard = func(r roleInput, d rawDenials) ([]byte, error) {
		m.hit("encode model proof", r.Role)
		if !bytes.Equal(d.packet, w.flights[r.Role].factPacket) || len(d.packet) == 0 {
			return nil, errors.New("dedicated fact packet changed before model proof handoff")
		}
		return modelGuard(r, d.PID), nil
	}
	return ctx, w, cfg
}

func modelGuard(r roleInput, pid int) []byte {
	return []byte(fmt.Sprintf("G14 MODEL ONLY; NOT A GUARD\r\nrole=%s pid=%d  \n", r.Role, pid))
}

func finishFlight(t *testing.T, f *flight) {
	t.Helper()
	select {
	case <-f.done:
	case <-time.After(time.Second):
		t.Fatal("in-memory peer remained blocked after cleanup")
	}
}

func TestG14ActualPipeSession(t *testing.T) {
	for _, tc := range []struct {
		alter, reason               string
		stops, waits                int
		hasFullRelease, unconfirmed bool
	}{
		{"normal", "", 0, 1, true, false},
		{"wrong-fact-pid", "role/PID/UID/clock mismatch", 1, 1, false, false},
		{"peer-missing", "errno=2", 1, 1, false, false},
		{"read-allowed", "errno=0", 1, 1, false, false},
		{"cut-output", "probe output incomplete", 0, 1, true, false},
		{"wrong-exit-pid", "wrong PID", 1, 2, true, false},
		{"timeout", "deadline exceeded", 1, 1, false, false},
		{"control-exit", "raw exit 7", 0, 1, true, false},
		{"cleanup-failed", "cleanup not confirmed", 1, 1, false, true},
		{"facts-open", "deadline exceeded", 1, 1, false, false},
		{"fact-truncated", "one bounded line then EOF", 1, 1, false, false},
		{"extra-facts", "one bounded line then EOF", 1, 1, false, false},
		{"fact-extra-field", "unexpected dedicated facts fields", 1, 1, false, false},
		{"stdout-fact-spoof", "before lookup", 1, 1, false, false},
		{"fact-overflow", "pipe byte limit", 1, 1, false, false},
		{"short-write", "short write", 1, 1, false, false},
		{"backpressure", "context canceled", 1, 1, false, false},
		{"cancel-at-eof", "context canceled", 1, -1, true, false},
		{"partial-start", "post-spawn attachment failed", 1, 1, false, false},
		{"contradictory-wait", "claimed terminal state", 1, 2, true, false},
		{"invalid-exit-status", "nonterminal wait", 1, 2, true, false},
		{"bad-exit-clock", "incomplete, wrong PID, or failed output", 0, 1, true, false},
		{"stdout-overflow", "pipe byte limit", 1, -1, true, false},
	} {
		t.Run(tc.alter, func(t *testing.T) {
			deadline := 2 * time.Second
			if tc.alter == "timeout" || tc.alter == "facts-open" {
				deadline = 35 * time.Millisecond
			}
			ctx, w, cfg := configuredWire(t, tc.alter, deadline)
			err := runPair(ctx, cfg)
			controlFlight := w.flights[control]
			if controlFlight == nil {
				t.Fatal("test never attached first session")
			}
			finishFlight(t, controlFlight)
			h := controlFlight.h
			if tc.reason == "" {
				next := w.flights[instrumented]
				if err != nil || next == nil || !slices.Equal(w.m.trace, []string{
					"measure:control", "start:control", "encode model proof:control", "recheck:control", "record:control",
					"measure:instrumented", "start:instrumented", "encode model proof:instrumented",
					"recheck:instrumented", "record:instrumented",
				}) {
					t.Fatalf("positive flow: %v calls=%v", err, w.m.trace)
				}
				finishFlight(t, next)
				if next.h.stops != 0 || next.h.waits != 1 || next.h.releases != 1 {
					t.Fatalf("second handle counts: stop=%d wait=%d release=%d", next.h.stops, next.h.waits, next.h.releases)
				}
				checkReleaseBytes(t, next, cfg.inputs, instrumented)
			} else if err == nil || !strings.Contains(err.Error(), tc.reason) || len(w.flights) != 1 {
				t.Fatalf("refusal or zero successor lost: %v calls=%v", err, w.m.trace)
			}
			wantReaped := 1
			if tc.unconfirmed {
				wantReaped = 0
			}
			if h.stops != tc.stops || (tc.waits >= 0 && h.waits != tc.waits) ||
				(tc.waits < 0 && (h.waits < 1 || h.waits > 2)) || h.reaped != wantReaped ||
				h.releases != 1 || controlFlight.writer.closes != 1 {
				t.Fatalf("original handle counts: got stop=%d wait=%d release=%d reaped=%d writer close=%d; want %d/%d/1",
					h.stops, h.waits, h.releases, h.reaped, controlFlight.writer.closes,
					tc.stops, tc.waits)
			}
			if tc.hasFullRelease {
				checkReleaseBytes(t, controlFlight, cfg.inputs, control)
			} else {
				switch tc.alter {
				case "short-write":
					// The original is terminated while its peer is
					// consuming EOF. The writer did close exactly once,
					// but the reader is not guaranteed to observe EOF.
					if len(controlFlight.input) != releaseLen+7 {
						t.Fatalf("short writer sent %d bytes", len(controlFlight.input))
					}
				case "backpressure":
					if len(controlFlight.input) != releaseLen {
						t.Fatal("backpressured body crossed the blocked read")
					}
				default:
					if len(controlFlight.input) != 0 || slices.Contains(w.m.trace, "encode model proof:control") {
						t.Fatal("request/proof was formed or sent without valid dedicated facts")
					}
				}
			}
			rec := w.m.events[0]
			if tc.unconfirmed != (rec.reap == "original-reap-unconfirmed") ||
				(tc.unconfirmed && (rec.cleanupErr == nil || rec.err == nil || !strings.Contains(rec.err.Error(), "read-peer"))) {
				t.Fatalf("lost confirmation/first error split: %+v", rec)
			}
			if tc.alter == "wrong-exit-pid" && (rec.startPID != 345 || rec.exit.pid != 346 ||
				!rec.exit.reaped || rec.reap != "confirmed-original-cleanup") {
				t.Fatalf("wrong exit overwritten or admitted: %+v", rec)
			}
			if tc.alter == "control-exit" && (rec.exit.code != 7 || string(rec.exit.stderr) != "first model error" ||
				string(rec.exit.stdout) != "partial output" || !rec.exit.boundedAndEOF) {
				t.Fatalf("child raw status/output lost: %+v", rec.exit)
			}
			t.Logf("in-process pipe only: first=%v originalPID=%d stop=%d wait=%d release=%d reaped=%d bytes=%d eof=%t reclaim=%s successor=%t",
				rec.err, rec.startPID, h.stops, h.waits, h.releases, h.reaped, len(controlFlight.input), controlFlight.readEOF,
				rec.reap, w.flights[instrumented] != nil)
		})
	}
}

func checkReleaseBytes(t *testing.T, f *flight, a approvedInputs, role string) {
	t.Helper()
	line, payload, found := bytes.Cut(f.input, []byte("\n"))
	if !found || !f.readEOF {
		t.Fatal("release header/actual EOF missing")
	}
	// Independently reconstruct the G12 contract, not by calling frame(),
	// writeRelease() or readReleaseHeader() on the observed bytes.
	r, err := a.forRole(role)
	if err != nil {
		t.Fatal(err)
	}
	g := modelGuard(r, f.h.id.pid)
	fields := []string{"G07-RESOURCE-READ-V2", "mode=reviewed", "role=" + role,
		"planSHA256=" + r.Plan, "inventorySHA256=" + r.Inventory, "entryReviewSHA256=" + r.Review,
		"archiveSHA256=" + r.Archive, fmt.Sprintf("archiveBytes=%d", r.bytes), "jdkTreeSHA256=" + r.JDK,
		"policySHA256=" + r.Policy, "probeClassesSHA256=" + r.Classes, "beforeLookupSHA256=" + sha(g),
		"workingDirectory=" + r.View.Directory, "launchClasspath=" + r.View.Launch[0],
		"lookupFileURL=" + r.View.Lookup[0], "queryCount=267"}
	req := []byte(strings.Join(append(fields, r.order...), "\n") + "\n")
	want := append(append(bytes.Clone(req), '\n'), g...)
	if string(line) != "G13-RELEASE-V1 "+sha(req)+" "+sha(g) || !bytes.Equal(payload, want) {
		t.Fatal("handoff changed original byte order, guard, separator or expected pins")
	}
}

func TestG14PipeRecoveryInNewAttempt(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "first-model-run")
	a, err := newAttempt(old)
	if err != nil {
		t.Fatal(err)
	}
	ctx, w, cfg := configuredWire(t, "cleanup-failed", time.Second)
	w.m.out = a
	if err := runPair(ctx, cfg); err == nil {
		t.Fatal("unconfirmed reap allowed")
	}
	finishFlight(t, w.flights[control])
	if err := a.close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(old, "control.diagnostic.json")
	before, _ := os.ReadFile(file)
	if !bytes.Contains(before, []byte("firstError")) || !bytes.Contains(before, []byte("cleanupError")) ||
		!bytes.Contains(before, []byte("original-reap-unconfirmed")) {
		t.Fatal("first refusal and unconfirmed cleanup not separately persisted")
	}
	if a, err := newAttempt(old); err == nil {
		a.close()
		t.Fatal("prior evidence directory reused")
	}
	fresh := filepath.Join(dir, "new-model-run")
	a, err = newAttempt(fresh)
	if err != nil {
		t.Fatal(err)
	}
	ctx, w, cfg = configuredWire(t, "normal", time.Second)
	w.m.out = a
	if err := runPair(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	for _, role := range roles {
		finishFlight(t, w.flights[role])
		checkReleaseBytes(t, w.flights[role], cfg.inputs, role)
	}
	if err := a.close(); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(file)
	out, err := os.ReadDir(fresh)
	if err != nil || !bytes.Equal(before, after) || len(out) != 2 ||
		out[0].Name() != "control.diagnostic.json" || out[1].Name() != "instrumented.diagnostic.json" {
		t.Fatal("old first error changed or non-diagnostic receipt created")
	}
	t.Log("fresh in-process recovery: 2 diagnostic files, original failure bytes preserved, no formal receipt")
}
