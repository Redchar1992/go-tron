# G13/G14: dedicated S5 v2 launch-chain candidate

**No executable live lane is enabled.** The command has no JVM or general
command option and returns 3 / BLOCKED. G14 connects the candidate
parent/session/worker source; the authenticated target runtime attachment
and activation are still absent. Cross-compilation does not establish
isolation or startup on the target host. Do not deploy it or call the worker
on an original JAR. The unchanged [G07 v2 gate](../TARGET_BUILD.md#verify-the-isolated-linuxjdk-8-resource-receipts-g07)
still applies. No formal review, guard or launch receipt is produced here.

## Implemented pieces

| Source | Implementation and trust boundary |
|---|---|
| `contract.go` | Checks externally acquired plan and entry-review SHA-256, the fixed S5 plan/inventory/JDK, distinct path spelling, frozen query order and metadata review bindings. Each original manifest has no Class-Path; each of the 13 index occurrences must have the narrow known relative-basename form. Preserves raw metadata through its v2 digest. Path spelling alone is not an inode check. |
| `runner.go` | Two-role supervisor state machine. The trusted parent supplies actual path/inode, original bytes, code/runtime and policy measurements. Requires a fresh child ID and monotonic interval, validated and reaped control **transport only** (no pair verdict), and use of its private control channel. Checks raw errno in the expected operation/path order, same PID/role/UID as observed by the parent, and installed restrictions before making any request. Validates bounded complete output, exact observation binds, query/URL order and unchanged role archive before advancing. |
| `wire.go` | Prefixes the two SHA-256 pins to the G12 input on the same pipe. The worker consumes exactly the header, without buffering over G12's stdin; then the fixed exec uses the still unread G12 frame. No rewriting of guard bytes. A short header, short write, changed proof or truncated worker facts refuses. The v2 launch and guard declarations are field projections only, not a receipt publisher. |
| `session.go`, `transport_linux_amd64.go` | G14 private pipe session, fixed self-image launch, creation-time pidfd, monotonic start/end, bounded observation drains, release EOF and original-handle wait/termination. The reviewed worker authority is supplied out of band; `main` does not call the candidate attachment. |
| `worker_linux_amd64.go`, `filter*.go` | Source candidate for the same-PID restricted worker. Non-root equal real/effective/saved IDs, no capabilities, role cwd and three pipe descriptors; canonical O_PATH inodes, no symlink component or alias to a denied path; Landlock exact-file read/exec and separate directory-listing grants, no write grants. Requires Landlock ABI ≥5 **and working TSYNC**, sets no_new_privs, quarantines inherited non-stdio descriptors for exec, and installs amd64 default-deny TSYNC seccomp. Rejects unsupported kernel features instead of weakening the policy. |
| `digest.go`, `attempt.go` | Reads pinned bytes under a bounded budget (size plus one byte catches trailing data). The Linux worker verifies sealed file digests/identities before emitting facts. Diagnostic storage requires a fresh private directory, preserves first error and any actual raw exit/available pipe bytes, and uses exclusive no-overwrite files. Diagnostics are not v2 receipts. |

The Linux candidate probes creation of IPv4/IPv6/Unix sockets and makes
bare opens of existing peer/off-path/secondary-canary files and a write
canary. Socket `EPERM` and file `EACCES` are required. It never reads
bytes from an unexpected successful forbidden open or writes the canary.
`ENOENT`, a successful peer `stat` or a child boolean cannot replace an
actual denial. Secondary names from all pinned JarIndex occurrences must
not alias granted inodes. A canary denial is evidence of the policy shape,
not a claim about which metadata the target JDK consulted.

On the candidate worker path after these checks, the argv is fixed to
`S5ResourceReader reviewed ROLE REQ_SHA GUARD_SHA` and the already
reviewed reader-only classpath, with a freshly constructed JVM environment.
The exec uses the pinned Java descriptor in the same PID. The syscall
filter restricts process creation to same-group threads (with clone3
fallback), and ordinary execve, socket, io_uring, ptrace and mount are not
allowlisted. Its execveat checks are **not** a general single-use exec
capability; pathname/executable enforcement relies on the exact Landlock
grants and trusted worker/reader. G12's pre-stream URL checks remain
important but cannot contain routing work done inside the JVM.

## G14 phase boundary and ownership

The Linux adapter creates four anonymous unidirectional pipes. Worker
descriptors 0, 1 and 2 are release stdin, observation stdout and stderr.
Only worker fd **3** emits before-lookup facts. It is checked not to alias
stdio; the worker writes one bounded line and **closes fd 3 before reading
the release header**. The parent requires that exact line and EOF before
checking the role, PID, clock and errno facts. A line mixed with log bytes,
an open fact descriptor after the line, or facts sent to stdout are not a
valid proof. The parent preserves the raw fact bytes separately; the future
trusted writer (not Java) supplies exact guard bytes. The release writer
checks the fixed role frame and closes stdin after the header and the
unchanged G12 payload. Stdout/stderr have independent limits and EOF
checks. A cancellation racing with release EOF may occur after the worker
received the full frame; it is still an aborted run with no successor.

The parent can launch only its independently pinned current self-image in
the fixed worker role/cwd/environment. A successful fork transfers its
creation-time pidfd and pipe ownership even when the attachment subsequently
fails. The Linux candidate polls/reaps with `waitid(P_PIDFD, ...)` and stops
through `pidfd_send_signal` on **that descriptor**, never the PID in a fact
or returned exit event. There is no numeric-PID/process-group fallback.
This is one worker process and its threads, not a general descendants
collector. The pre-exec bootstrap must remain trusted and the sealed worker
must retain its no-process-fork restriction.

Terminal confirmation requires the original identity and a coherent status;
monotonic timestamps are also needed for admission to the next role.
EOF/overrun, cancellation or a contradictory wait may still leave an owned
handle to reap. A previously confirmed original requires no second stop.
The diagnostics separately retain the first failure, reported wait PID/code,
original-owning PID and cleanup confirmation or failure. If cleanup cannot
confirm a wait, the result remains **original-reap-unconfirmed**; an absent
PID, a signal return, or pipe EOF alone is not proof. A control result is
only eligible to advance after confirmed exit, complete bounded output and
the archive recheck.

## What is intentionally still missing

1. A reviewed target attachment: independently obtain the actual OS/ELF/JDK
   read-set and feature evidence, bind the reviewer-approved runner, policy,
   G12 source and class bytes, and verify file **and route-directory**
   immutability across other processes. Digest comparisons and inode
   allowlists do not prevent in-place writes or new hard-link aliases by
   another actor. Do not infer this from the VPS's OS version, a single
   file mode, failure to stat, or this compilation. This is not a requirement
   to change the host root filesystem or its permissions.
2. Independently authenticate the actual target runtime attachment in both
   the parent and worker (including the expected parent, independent review
   pins, scoped measurement provider and trusted v2 proof writer). Review
   `runAttachedLinux` and `attachedWorker` against that attachment. Neither
   is an active dispatch path. In-process tests exercise real session
   logic with fake handles, not real pidfd semantics or an operating-system
   process surviving or exiting. A blocked native fork/exec before handle
   acquisition is not a tested cleanup case; an externally bounded,
   reviewed startup environment is still required.
3. Only after independent review and explicit authorization, rehearse the
   complete attached chain using inert fixtures on the actual host, including
   kernel feature availability, JVM syscall/runtime needs, actual denial
   errno, descriptor inheritance, and interrupted process cleanup. Do not
   silently fall back if Landlock/TSYNC or the read set does not work. The
   fixed pair is not the first live test.

## Local reproducibility

From the repository root, no network or JVM/VM/OS-policy execution is needed.
Use a new private output directory and preserve original exits. Optional
`G13_STATIC_PLAN` refers only to the pinned existing **JSON**, never the
role archives.

```sh
umask 077
export GOMAXPROCS=1 GOMEMLIMIT=384MiB GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOENV=off GOFLAGS=
export G13_STATIC_PLAN="$PWD/.cache/g07-s5-resource-v2.6X3JbmOE/static-inputs.json"
PKG=./tools/jtron-oracle/trace/s5_launcher
timeout -k 4 85 go test -mod=readonly -p=1 -parallel=1 -count=1 -timeout=25s -v "$PKG"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 timeout -k 4 100 go build \
  -mod=readonly -p=1 -trimpath -ldflags='-s -w' -o "$OUT/g14-blocked-linux-amd64" "$PKG"
# Inspect the artifact's format/hash only. Do not execute the Linux build.
```

Tests use in-memory model observations with an intentionally **different**
schema, opaque non-receipt proof bytes, and one tiny owned inert test file.
Nothing produces an admissible entry review, guard log, launch, G12 observation
or verdict. S5 stays REVIEW_REQUIRED, G07 stays 0/267 for both originals, and
`runtimeVerified=false`. No G0.5/G1 authorization follows from this work.
