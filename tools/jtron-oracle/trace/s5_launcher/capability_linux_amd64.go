//go:build linux && amd64

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
)

var bootUUID = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func linuxLandlockABI() (int, error) {
	a, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0, errno
	}
	if a == 0 || a > 1<<31-1 {
		return 0, errors.New("kernel did not return a valid Landlock ABI")
	}
	return int(a), nil
}

// Only passive local parent/runtime measurements. No role or archive is
// passed here, no restriction is applied to the parent, and no helper/child
// is spawned. In particular a high ABI never declares TSYNC worked.
func readLinuxParent(ctx context.Context) (parentSample, error) {
	if err := ctx.Err(); err != nil {
		return parentSample{}, err
	}
	abi, err := linuxLandlockABI()
	if err != nil {
		return parentSample{}, fmt.Errorf("direct parent Landlock ABI query: %w", err)
	}
	epoch, err := linuxParentEpoch()
	if err != nil {
		return parentSample{}, fmt.Errorf("direct parent ABI %d; current epoch could not be verified: %w", abi, err)
	}
	if abi >= minResourceLandlock {
		// Check nonmutating prerequisites of the actual fd/process path
		// before hashing any role bytes. requiredPidfd uses signal 0 only.
		fd, err := unix.Openat2(unix.AT_FDCWD, "/", &unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_CLOEXEC | unix.O_DIRECTORY,
			Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		})
		if err != nil {
			return parentSample{}, fmt.Errorf("parent openat2 capability on non-role root: %w", err)
		}
		if err := unix.Close(fd); err != nil {
			return parentSample{}, err
		}
		if err := requiredPidfd(); err != nil {
			return parentSample{}, err
		}
	}
	now, err := monotonicNS()
	if err != nil {
		return parentSample{}, err
	}
	return parentSample{epoch: epoch, abi: abi, now: now}, ctx.Err()
}

// Bind the feature witness to the actual observed parent process, boot and
// namespace context. This is not a fingerprint of installed LSM/seccomp
// rules or an attestation of procfs trust; the reviewed host attachment still
// owns those invariants. No boot ID or namespace path is emitted.
func linuxParentEpoch() (string, error) {
	fd, err := unix.Open("/proc/sys/kernel/random/boot_id", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", fmt.Errorf("parent boot epoch unavailable: %w", err)
	}
	defer unix.Close(fd)
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil || fs.Type != unix.PROC_SUPER_MAGIC {
		return "", errors.New("parent epoch requires the kernel procfs view")
	}
	raw, err := io.ReadAll(io.LimitReader(sealedFD(fd), 65))
	boot := strings.TrimSpace(string(raw))
	if err != nil || len(raw) > 64 || !bootUUID.MatchString(boot) {
		return "", errors.New("parent boot epoch unreadable or malformed")
	}
	ruid, euid, suid := unix.Getresuid()
	rgid, egid, sgid := unix.Getresgid()
	if ruid <= 0 || ruid != euid || suid != ruid || rgid <= 0 || egid != rgid || sgid != rgid {
		return "", errors.New("parent must have non-root matching real/effective/saved user and group IDs")
	}
	h := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&h, &caps[0]); err != nil || caps != [2]unix.CapUserData{} {
		return "", errors.New("parent capabilities present or unverified")
	}
	mode, err := unix.PrctlRetInt(unix.PR_GET_SECCOMP, 0, 0, 0, 0)
	if err != nil {
		return "", err
	}
	nnp, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil {
		return "", err
	}
	names := [...]string{"mnt", "user", "pid", "net"}
	var scope [len(names)][2]uint64
	for i, name := range names {
		// These fixed procfs magic links are only used for namespace metadata.
		var st unix.Stat_t
		if err := unix.Stat("/proc/self/ns/"+name, &st); err != nil || st.Ino == 0 {
			return "", fmt.Errorf("parent %s namespace identity not established", name)
		}
		scope[i] = [2]uint64{st.Dev, st.Ino}
	}
	data, _ := json.Marshal(struct {
		Kind                     string
		Boot                     string
		PID, UID, GID, Mode, NNP int
		Namespaces               [len(names)][2]uint64
	}{"g15-parent-runtime-epoch", boot, unix.Getpid(), ruid, rgid, mode, nnp, scope})
	return sha(data), nil
}
