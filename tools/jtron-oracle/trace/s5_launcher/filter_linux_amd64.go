//go:build linux && amd64

package main

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

func setSeccomp(javaFD int) error {
	s := specialCalls{
		execAt: unix.SYS_EXECVEAT, clone: unix.SYS_CLONE, clone3: unix.SYS_CLONE3,
		prctl: unix.SYS_PRCTL, tgkill: unix.SYS_TGKILL, prlimit: unix.SYS_PRLIMIT64,
		cloneFlags: unix.CLONE_VM | unix.CLONE_FS | unix.CLONE_FILES | unix.CLONE_SIGHAND |
			unix.CLONE_THREAD | unix.CLONE_SYSVSEM | unix.CLONE_SETTLS | unix.CLONE_PARENT_SETTID |
			unix.CLONE_CHILD_CLEARTID | unix.CLONE_CHILD_SETTID,
		cloneRequired: unix.CLONE_VM | unix.CLONE_THREAD | unix.CLONE_SIGHAND,
		emptyPath:     unix.AT_EMPTY_PATH,
		prctlAllowed:  []uint32{unix.PR_GET_SECCOMP, unix.PR_GET_NO_NEW_PRIVS, unix.PR_GET_NAME, unix.PR_SET_NAME},
	}
	// Candidate minimal JVM/runtime syscalls, not a compatibility assertion.
	// No networking/IPC, execve, fork, io_uring, mount, ptrace or file handle
	// opens. Read/open go through the leaf-only filesystem policy. Existing
	// stdio is pipes, all other pre-opened descriptors are CLOEXEC.
	normal := []uint32{
		unix.SYS_READ, unix.SYS_WRITE, unix.SYS_READV, unix.SYS_WRITEV, unix.SYS_PREAD64,
		unix.SYS_OPEN, unix.SYS_OPENAT, unix.SYS_OPENAT2, unix.SYS_CLOSE, unix.SYS_LSEEK,
		unix.SYS_FSTAT, unix.SYS_STAT, unix.SYS_LSTAT, unix.SYS_NEWFSTATAT, unix.SYS_STATX,
		unix.SYS_GETDENTS64, unix.SYS_READLINK, unix.SYS_READLINKAT, unix.SYS_GETCWD,
		unix.SYS_ACCESS, unix.SYS_FACCESSAT, unix.SYS_FACCESSAT2, unix.SYS_FCNTL,
		unix.SYS_BRK, unix.SYS_MMAP, unix.SYS_MPROTECT, unix.SYS_MUNMAP, unix.SYS_MREMAP, unix.SYS_MADVISE,
		unix.SYS_FUTEX, unix.SYS_SET_TID_ADDRESS, unix.SYS_SET_ROBUST_LIST, unix.SYS_RSEQ, unix.SYS_MEMBARRIER,
		unix.SYS_ARCH_PRCTL, unix.SYS_RT_SIGACTION, unix.SYS_RT_SIGPROCMASK, unix.SYS_RT_SIGRETURN, unix.SYS_SIGALTSTACK,
		unix.SYS_CLOCK_GETTIME, unix.SYS_GETTIMEOFDAY, unix.SYS_NANOSLEEP, unix.SYS_CLOCK_NANOSLEEP,
		unix.SYS_GETPID, unix.SYS_GETPPID, unix.SYS_GETTID, unix.SYS_GETUID, unix.SYS_GETEUID,
		unix.SYS_GETGID, unix.SYS_GETEGID, unix.SYS_GETRESUID, unix.SYS_GETRESGID, unix.SYS_GETGROUPS,
		unix.SYS_SCHED_GETAFFINITY, unix.SYS_SCHED_YIELD, unix.SYS_GETCPU, unix.SYS_UNAME, unix.SYS_SYSINFO,
		unix.SYS_GETRANDOM, unix.SYS_GETRLIMIT, unix.SYS_POLL, unix.SYS_PPOLL, unix.SYS_EXIT, unix.SYS_EXIT_GROUP,
	}
	code := filter(s, normal, uint32(javaFD), uint32(unix.Getpid()))
	program := make([]unix.SockFilter, len(code))
	for i, v := range code {
		program[i] = unix.SockFilter{Code: v.code, Jt: v.jt, Jf: v.jf, K: v.k}
	}
	spec := unix.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	tid, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER,
		unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&spec)))
	runtime.KeepAlive(program)
	if errno != 0 || tid != 0 {
		return fmt.Errorf("seccomp synchronization not established: thread=%d errno=%v", tid, errno)
	}
	return nil
}
