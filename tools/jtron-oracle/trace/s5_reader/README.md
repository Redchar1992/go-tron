# S5 v2 resource reader

`S5ResourceReader.java` is the resource-only child for the
[G07 v2 receipt contract](../TARGET_BUILD.md#verify-the-isolated-linuxjdk-8-resource-receipts-g07).
It is independent of G03 `ResourceProbe.java`. It never starts a JAR,
defines a target class, loads a provider or emits an approval, guard, launch,
pair verdict or node-behavior result.

## Contract for a future reviewed runner

The runner must validate the frozen plan, inventory and independently pinned
entry review, verify the original archive and metadata routing, verify the JDK
and reader build, enforce the non-root/network/write/off-path/peer-content
restrictions, and bind the honest **before-lookup** receipt to the child
process. Only then may it supply the reviewed input below. This reader checks
the handoff bytes; it does **not** decide that the policy was enforced, parse
the guard's claims as authority, or establish trust in a caller-supplied
digest. Do not invoke the reviewed lane without that independent runner.

The process contract is `S5ResourceReader reviewed ROLE REQUEST_SHA256 GUARD_SHA256`.
The launch classpath contains only the independently reviewed reader classes.
The cwd is the actual `runRoot/ROLE`; the launch directory is actually
`runRoot/probe/classes`. The expected request digest and guard digest come
from the trusted runner, never from the child observation or archive. The
runner controls Java options, the JDK/OS runtime, and filesystem aliases or
mutations that checks in Java alone cannot exclude.

Stdin is the following ASCII request, one LF per line, then **one additional
LF**, then the unchanged bytes of the independently pinned `guard.json` up
to EOF. The request digest covers the lines through the last query's LF
(not the extra separator or the guard); the guard digest covers the guard
bytes exactly. No new plan or alternative inventory is created by the reader:
the trusted runner projects these ordered values from existing v2 inputs.

```text
G07-RESOURCE-READ-V2
mode=reviewed
role=<control or instrumented>
planSHA256=<frozen v2 plan pin>
inventorySHA256=<plan.inventorySHA256>
entryReviewSHA256=<independent entry review pin>
archiveSHA256=<plan.archives[role].sha256>
archiveBytes=<plan.archives[role].bytes>
jdkTreeSHA256=<plan.jdk.treeSHA256>
policySHA256=<review.policySHA256>
probeClassesSHA256=<review.probeClassesSHA256>
beforeLookupSHA256=<independent pre-lookup receipt pin, also GUARD_SHA256>
workingDirectory=<runRoot/role>
launchClasspath=<runRoot/probe/classes>
lookupFileURL=<literal plan.lookupURLs[role]>
queryCount=267
<plan.order[0]>
...
<plan.order[266]>
```

- `probeClassesSHA256` is the SHA-256 of an ASCII manifest of the entire
  flat reader directory: lowercase per-file SHA-256, two spaces, basename,
  LF, sorted by basename. The directory may not include test classes,
  resources, symlinks, or arbitrary classpath entries. The compiled reader
  and supporting classes must have class-file major 52. Review the manifest
  and classes separately before approval; checking the tree does not prove
  the launcher used a trusted JDK. The child also checks the reviewed lane's
  Linux/amd64/`1.8.0_514-b01` runtime properties.
- The only lookup URL is the exact canonical `file:/...` for the role's
  JAR, with null parent. The reader checks the pinned regular file's size and
  SHA-256 both before and after lookup. This is not an atomic immutability
  guarantee; the runner still has to prevent replacement and off-path access.
- Each query calls `getResource` and independently exhausts
  `getResources`. No ZIP candidate or central-directory position is taken
  as a JVM result. Before opening a connection it checks the returned
  verbatim archive prefix and the once-decoded member. It then checks the
  JAR connection's archive/member names before requesting a stream. It
  streams and hashes the actual bytes, checks the returned entry length,
  and preserves each raw URL, including encoded spelling, order and repeats.
  A missing selection, empty enumeration, different first URL, conflicting
  bytes, bad source or exception is a refusal, not a successful partial row.
- `getResource[s]` itself can inspect bootstrap data or route through the
  original manifest/JarIndex **before a URL is returned**. Application-level
  URL checks cannot contain those reads. The independent OS policy and
  pre-lookup guard remain indispensable. No metadata is rewritten.
- Limits are 96 KiB request, 64 KiB guard, 256 MiB archive, 267 ordered unique
  paths of at most 512 ASCII characters, 64 enumerated URLs/path, 1 MiB/member,
  64 MiB total member reads, and 1 MiB observation. External hard timeout
  and a single process are the runner's responsibility. The reader builds
  a complete stdout record only after all members, close, and the final
  archive check. Exit 1 rejects; diagnostics identify role and query/slot
  where applicable. The runner must retain the original exit code and
  exact stdout/stderr, not turn empty or interrupted output into an observation.
- Reviewed stdout is the existing `s5-v37-resource-observation-v2` shape:
  the v2 bind fields and view, ordered `queries` (`path`, `selected`,
  `enumerated`, `count`), and `footer: {"complete":true,"queryCount":...}`.
  The reader does not compare roles, consult static occurrence candidates,
  or pin its own launch. The **unchanged** v2 verifier checks both trusted
  before/after execution chains and decides if these observations are admissible.

## Local inert rehearsal only

The separate `fixture` lane uses 3 args (`fixture ROLE REQUEST_SHA256`),
the same framing but **no** guard bytes, and `-` in
`beforeLookupSHA256`, `entryReviewSHA256`, `jdkTreeSHA256`, and
`policySHA256`. Only canonical role-local `fixture.jar` up to 32 KiB may
be used; the test generates the entire file from inert stored text in
`g12/fixture/`, no manifest, JarIndex, executable bytecode or services.
Fixture selected resources are capped at 1 KiB; queries are capped at 16.
The stdout schema is deliberately different
(`g12-fixture-resource-observation-v1`), with no review/policy/JDK claims.
Never relabel it or pass it to the full v2 receipt checker.

On the existing macOS JDK with `javac --release 8`, from the repo root:

```sh
JDK="$(command -v javac)"; JDK="${JDK%/bin/javac}"
timeout -k 4 120 /usr/bin/python3 -B tools/jtron-oracle/trace/s5_reader/fixture_tests.py \
  --jdk "$JDK" --out "$PWD/.cache/g12-reader-rehearsal-new"
```

Use a new private output directory each time. The harness compiles just these
sources with `--release 8 -proc:none`, checks major 52, and runs one small
JVM at a time with 128 MiB heap, `ActiveProcessorCount=1` and hard timeouts.
It uses a disposable local process sandbox (no host policy changes), stages
only fresh fixtures, and removes its scratch directory after exit. Its
memory-only URL handler tests do not join the reader classpath. For the
fixture output it calls only the unchanged `record_queries` / `compare`
routines and derives expected candidates independently from the synthetic ZIP.
No `guard.json`, `launch.json`, real input, or production verdict is produced.
If those local constraints cannot be enforced, stop at compile/static
verification rather than running the fixtures unrestricted.

This rehearsal is not a Linux/JDK 8 runtime test and says nothing about the
two original archives. A reviewer must still independently inspect the
source/classes and the not-yet-supplied restricted launch chain before G07.
