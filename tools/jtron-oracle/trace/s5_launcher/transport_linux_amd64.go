//go:build linux && amd64

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Not constructed by main. The eventual authority must authenticate the
// reviewed immutable inputs/route directories out of band in both parent
// and worker. It must not get pins, parent identity or scope from worker argv,
// environment, proof bytes, or an unreviewed configuration file.
type linuxAttachment struct {
	inputs             approvedInputs
	image              fileID // independently bound running supervisor/worker executable
	scope              func(context.Context, roleInput) (linuxScope, error)
	capabilityReview   capabilityApproval // separate out-of-band approval, not supplied inside the witness
	currentFeaturePack []byte             // an independently reviewed witness of the current parent context
}

type linuxTransport struct {
	attachment *linuxAttachment
	parent     *capabilityGate
}

var _ transport = linuxTransport{}

const workerPhase = "s5-v2-private-reviewed-worker"

// Candidate integration point only. Both the independently authenticated
// authority and the trusted v2 proof writer are outside this package.
// main calls neither this function nor attachedWorker.
func runAttachedLinux(ctx context.Context, a *linuxAttachment, deadline time.Duration, out *attempt,
	guardWriter func(roleInput, rawDenials) ([]byte, error),
) error {
	if a == nil || a.scope == nil || a.image.ino == 0 || guardWriter == nil || out == nil {
		return errors.New("BLOCKED: missing reviewed process/pipe or proof-writer attachment")
	}
	gate := &capabilityGate{approval: a.capabilityReview, packet: bytes.Clone(a.currentFeaturePack),
		readParent: func(ctx context.Context) (parentSample, error) {
			observed, err := readLinuxParent(ctx)
			if err != nil || observed.abi < minResourceLandlock {
				return observed, err
			}
			// The running parent's approved image is not a role artifact.
			// Check it here, not after the first role archive hash.
			return observed, checkSelf(ctx, a)
		}}
	return runPair(ctx, runConfig{
		inputs: a.inputs, wire: linuxTransport{attachment: a, parent: gate}, parent: gate, deadline: deadline,
		schema: observationSchema, record: out.record,
		guard: func(r roleInput, facts rawDenials) ([]byte, error) {
			if len(facts.packet) == 0 {
				return nil, errors.New("missing raw authenticated facts channel packet")
			}
			return guardWriter(r, facts)
		},
	})
}

func (a *linuxAttachment) scoped(ctx context.Context, r roleInput) (linuxScope, error) {
	var absent linuxScope
	if a == nil || a.scope == nil || a.image.ino == 0 ||
		!hexPin.MatchString(a.inputs.pins.plan) || !hexPin.MatchString(a.inputs.pins.review) ||
		!hexPin.MatchString(a.inputs.review.Runner) {
		return absent, errors.New("BLOCKED: no independently reviewed immutable worker attachment")
	}
	if err := ctx.Err(); err != nil {
		return absent, err
	}
	expected, err := a.inputs.forRole(r.Role)
	if err != nil || !reflect.DeepEqual(r, expected) {
		return absent, errors.New("worker role differs from independent review")
	}
	s, err := a.scope(ctx, r)
	if err != nil {
		return absent, err
	}
	if !reflect.DeepEqual(s.r, r) {
		return absent, errors.New("approved runtime returned a different role")
	}
	if err := requireMeasurement(a.inputs, r, s.measured); err != nil {
		return absent, err
	}
	if err := ctx.Err(); err != nil {
		return absent, err
	}
	return s, nil
}

func (t linuxTransport) requirePermit(ctx context.Context, r roleInput, permit capabilityPermit) error {
	if t.attachment == nil || t.parent == nil || t.attachment.capabilityReview != t.parent.approval {
		return capBlock(capUnreviewed, "no bound Linux parent capability approval")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now, err := monotonicNS()
	if err != nil {
		return capBlock(capUnavailable, "cannot check permit expiry: %v", err)
	}
	return permit.require(t.parent, t.attachment.inputs, r, now)
}

func (t linuxTransport) measure(ctx context.Context, r roleInput, permit capabilityPermit) (measurement, error) {
	if err := t.requirePermit(ctx, r, permit); err != nil {
		return measurement{}, err
	}
	s, err := t.attachment.scoped(ctx, r)
	if err != nil {
		return measurement{}, err
	}
	m := s.measured
	if err := t.requirePermit(ctx, r, permit); err != nil {
		return measurement{}, err
	}
	if m.uid != unix.Getuid() {
		return measurement{}, errors.New("approved worker UID differs from the measured non-root parent")
	}
	for _, d := range []string{m.reviewRoot, m.realCWD, m.realClasses} {
		fd, st, err := openInode(d)
		if err != nil {
			return measurement{}, fmt.Errorf("canonical worker directory: %w", err)
		}
		unix.Close(fd)
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return measurement{}, errors.New("worker path is not a directory")
		}
	}
	// Peer metadata only; don't open it for read, including in the parent.
	fd, st, err := openInode(m.realPeer)
	if err != nil {
		return measurement{}, fmt.Errorf("peer inode metadata: %w", err)
	}
	unix.Close(fd)
	if idOf(st) != m.peerID || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return measurement{}, errors.New("peer inode changed or aliased")
	}
	if err := t.requirePermit(ctx, r, permit); err != nil {
		return measurement{}, err
	}
	if err := measureOwn(ctx, r, m); err != nil {
		return measurement{}, err
	}
	return m, nil
}

func (t linuxTransport) recheckOwnArchive(ctx context.Context, r roleInput, m measurement, permit capabilityPermit) (string, error) {
	if err := t.requirePermit(ctx, r, permit); err != nil {
		return "", err
	}
	if err := measureOwn(ctx, r, m); err != nil {
		return "", err
	}
	return r.Archive, nil
}

func measureOwn(ctx context.Context, r roleInput, m measurement) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !canonical(m.realJar) || "file:"+m.realJar != r.View.Lookup[0] || m.selfID == m.peerID {
		return errors.New("own archive not bound")
	}
	// Hold and check metadata before the read-capable open. Only the
	// independently guaranteed immutable route/file may be reopened.
	holder, meta, err := openInode(m.realJar)
	if err != nil {
		return err
	}
	defer unix.Close(holder)
	if idOf(meta) != m.selfID || meta.Mode&unix.S_IFMT != unix.S_IFREG || meta.Size != int64(r.bytes) {
		return errors.New("own archive inode/length changed")
	}
	read, err := unix.Openat2(unix.AT_FDCWD, m.realJar, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return err
	}
	defer unix.Close(read)
	return checkPinnedLinux(ctx, read, m.selfID, int64(r.bytes), r.Archive)
}

type checkedReader struct {
	ctx context.Context
	in  sealedFD
}

func (r checkedReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.in.Read(p)
}

func checkPinnedLinux(ctx context.Context, fd int, id fileID, size int64, pin string) error {
	var before, after unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil {
		return err
	}
	if id.ino == 0 || idOf(before) != id || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Size != size {
		return errors.New("opened descriptor not the approved regular inode/length")
	}
	if err := checkExactBytes(checkedReader{ctx, sealedFD(fd)}, size, pin); err != nil {
		return err
	}
	if err := unix.Fstat(fd, &after); err != nil {
		return err
	}
	if idOf(after) != id || after.Size != size || after.Mode != before.Mode ||
		after.Mtim != before.Mtim || after.Ctim != before.Ctim {
		return errors.New("approved descriptor mutated during read")
	}
	return ctx.Err()
}

func checkSelf(ctx context.Context, a *linuxAttachment) error {
	// An intentional kernel-managed executable reference, not a caller path.
	fd, err := unix.Open("/proc/self/exe", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	return checkPinnedLinux(ctx, fd, a.image, st.Size, a.inputs.review.Runner)
}

func monotonicNS() (int64, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return -1, err
	}
	return ts.Nano(), nil
}

// Fixed amd64 struct layout for SIGCHLD from waitid(2). Like Go's internal
// SiginfoChild, the child PID and status follow the 16-byte aligned header.
// No PID obtained here becomes input to any process syscall.
type waitSiginfo struct {
	signo, errno, code, _ int32
	pid                   int32
	uid                   uint32
	status                int32
	_                     [100]byte
}

var _ [128 - unsafe.Sizeof(waitSiginfo{})]byte
var _ [unsafe.Sizeof(waitSiginfo{}) - 128]byte

type linuxProcess struct {
	mu     sync.Mutex
	fd     int
	id     started
	cached childExit
}

var _ originalHandle = (*linuxProcess)(nil)

func (p *linuxProcess) identity() started { return p.id }

func (p *linuxProcess) poll() (childExit, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if originalTerminal(p.id, p.cached) {
		return p.cached, true, nil
	}
	if p.fd < 0 {
		return childExit{}, false, errors.New("no creation-time pidfd for the original worker")
	}
	var raw unix.Siginfo
	if err := unix.Waitid(unix.P_PIDFD, p.fd, &raw, unix.WEXITED|unix.WNOHANG, nil); err != nil {
		if errors.Is(err, unix.EINTR) {
			return childExit{}, false, nil
		}
		return childExit{}, false, err
	}
	ev := *(*waitSiginfo)(unsafe.Pointer(&raw))
	if ev.pid == 0 {
		return childExit{}, false, nil
	}
	e := childExit{pid: int(ev.pid), code: -1, exitNs: -1}
	if ev.signo != int32(unix.SIGCHLD) || ev.errno != 0 || int(ev.pid) != p.id.pid {
		return e, true, errors.New("contradictory PID or waitid status on original pidfd")
	}
	switch {
	case ev.code == 1 && ev.status >= 0 && ev.status <= 255: // CLD_EXITED
		e.code = int(ev.status)
	case (ev.code == 2 || ev.code == 3) && ev.status > 0 && ev.status <= 64: // CLD_KILLED/CLD_DUMPED
		e.code = 128 + int(ev.status)
	default:
		return e, true, errors.New("waitid did not return an admissible terminal status")
	}
	e.reaped = true
	ns, err := monotonicNS()
	e.exitNs = ns
	p.cached = e // kernel-confirmed even if the clock does not support serial admission
	return e, true, err
}

func (p *linuxProcess) wait(ctx context.Context) (childExit, error) {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return childExit{}, err
		}
		if e, ready, err := p.poll(); ready || err != nil {
			return e, err
		}
		select {
		case <-ctx.Done():
			return childExit{}, ctx.Err()
		case <-tick.C:
		}
	}
}

func (p *linuxProcess) terminate() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if originalTerminal(p.id, p.cached) {
		return nil
	}
	if p.fd < 0 {
		return errors.New("no original pidfd; refusing numeric PID/group signal")
	}
	// No forks are allowed to the sealed worker; SIGKILL on the original
	// process handle covers its thread group. ESRCH is not a wait receipt.
	return unix.PidfdSendSignal(p.fd, unix.SIGKILL, nil, 0)
}

func (p *linuxProcess) release() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	fd := p.fd
	p.fd = -1
	if fd >= 0 {
		return unix.Close(fd)
	}
	return nil
}

func requiredPidfd() error {
	fd, err := unix.PidfdOpen(unix.Getpid(), 0)
	if err != nil {
		return fmt.Errorf("pidfd capability unavailable: %w", err)
	}
	defer unix.Close(fd)
	if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil {
		return fmt.Errorf("pidfd signal capability unavailable: %w", err)
	}
	var info unix.Siginfo
	// On an owned self descriptor the non-child result is expected. An
	// unsupported waitid idtype is not a permitted downgraded mode.
	if err := unix.Waitid(unix.P_PIDFD, fd, &info, unix.WEXITED|unix.WNOHANG, nil); !errors.Is(err, unix.ECHILD) {
		return fmt.Errorf("pidfd wait capability not established: %v", err)
	}
	return nil
}

func invocation(a *linuxAttachment, r roleInput) []string {
	return []string{"go-tron-s5-worker", workerPhase, r.Role, a.inputs.pins.plan, a.inputs.pins.review, a.inputs.review.Runner}
}

func (t linuxTransport) startRestricted(ctx context.Context, r roleInput, m measurement, permit capabilityPermit) (session, error) {
	if err := t.requirePermit(ctx, r, permit); err != nil {
		return nil, err
	}
	s, err := t.attachment.scoped(ctx, r)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(s.measured, m) {
		return nil, errors.New("worker attachment changed after measurement")
	}
	if err := checkSelf(ctx, t.attachment); err != nil {
		return nil, err
	}
	if err := t.requirePermit(ctx, r, permit); err != nil {
		return nil, err
	}
	var files []*os.File
	pipe := func() (*os.File, *os.File, error) {
		rd, wr, e := os.Pipe()
		if e == nil {
			files = append(files, rd, wr)
		}
		return rd, wr, e
	}
	closeFail := func(e error) (session, error) {
		for _, f := range files {
			e = errors.Join(e, f.Close())
		}
		return nil, e
	}
	in, release, err := pipe()
	if err != nil {
		return closeFail(err)
	}
	stdout, out, err := pipe()
	if err != nil {
		return closeFail(err)
	}
	stderr, logs, err := pipe()
	if err != nil {
		return closeFail(err)
	}
	facts, proof, err := pipe()
	if err != nil {
		return closeFail(err)
	}
	fds := []uintptr{in.Fd(), out.Fd(), logs.Fd(), proof.Fd()}
	fd := -1
	if err := t.requirePermit(ctx, r, permit); err != nil {
		return closeFail(err)
	}
	began, err := monotonicNS()
	if err != nil {
		return closeFail(err)
	}
	// Fixed same executable inode, argv, cwd and environment. SysProcAttr
	// requests the pidfd atomically at fork. On exec failure ForkExec reaps
	// its own failed child; success transfers that original handle to us.
	pid, err := syscall.ForkExec("/proc/self/exe", invocation(t.attachment, r), &syscall.ProcAttr{
		Dir:   r.View.Directory,
		Env:   []string{"LANG=C", "LC_ALL=C", "TZ=UTC", "GOMAXPROCS=1", "GOMEMLIMIT=384MiB"},
		Files: fds,
		Sys:   &syscall.SysProcAttr{PidFD: &fd, Pdeathsig: unix.SIGKILL},
	})
	if err != nil {
		return closeFail(err)
	}
	h := &linuxProcess{fd: fd, id: started{pid, began}}
	closeChild := errors.Join(in.Close(), out.Close(), logs.Close(), proof.Close())
	p, attachErr := attachPipes(h, r, m, parentPipes{facts, stdout, stderr, release})
	if fd < 0 {
		attachErr = errors.Join(attachErr, errors.New("fork returned no pidfd; original reap may be unconfirmed"))
	}
	// Always transfer the handle on partial startup; runOne cleans it up.
	return p, errors.Join(closeChild, attachErr, ctx.Err())
}

// Future authenticated dispatch, not called by main. expectedParent comes
// from the audited attachment, not the invocation or a child report. Failure
// is terminal to the worker. No generic exec path is exposed.
func attachedWorker(ctx context.Context, a *linuxAttachment, r roleInput, argv []string, expectedParent int) error {
	if a == nil || expectedParent <= 1 || unix.Getppid() != expectedParent ||
		!slices.Equal(invocation(a, r), argv) {
		return errors.New("BLOCKED: no authenticated fixed-worker invocation")
	}
	// Early worker-side floor, followed by the actual restriction syscalls
	// and errno checks in guardedWorker. A parent permit never authorizes an
	// alternate worker policy or substitutes for those checks.
	if _, err := sandboxABI(); err != nil {
		return err
	}
	s, err := a.scoped(ctx, r)
	if err != nil {
		return err
	}
	if err := checkSelf(ctx, a); err != nil {
		return err
	}
	// A parent process assertion never supplies a signal/wait target. Check
	// that the independently authenticated parent is on the reviewed image.
	var parentImage unix.Stat_t
	if err := unix.Stat("/proc/"+strconv.Itoa(expectedParent)+"/exe", &parentImage); err != nil ||
		idOf(parentImage) != a.image || unix.Getppid() != expectedParent {
		return errors.New("authenticated parent image or process changed")
	}
	return guardedWorker(s, os.NewFile(3, "s5-private-facts"))
}
