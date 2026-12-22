# v37 Linux build handoff · G0.5-04

These are **offline checks**, not a build, a node start, or approval to
capture. Use Python 3.9+, Git and GNU `timeout`. Run from this directory
or from the unpacked kit. Authenticate the kit digest separately before
unpacking it. The kit includes the reviewed overlay, **not** a JDK, Gradle,
dependencies, source checkout, node, keys, configuration or database.
For the revised archive checks, keep `jar_zip.py` next to both checkers;
old, already pinned kits remain historical inputs.

## 1. Preflight

Use a dedicated non-root Linux x86-64 account. Stage these inputs separately:

- `SOURCE`: standalone, clean java-tron checkout at
  `d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071` (GreatVoyage-v4.8.2.2).
  No previous builds, including ignored outputs. Do not patch this checkout.
- `OVERLAY`: the kit's `overlay-v37` directory, or the reviewed output
  from `prepare.py`. Both the pinned patch and exact `pins.json` are required.
- `JAVA_HOME`: a vetted Linux JDK 8, not a JRE. Supply `JAVA_SHA256` for
  `bin/java` from an independently reviewed release. Do not derive the
  expected digest from the machine being checked.
- `GRADLE_ZIP`: pinned `gradle-7.6.4-bin.zip`, not a wrapper or unpacked tree.
- `WORK`: absolute path of a new, empty, owner-only (0700) directory, not a
  symlink or a parent/child of any input. Put reports **outside** it.

```sh
set -eu
umask 077
timeout -k 4 120 python3 -B preflight_build.py \
  --source "$SOURCE" --overlay "$OVERLAY" --work "$WORK" \
  --jdk-home "$JAVA_HOME" --expect-java-sha256 "$JAVA_SHA256" \
  --gradle-zip "$GRADLE_ZIP"
```

The tool checks source identity, Git status and patch applicability against
both working tree and index. It reads the JDK release and ELF headers and
records all four launcher hashes. It does not execute the JDK, Gradle or
wrapper. An independent review of the complete JDK is still necessary.

Local **build-only** floors are two CPUs in the affinity mask, 4 GiB of
available memory (Linux `MemAvailable` capped by visible v1/v2 cgroup headroom
at standard mounts) and 8 GiB free on the work filesystem. Check quotas,
load, mount restrictions and dedicated host isolation separately. This is
not a capacity estimate for Java execution, snapshots or capture.

Only `READY_TO_BUILD` (0) permits the **next build step**. `BLOCKED` (2)
means missing input or unsuitable environment; `FAIL` (1) means contradictory
pins, dirty/wrong source or failed verification. Never continue on a timeout,
empty report, invalid JSON or CLI usage error.

## 2. Separate construction and review

After preflight, provision two new independent copies of the same revision,
one clean and one patched. Apply the reviewed patch only to the latter.
Use the same pinned JDK, verified Gradle distribution and dependency set,
strict upstream dependency verification, private caches and one worker.
Run the two builds sequentially. Never invoke the upstream release
`version` task or use either reference checkout as a build directory.

Keep compilation evidence and verify the three instrumented modules before
packaging. Use `:framework:buildFullNodeJar` only for packaging. Preserve
both task logs, source trees, compiler and dependency pins, and independently
record the two JAR digests before transfer. Verify the instrumented JAR
against its own pre-packaging class manifest with `inspect_jar.py`. A pair
comparison does **not** replace that check.

### Verify the traced archive first

```sh
timeout -k 4 120 python3 -B inspect_jar.py \
  --build "$TRACED_BUILD" --jar "$TRACED_JAR" \
  --expect-jar-sha256 "$TRACED_SHA256" --expect-classes-sha256 "$TRACED_CLASSES_SHA256"
```

`TRACED_BUILD` holds the eight original compiled class directories, not
classes extracted from the JAR. The launcher signature check uses
`javap` on the compiled class file; no class is loaded or executed.
Proceed **only to the static pair check** with a complete, matching JSON
report and exit 0 (`PACKAGED_LOCAL`) or exit 2 (`REVIEW_REQUIRED`).
The latter means the occurrence inventory is complete, not cleared.
Exit 1 (`FAIL`), missing inputs, an empty/invalid report, a timeout or a
usage error never satisfies this gate.

### Archive format and shared offsets

Both checkers use the same bounded ZIP32 reader for these pinned Gradle
outputs. It checks the end record, walks the complete physical region and
matches each central reference to a local header boundary and metadata.
With shared offsets, the central records at each shared offset must be
identical and every physical record must match the referenced record at
the same ordinal, including its compressed bytes. An unmatched record,
different metadata, or partial overlap fails. No name lookup, directory
editing, deduplication or zipfile override is used.

Only single-volume, contiguous stored/deflated archives without extra
fields, comments, encryption, descriptors or ZIP64 are supported. All
records are bounded; every member is streamed with exact-size, deflate
end and CRC checks before accepting its content SHA-256. Limits are
512 MiB on the archive and aggregate compressed bytes, 16 MiB on the
central directory, 64 MiB per member and 1 GiB on total expanded bytes.
Unsupported or unverifiable layouts fail closed. Directories are
validated structurally and by size/CRC, but excluded from the content
comparison. Protected entries must still occur exactly once.

The `zipLayout` receipt reports central and physical counts, reused
offsets, excess references and unreferenced physical records. Its
`aliasIndexSHA256` is over compact ASCII JSON of sorted
`[local offset, path, reference count]` rows for shared offsets. This
does not resolve the JVM's class or resource lookup.

## 3. Compare real JARs, never extracted directories

```sh
set -eu
timeout -k 4 120 python3 -B compare_jars.py \
  --control "$CONTROL_JAR" --expect-control-sha256 "$CONTROL_SHA256" \
  --instrumented "$TRACED_JAR" --expect-instrumented-sha256 "$TRACED_SHA256"
```

Both JARs must have the expected manifest, v37 commit, distinct clean/dirty
roles, unique protected classes and Java 8 class headers (major 52). The
traced Manager must include this kit's revision and hook. These checks do
not attest the OS or prove which instructions execute.

- Compare SHA-256 of every non-directory ZIP occurrence, **in order within
  each path**. Do not compare ZIP timestamps or ordering across unrelated
  paths. `changes` separates added/removed paths, counts, changed contents
  and permutations of the same occurrences. `occurrences` keeps both lists.
- `duplicateDifferences` covers repeated paths on either side, including
  resources. `serviceDifferences` covers all `META-INF/services/` files.
  `providerChanges` also checks the ordered provider declarations across
  occurrences, ignoring blanks and comments. Even a raw service-file change
  without a provider change is unexpected.
- Expect two added writer classes, six changed callers and `git.properties`.
  Unknown changes, missing expected changes or any changed duplicate or
  service file yield `FAIL` (1). Investigate the first difference; never
  deduplicate, reorder or repackage to pass.
- Even **unchanged** duplicates and changes to the three known generated
  inner classes require `REVIEW_REQUIRED` (2). Compare each variant, inspect
  the disassembly independently and evaluate runtime resolution. A valid
  report is mandatory; exit 2 alone can also be a usage error.
- `STATIC_MATCH` (0) covers only this comparison. No result proves equivalent
  class loading, consensus, transaction traces or mainnet sign-off.

### Review the three generated inner classes (static only)

After an authenticated G01 receipt, use the local `originals/control.jar`
and `originals/instrumented.jar` from that evidence directory. The reviewer
checks the pinned G01 summary, its inspection and comparison reports, both
archive digests, and the six unique member digests and ClassFile internal
names. It does not rerun a whole-archive inspection or comparison.

```sh
timeout -k 4 115 python3 -EsB review_inner_classes.py \
  --g01 "$G01_DIR" --expect-g01-sha256 "$G01_SHA256" \
  --javap "$JAVAP" --expect-javap-sha256 "$JAVAP_SHA256" \
  --expect-javap-version "$JAVAP_VERSION"
```

Use a verified local `javap`, bounded by the caller's offline read-only
policy. It disassembles exact local `jar:file:` member URLs, never an
extracted file or a node classpath. No target class is loaded or executed.
The JSON keeps raw byte offsets, both raw disassemblies and their diffs.
The only text normalization is the verified tool path/date/checksum
envelope (keep byte size and member path), plus source-line values proved
to be the **entire** ClassFile difference. The independent binary check
allows only a replacement of paired `u2 line_number` values within method
`Code/LineNumberTable`. It preserves `start_pc`, code, constant pool,
descriptors/flags, exceptions, stack maps, annotations, inner-class
references and opaque attribute bytes.

`STATIC_LINE_MATCH` (0) applies **only** to the three classes.
`REVIEW_REQUIRED` (2) retains any unexplained byte or text differences;
`FAIL` (1) means invalid or contradictory evidence/digests or failed
disassembly, and `BLOCKED` (3) means a necessary local input is unavailable.
Require a complete JSON report with the matching status and raw code.
The G01 archive review remains `REVIEW_REQUIRED`; the new report always
has `runtimeVerified: false`. Class/resource selection, services and
node equivalence require a separate, authorized isolated step.

### Prepare the isolated resource probe (fixture only)

G03 adds `ResourceProbe.java` and `resource_probe.py`. The Java source
uses the Java 8 API. For a local fixture rehearsal, compile just this
source with `javac --release 8 -proc:none` on a compatible newer JDK and
verify class major 52. This does not run or certify the target Linux JDK 8.

In a fresh work directory containing only the compiled
`probe-classes/ResourceProbe.class`, `resource_probe.py fixtures
--work WORK --jdk-home JAVA_HOME` creates the built-in tiny, inert JARs,
role-specific plans and the fixture manifest. Pin the manifest and plans
from that staging receipt before starting either role. Create a JVM with
only `WORK/probe-classes` on its **launch** classpath, run
`ResourceProbe WORK ROLE EXPECT_PLAN_SHA256` under an offline, read-only
process policy and a hard timeout, and keep stdout, stderr and the raw
exit code separately as `ROLE/probe.tsv`, `ROLE/probe.err`,
`ROLE/probe.code` under WORK. The separate resource loader has a null
parent (bootstrap-only) and only the role's pinned fixture URLs in order.
The fixture guard rejects extra launch classpath entries, unknown resource
origins and non-fixture members (including manifests and JarIndex).
**Do not pass a v37 build JAR to this tool or to the rehearsal JVM.**

`resource_probe.py check --work WORK --expect-manifest-sha256 SHA`
requires two complete zero-exit transcripts, the pinned role, plan, JDK
release/launcher/runtime-image digests, probe bytes, ordered artifacts and
query set. It compares the actual `getResource` result separately from
every ordered `getResources` URL and its read-byte digest. Physical ZIP
occurrences are checked independently: one returned URL can represent a
path with multiple physical entries. Both roles must actually choose the
same bytes and sources even for two valid same-JAR candidates. Service
descriptors are read as bytes and their declarations are recorded in
order, including repeats. This is not class definition, `ServiceLoader`
provider enumeration or instantiation, or node execution.
`FIXTURE_RESOURCE_MATCH` (0) means only the rehearsal matched;
`FAIL` (1) and `BLOCKED` (3) do not match. All results keep
`runtimeVerified: false`.

The `coverage` subcommand reads only pinned G01/G02 **static JSON** and
generates a non-executable request ledger. From the current receipts it can
name 228 different-byte class paths, 26 duplicate resource paths and four
service descriptors that overlap those resources. Thirteen further names
are absent from the reports' aggregate of 17 service paths. Freeze the
complete name/ordered-occurrence/digest inventory before a separately
authorized Linux/JDK 8 resource-only validation. That validation needs an
independently pinned JDK and artifacts, explicit loader/parent/classpath
policy and a no-network/no-off-path isolation boundary for the untouched
JARs, including their original metadata. Do not strip metadata to make a
probe pass. The fixture rehearsal does not give this authorization.

### Freeze the original occurrence inventory (static only)

For approved local read-only access to the pinned originals, G04 completes
the G03 **static** ledger without invoking Java or changing the fixture
probe. Pin the earlier S5, G01, G02 and G03 verification receipts
independently. The G01 directory must contain its original read-only
`originals/control.jar` and `originals/instrumented.jar`.

```sh
timeout -k 4 60 python3 -EsB inspect_s5_inventory.py \
  --s5 "$S5_DIR" --expect-s5-sha256 "$S5_SHA256" \
  --g01 "$G01_DIR" --expect-g01-sha256 "$G01_SHA256" \
  --g02 "$G02_DIR" --expect-g02-sha256 "$G02_SHA256" \
  --g03 "$G03_DIR" --expect-g03-sha256 "$G03_SHA256"
```

This is a bounded ZIP32 inspection, not extraction, a JVM resource lookup
or a runnable manifest. It verifies both original archive identities
before member reads and uses G01's strict shared-offset reader. Each
occurrence records its role, path, **one-based central-directory ordinal
including directories**, path ordinal, referenced local header offset,
alias reference if present, and size/CRC/SHA-256. Cross-check the ordinal
and source metadata independently of the retained payload digest.

The union preserves overlaps between different-byte class paths, duplicate
resources and all service descriptors. Each descriptor retains the raw
byte digest and the ordered declaration strings and line numbers, including
repeated declarations. The static literal interpretation is checked
against G01's text rules; it is not provider discovery. Compare ordered
occurrences within each path, shared-reference patterns and the global
sequence of descriptor paths. Do not expect identical absolute offsets
across roles or treat the ZIP sequence as JVM lookup order.

A complete stdout report has `staticInventoryComplete: true` with raw
exit 2 and status `REVIEW_REQUIRED`. A bad pin or other contradiction gives
`FAIL` (1) with the first mismatch; unavailable inputs give `BLOCKED` (3).
An incomplete or mismatched report is not usable. Even a complete inventory
keeps `runtimePlanReady: false` and `runtimeVerified: false`. Separate
authorization and a pinned Linux/JDK 8 loader/parent/classpath and containment
policy are still required for a genuine resource-resolution test.

### Verify the isolated Linux/JDK 8 resource receipts (G07)

**G07 v2 (2026-12-22): one host, separate readers.** The existing Contabo
VPS is a candidate. A separate VM, a read-only host root and an invisible
peer pathname are not prerequisites. The non-root lookup process must
still be unable to read the other archive, read outside its approved inputs,
write or use the network. A successful `stat` of the peer is allowed;
neither a failed `stat` nor a read-only file mode proves a denied content
read. This exception is for filesystem metadata only, **not** the peer's
manifest, index, ZIP directory or resources.

`s5_resource_observations.py freeze --cache .cache` is an offline, read-only
operation from the go-tron root. It rebinds the pinned S4/S5 and G01–G04
receipts, both original archives and G04's 267 ordered paths. The static
report pins the vendor archive, full JDK tree, release, launcher, `rt.jar`
and native runtime files. It also retains the original manifest and every
ordered `META-INF/INDEX.LIST` occurrence as raw bytes and SHA-256. For these
two archives, each has one manifest and 13 different INDEX.LIST payloads.
The static reader does not decide which index Java consults. An intact
report still exits **3 / BLOCKED**: its scope is frozen inputs, not lookup
or a runnable launch approval.

Do **not** run the G03 fixture reader on these archives. The S4 preflight
and S5 Gradle offline build do not demonstrate process-level isolation.
Review the Linux x86_64 / Temurin 8u514-b01 entry, runner, OS runtime,
independent reader source and compiled classes before use. Prove denials
on inert inputs first. The runner must enforce them **before** real lookup,
without changing host policy or granting the build account privileges.
Retain the original manifests and indices, disallow ambient classpath and
launcher overrides, and deny all secondary archive reads. Only read
resources; never start either JAR, define its classes or run providers.

The input, entry review, launch, observation and verdict schemas now end
in `-v2`. Keep v1 evidence as history; freeze a new plan in a fresh output
directory instead of editing or relabelling an old receipt.

1. `lookupURLs` are the two exact `file:` URLs from the pinned S5 build
   receipt, in separate directories. The entry review pins an absolute
   private `runRoot` and the plan's `view`. Each launch, guard and probe
   binds that view plus `workingDirectory=<runRoot>/<role>`,
   `launchClasspath=[<runRoot>/probe/classes]` and
   `lookupClasspath=[lookupURLs[role]]` (null parent). Verify real
   directories and no aliases in the runner, not merely path spelling.
2. The trusted runner records `pid`, `startNs`, `exitNs` in each launch
   on the same host monotonic clock. Wait for control to exit before
   starting instrumented, with a fresh PID and working directory.
3. `guard.json` binds that PID, the **other** pinned `peerJarFileURL`
   and a nonempty, pinned `guard.log`. Its `checks` require
   `peerJarReadDenied: true` in place of `peerJarInvisible`; all other
   denials and pins still apply. Record the denied open, not the contents.
   Optional top-level `peerMetadataVisible` is a boolean for diagnostics.
   An unverified denial stops lookup.
4. The reader must check the exact archive and member URL before every
   read. Preserve both the selected and all enumerated URLs. The verifier
   checks each against its own pinned source **before** comparing the
   roles, ignoring only the enclosing archive prefix, not the encoded
   member, order, size or digest.

`check` reads saved files only. Independently pin the frozen plan, the
approved entry review, and each role's launch receipt. These pins must come
from the operator/reviewer and trusted runner, never from the child output
being checked. Under each role it consumes `launch.json`, `guard.json`,
`guard.log`, `probe.code`, `probe.err` and `probe.json`; the
[original v1 report](../../../.cache/g07-s5-resource.EArYVi8k/README.md) is historical.
It checks the pre-lookup evidence and ordered classpaths, raw zero exit,
scope, complete ordered queries and footer, exact in-role source, and
read digest/size against that role's static candidates. It compares the
selected item and ordered enumerations separately; repeated URLs do not
prove repeated physical entries. Both sides missing a resource is not a
match. First differences retain role/path and enumeration slot when known.

`RESOURCE_MATCH_ONLY` (0) is possible only with complete bound execution
evidence; `FAIL` (1) rejects a contradiction and `BLOCKED` (3) preserves
missing prerequisites. The checker does not create or attest an
isolation boundary itself. Even a resource match leaves
`runtimeVerified: false` for class definition, provider discovery or
instantiation, node behavior and mainnet signoff.

## Offline controls

```sh
timeout -k 3 60 python3 -B -m unittest discover -s . -p 'test_*.py' -v
```

The controls use modeled host inputs and small synthetic ZIP records,
including the Gradle mirror layout and rejected malformed layouts.
Run just `test_resource_probe.py` to check the G03 transcript and fixture
guards without Java. The separate G03 rehearsal launches only the local
fixture probe. Neither check runs a target JVM or certifies a real build.
