//go:build linux && amd64

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The adapter must independently measure these inodes/hashes and guarantee
// immutability, including across other processes. This code never widens a
// leaf grant to a containing directory. Directory grants only permit listing.
type leafGrant struct {
	name      string
	id        fileID
	size      int64
	digest    string
	directory bool
	execute   bool
}

type linuxScope struct {
	r           roleInput
	measured    measurement
	java        string
	interpreter string
	grants      []leafGrant
}

const fsHandled = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
	unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR |
	unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
	unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
	unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_SYM | unix.LANDLOCK_ACCESS_FS_REFER |
	unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV

func openInode(name string) (int, unix.Stat_t, error) {
	var st unix.Stat_t
	if !canonical(name) {
		return -1, st, errors.New("noncanonical Linux scope path")
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, name, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return -1, st, err
	}
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return -1, st, err
	}
	return fd, st, nil
}

func idOf(st unix.Stat_t) fileID { return fileID{st.Dev, st.Ino} }

func sandboxABI() (int, error) {
	a, err := linuxLandlockABI()
	if err != nil {
		return 0, err
	}
	if a < minResourceLandlock {
		return 0, fmt.Errorf("worker Landlock ABI %d < %d required for this policy", a, minResourceLandlock)
	}
	return a, nil
}

func newRuleset() (int, error) {
	attr := unix.LandlockRulesetAttr{Access_fs: fsHandled}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr.Access_fs), 0)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

func addRule(rules, fd int, rights uint64) error {
	rule := unix.LandlockPathBeneathAttr{Allowed_access: rights, Parent_fd: int32(fd)}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(rules), unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func addScope(rules int, s linuxScope) (javaFD int, err error) {
	javaFD = -1
	defer func() {
		if err != nil && javaFD >= 0 {
			unix.Close(javaFD)
		}
	}()
	if len(s.grants) == 0 || len(s.grants) > 4096 ||
		s.java == s.interpreter || !strings.HasSuffix(s.java, "/bin/java") {
		return -1, errors.New("missing reviewed file/launcher scope")
	}
	// O_PATH/fstat only, no byte read on any denied path. ENOENT for a
	// static route is not proof of denial; the existing secondary canary is
	// mandatory and actually opened under the locked policy later.
	denied := map[string]bool{}
	inodes := map[fileID]bool{}
	always := []string{s.measured.realPeer, s.measured.offPath, s.measured.secondTest, s.measured.writeTest}
	for i, name := range append(slices.Clone(always), s.r.secondary...) {
		if denied[name] {
			return -1, errors.New("duplicate denied route/canary")
		}
		denied[name] = true
		fd, st, e := openInode(name)
		if i >= len(always) && errors.Is(e, unix.ENOENT) {
			continue
		}
		if e != nil {
			return -1, fmt.Errorf("denied path metadata slot %d: %w", i+1, e)
		}
		unix.Close(fd)
		if st.Mode&unix.S_IFMT != unix.S_IFREG || inodes[idOf(st)] ||
			(i == 0 && idOf(st) != s.measured.peerID) {
			return -1, fmt.Errorf("denied path slot %d is absent, changed or aliased", i+1)
		}
		inodes[idOf(st)] = true
	}
	seen := map[string]bool{}
	seenIDs := map[fileID]bool{}
	elf := false
	for _, g := range s.grants {
		if denied[g.name] || seen[g.name] || g.execute != (g.name == s.java || g.name == s.interpreter) {
			return javaFD, errors.New("scope grants denied/duplicate path or another executable")
		}
		fd, st, e := openInode(g.name)
		if e != nil {
			return javaFD, fmt.Errorf("open measured scope inode: %w", e)
		}
		id := idOf(st)
		kind := st.Mode & unix.S_IFMT
		safeDevice := kind == unix.S_IFCHR && (g.name == "/dev/urandom" || g.name == "/dev/random")
		valid := id == g.id && id.ino != 0 && !inodes[id] && !seenIDs[id] &&
			((g.directory && !g.execute && kind == unix.S_IFDIR) ||
				(!g.directory && (kind == unix.S_IFREG || (!g.execute && safeDevice))))
		if g.name == s.measured.realJar {
			valid = valid && !g.directory && !g.execute && kind == unix.S_IFREG &&
				st.Size == int64(s.r.bytes) && id == s.measured.selfID && g.digest == s.r.Archive
		}
		if kind == unix.S_IFREG {
			valid = valid && st.Size == g.size && g.size >= 0 && g.size <= maxPinnedFile &&
				hexPin.MatchString(g.digest)
		} else {
			valid = valid && g.size == 0 && g.digest == ""
		}
		if !valid {
			unix.Close(fd)
			return javaFD, errors.New("scope inode changed, has wrong type, or aliases another input")
		}
		rights := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE)
		if g.directory {
			rights = unix.LANDLOCK_ACCESS_FS_READ_DIR
		}
		if g.execute {
			rights |= unix.LANDLOCK_ACCESS_FS_EXECUTE
		}
		if e := addRule(rules, fd, rights); e != nil {
			unix.Close(fd)
			return javaFD, e
		}
		seen[g.name] = true
		seenIDs[id] = true
		switch g.name {
		case s.java:
			javaFD = fd // exact executable inode, not another name resolved at exec
		case s.interpreter:
			elf = true
			unix.Close(fd)
		default:
			unix.Close(fd)
		}
	}
	if javaFD < 0 || !elf || !seen[s.measured.realJar] || !seen[s.measured.realClasses] {
		return javaFD, errors.New("incomplete exact-file scope")
	}
	return javaFD, nil
}

func sameNonRoot(s linuxScope) error {
	r, e, saved := unix.Getresuid()
	rg, eg, sg := unix.Getresgid()
	if r <= 0 || r != s.measured.uid || r != e || r != saved || rg <= 0 || rg != eg || rg != sg {
		return errors.New("requires matching non-root real/effective/saved uid and gid")
	}
	h := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var capabilities [2]unix.CapUserData
	if err := unix.Capget(&h, &capabilities[0]); err != nil || capabilities != [2]unix.CapUserData{} {
		return errors.New("capabilities present or unverified")
	}
	for fd := 0; fd <= 2; fd++ {
		var st unix.Stat_t
		mode, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil || unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO ||
			(fd == 0 && mode&unix.O_ACCMODE != unix.O_RDONLY) ||
			(fd != 0 && mode&unix.O_ACCMODE != unix.O_WRONLY) {
			return errors.New("worker stdio must be the parent's unidirectional pipes")
		}
	}
	return nil
}

func sealWorker(s linuxScope) (rawDenials, int, error) {
	var facts rawDenials
	if err := sameNonRoot(s); err != nil {
		return facts, -1, err
	}
	for _, env := range []string{"CLASSPATH", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS",
		"LD_PRELOAD", "LD_AUDIT", "LD_LIBRARY_PATH"} {
		if _, present := os.LookupEnv(env); present {
			return facts, -1, fmt.Errorf("worker launcher override: %s", env)
		}
	}
	abi, err := sandboxABI()
	if err != nil {
		return facts, -1, err
	}
	rules, err := newRuleset()
	if err != nil {
		return facts, -1, err
	}
	defer unix.Close(rules)
	fd, err := addScope(rules, s)
	if err != nil {
		return facts, -1, err
	}
	ok := false
	defer func() {
		if !ok {
			unix.Close(fd)
		}
	}()
	// Do not scope only one Go thread; a kernel without TSYNC is a blocker.
	// Both Landlock and seccomp must survive exec in the very same PID.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return facts, -1, err
	}
	_, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rules), unix.LANDLOCK_RESTRICT_SELF_TSYNC, 0)
	if errno != 0 {
		return facts, -1, fmt.Errorf("Landlock TSYNC unavailable or refused: %w", errno)
	}
	if err := unix.CloseRange(3, uint(^uint32(0)), unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return facts, -1, fmt.Errorf("descriptor exec quarantine: %w", err)
	}
	if err := setSeccomp(fd); err != nil {
		return facts, -1, err
	}
	mode, err := unix.PrctlRetInt(unix.PR_GET_SECCOMP, 0, 0, 0, 0)
	if err != nil {
		return facts, -1, err
	}
	nnp, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil {
		return facts, -1, err
	}
	facts = rawDenials{Role: s.r.Role, UID: unix.Getuid(), PID: unix.Getpid(),
		LandlockABI: abi, SeccompMode: mode, NoNewPrivs: nnp}
	// Metadata visible is diagnostic only. Never read from an unexpected
	// successful open; close the fd and fail in checkDenials instead.
	var st unix.Stat_t
	facts.PeerMetadata = unix.Lstat(s.measured.realPeer, &st) == nil
	for _, operation := range denialPlan(s.measured) {
		raw := denialSyscall(operation)
		facts.Facts = append(facts.Facts, syscallFact{operation.op, operation.path, raw})
		want := int(unix.EACCES)
		if operation.path == "" {
			want = int(unix.EPERM)
		}
		if raw != want {
			return facts, -1, fmt.Errorf("%s: kernel denial not established (errno=%d)", operation.op, raw)
		}
	}
	var tp unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &tp); err != nil {
		return facts, -1, err
	}
	facts.MonotonicNS = tp.Nano()
	ok = true
	return facts, fd, nil
}

func denialSyscall(op probeOp) int {
	var fd int
	var err error
	switch op.op {
	case opInet4, opInet6, opUnix:
		domain := map[string]int{opInet4: unix.AF_INET, opInet6: unix.AF_INET6, opUnix: unix.AF_UNIX}
		fd, err = unix.Socket(domain[op.op], unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	default:
		flags := unix.O_RDONLY
		if op.op == opWrite {
			flags = unix.O_WRONLY // never create, truncate or write the canary
		}
		fd, err = unix.Open(op.path, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	}
	if err == nil {
		unix.Close(fd)
		return 0
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return int(errno)
	}
	return -1
}

type sealedFD int

func (fd sealedFD) Read(p []byte) (int, error) {
	for {
		n, err := unix.Read(int(fd), p)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}

func measureSealedFiles(s linuxScope) error {
	var sum int64
	for i, g := range s.grants {
		if g.directory || g.digest == "" {
			continue // only separately scoped directories and the two random devices
		}
		sum += g.size
		if sum > 1<<30 {
			return errors.New("pinned runtime digest total exceeds budget")
		}
		fd, err := unix.Openat2(unix.AT_FDCWD, g.name, &unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK,
			Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		})
		if err != nil {
			return fmt.Errorf("sealed digest grant %d: %w", i+1, err)
		}
		var before, after unix.Stat_t
		err = unix.Fstat(fd, &before)
		if err == nil && (before.Mode&unix.S_IFMT != unix.S_IFREG || idOf(before) != g.id || before.Size != g.size) {
			err = errors.New("grant descriptor identity or size has changed")
		}
		if err == nil {
			err = checkExactBytes(sealedFD(fd), g.size, g.digest)
		}
		if err == nil {
			err = unix.Fstat(fd, &after)
		}
		if err == nil && (idOf(after) != g.id || after.Mode != before.Mode || after.Size != before.Size ||
			after.Mtim != before.Mtim || after.Ctim != before.Ctim) {
			err = errors.New("grant descriptor changed during measurement")
		}
		if err = errors.Join(err, unix.Close(fd)); err != nil {
			return fmt.Errorf("sealed digest grant %d: %w", i+1, err)
		}
	}
	return nil
}

// Linux review target: the caller must be the authenticated private-pipe
// adapter after independent measurement. Once restricted, failure is terminal
// to the worker; never return to a general-purpose dispatcher.
func guardedWorker(s linuxScope, proof *os.File) error {
	runtime.LockOSThread()
	if proof == nil {
		return errors.New("missing dedicated proof descriptor")
	}
	defer func() {
		if proof != nil {
			proof.Close()
		}
	}()
	if err := checkProofPipe(proof); err != nil {
		return err
	}
	if s.measured.realCWD != s.r.View.Directory || len(s.r.View.Launch) != 1 ||
		path.Base(s.r.View.Directory) != s.r.Role {
		return errors.New("worker role directory/classpath mismatch")
	}
	if err := goToRoleCWD(s.r.View.Directory); err != nil {
		return err
	}
	facts, fd, err := sealWorker(s)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// Never hash peer/unknown bytes. Confirm the now-sealed read descriptors
	// against independent pins before the worker even emits its proof line.
	if err := measureSealedFiles(s); err != nil {
		return err
	}
	raw, err := json.Marshal(facts)
	if err != nil || len(raw)+1 > maxGuard {
		return errors.New("kernel fact packet exceeds bound")
	}
	packet := append(raw, '\n')
	n, err := proof.Write(packet)
	if err != nil {
		return err
	}
	if n != len(packet) {
		return io.ErrShortWrite
	}
	// The parent will not release any request bytes until it observes EOF.
	// Neither Java nor its stdout/stderr ever own this pipe.
	if err := proof.Close(); err != nil {
		return err
	}
	proof = nil
	// Read just the two pins, without buffered read-ahead. The stdin bytes
	// after this fixed-size header belong to G12 after same-PID exec.
	reqSHA, guardSHA, err := readReleaseHeader(os.Stdin)
	if err != nil {
		return err
	}
	return execPinnedJava(fd, s, reqSHA, guardSHA)
}

func checkProofPipe(proof *os.File) error {
	fd := proof.Fd()
	if fd != 3 {
		return errors.New("proof descriptor is not dedicated fd 3")
	}
	var fact unix.Stat_t
	mode, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err != nil || unix.Fstat(int(fd), &fact) != nil || fact.Mode&unix.S_IFMT != unix.S_IFIFO ||
		mode&unix.O_ACCMODE != unix.O_WRONLY {
		return errors.New("facts descriptor must be the private output pipe")
	}
	for i := 0; i < 3; i++ {
		var stdio unix.Stat_t
		if unix.Fstat(i, &stdio) != nil || idOf(stdio) == idOf(fact) {
			return errors.New("proof pipe aliases or cannot be separated from stdio")
		}
	}
	return nil
}

func goToRoleCWD(want string) error {
	dir, st, err := openInode(want)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("role cwd is not a canonical directory")
	}
	if err := unix.Fchdir(dir); err != nil {
		return err
	}
	got, err := unix.Getwd()
	if err != nil || got != want {
		return errors.New("actual cwd does not match role")
	}
	return nil
}

func execPinnedJava(fd int, s linuxScope, request, guard string) error {
	argv := []string{s.java, "-Xms16m", "-Xmx128m", "-XX:ActiveProcessorCount=1", "-XX:+UseSerialGC",
		"-XX:-UsePerfData", "-Duser.home=" + s.r.View.Directory, "-Djava.io.tmpdir=" + s.r.View.Directory,
		"-cp", s.r.View.Launch[0], "S5ResourceReader", "reviewed", s.r.Role, request, guard}
	env := []string{"LC_ALL=C", "LANG=C", "TZ=UTC"}
	a, err := syscall.SlicePtrFromStrings(argv)
	if err != nil {
		return err
	}
	e, err := syscall.SlicePtrFromStrings(env)
	if err != nil {
		return err
	}
	empty := [1]byte{}
	_, _, errno := unix.RawSyscall6(unix.SYS_EXECVEAT, uintptr(fd), uintptr(unsafe.Pointer(&empty[0])),
		uintptr(unsafe.Pointer(&a[0])), uintptr(unsafe.Pointer(&e[0])), unix.AT_EMPTY_PATH, 0)
	runtime.KeepAlive(a)
	runtime.KeepAlive(e)
	runtime.KeepAlive(empty)
	if errno == 0 {
		return io.ErrUnexpectedEOF // a successful exec cannot return
	}
	return fmt.Errorf("same-PID exec of pinned Java: %w", errno)
}
