# Transaction evidence from a stopped FullNode (G0.5-04)

This is **not** the in-memory VM oracle. The opt-in patch observes transactions
inside a java-tron block session. It cannot reconstruct earlier writes from a
block-end snapshot. A successful check is evidence about the **input**, not
a Go execution, a storage completeness proof or sign-off.

## Offline checks

```sh
# Go + JDK 17. No Gradle, JVM node, network, backup or real transaction execution.
GOMAXPROCS=2 GOMEMLIMIT=512MiB timeout -k 3 90 make test-java-trace
GOMAXPROCS=2 GOMEMLIMIT=512MiB timeout -k 3 100 make test-checkpoint-capture
```

The first compiles the [writer](BlockTrace.java) and [control](TraceControl.java)
for Java 8, drives synthetic lifecycle events with native-format protobuf bytes,
and checks byte-for-byte interoperability with [Go](verify.go). The second uses
small test-owned LevelDBs and a **stand-in** process to test freezing, handoff
and admission-only probe export. Neither builds or runs an instrumented node.

To include [real source checks](prepare_test.go), set one or both of
`GOTRON_TRACE_V37_ROOT` and `GOTRON_TRACE_V35_ROOT` to **absolute paths**
to clean checkouts. Each omitted checkout is skipped, not verified.
The test needs Python 3.9+ and Git. It regenerates the patch outside the
checkout, compares its full SHA-256 with the reviewed patch, checks the
printed pins against Go's embedded hook, and checks applicability to both
the working tree and index. It does not fetch or apply anything.

## Block version compatibility

The [capture preflight](../../checkpoint-capture/README.md#traced-captures)
and [native trace verifier](verify.go) use the same limits. This version
is the signed child header's `raw_data.version`, not the JVM version or
the sidecar's schema version.

| Pinned `traceRevision` (prefix shown) | Accepted header versions |
| --- | --- |
| `a79693e45` (compatibility control) | 0–35 |
| `d5c3d1d1f` (target) | 0–37, including the original #86495208 |

Use the full revision and hook digest from `pins.json`. A compatible
version does not attest to the JAR contents or to a successful capture.

## Verify the v37 source

If the pinned source is missing, fetch only this release into a **new**
private directory. The clone is the only network step below. Do not
switch branches, fetch into or apply patches to the existing reference.

```sh
# Run from the go-tron root. Keep the private checkout outside tracked files.
set -eu
umask 077
mkdir -p .cache
work=$(mktemp -d "$PWD/.cache/trace-v37.XXXXXXXX")
rev=d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071
tag=GreatVoyage-v4.8.2.2
timeout -k 5 180 git clone --no-checkout --depth=1 --single-branch \
  --branch "$tag" --no-recurse-submodules https://github.com/tronprotocol/java-tron.git "$work/source"
test "$(git -C "$work/source" rev-parse HEAD)" = "$rev"
test "$(git -C "$work/source" rev-parse "refs/tags/$tag^{commit}")" = "$rev"
timeout -k 3 70 git -C "$work/source" fsck --full --no-reflogs
timeout -k 3 50 git -C "$work/source" checkout --detach "$rev"
GOTRON_TRACE_V37_ROOT="$work/source" GOPROXY=off GOMAXPROCS=2 GOMEMLIMIT=512MiB \
  timeout -k 3 90 make test-java-trace
```

The v37 `Manager.pushBlock` catch path calls
`clearSolidityContractTriggerCache(block.getNum())` after removing the
block. v35 does not. The [generator](prepare.py) requires the exact path
for each revision: abort the trace before cleanup, preserve the original
cleanup and rethrow, and publish only after successful commit and close.
Do not make a missing site optional or substitute another release.

## Prepare a patch, without modifying the reference checkout

Use Python 3.9+, Git, an exact clean checkout, and a **new** private output
outside that checkout. The script reads the pinned source, requires unique hook
sites, and runs `git apply --check`. It never applies the patch.

```sh
# Compatibility control ONLY (v35); not valid for block 86495208.
timeout -k 3 60 python3 -B tools/jtron-oracle/trace/prepare.py \
  --source ../java-tron --revision a79693e4508c05650cc474f23e7f97451d2861ec \
  --out /private/overlay-v35

# Use the private directory from above for the original v37 case.
timeout -k 3 60 python3 -B tools/jtron-oracle/trace/prepare.py \
  --source "$work/source" --revision d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071 \
  --out "$work/overlay-v37"
```

Both pinned releases passed `git apply --check --whitespace=error` on
2026-12-21. The reviewed **v37** patch SHA-256 is
`df2aeccb05c6fd77d47b97495563d4233171b435f2c0b22486207c80539deb22`.
The shared hook SHA-256 is
`6cd185d0ce04051fc7d312578261b831e3e4ffc4fc49ffd8f34132e9960eef49`.
Changing `prepare.py` or `BlockTrace.java` changes the hook for **both**
releases. Use fresh outputs and a matching verifier build; never relabel
old plans, traces or JARs. A clean patch check is **not** a build or a
capture. Re-audit the hook sites before changing any pinned digest.

## Compile the v37 overlay in isolation

This is a **macOS arm64 / JDK 17** compile check, not the Linux x86-64
capture build. Use the reviewed `work`, `tag` and `rev` above. Run from
go-tron with no other heavy build running. Only the new clone gets the
patch. Download the pinned Gradle distribution and allow the upstream
build to resolve its dependencies into empty, private caches. Keep
`gradle/verification-metadata.xml` intact; stop on any mismatch.

```sh
set -eu
umask 077
test "$(uname -sm)" = "Darwin arm64"
export JAVA_HOME=$(/usr/libexec/java_home -v 17)
export PATH="$JAVA_HOME/bin:$PATH"
lab=$(mktemp -d "$PWD/.cache/trace-compile-v37.XXXXXXXX")
patch="$work/overlay-v37/trace.patch"
(
  unset JAVA_TOOL_OPTIONS JDK_JAVA_OPTIONS _JAVA_OPTIONS GRADLE_OPTS JAVA_OPTS CLASSPATH
  export HOME="$lab/home" GRADLE_USER_HOME="$lab/gradle-home" TMPDIR="$lab/tmp/"
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1
  mkdir "$HOME" "$GRADLE_USER_HOME" "$TMPDIR" "$lab/m2"
  cd "$lab"
  timeout -k 3 55 git clone --no-local --no-checkout --depth 1 --single-branch \
    --no-recurse-submodules --template= --branch "$tag" "file://$work/source" source
  test "$(git -C source rev-parse HEAD)" = "$rev"
  timeout -k 3 45 git -C source checkout --detach "$rev"
  test -z "$(git -C source status --porcelain -uall)"
  printf '%s  %s\n' df2aeccb05c6fd77d47b97495563d4233171b435f2c0b22486207c80539deb22 "$patch" | shasum -a 256 -c -
  git -C source apply --check --index --whitespace=error "$patch"
  git -C source apply --index --whitespace=error "$patch"
  tree=95d94d4675a957868015fa7e606f3a192f32b6d8
  test "$(git -C source write-tree)" = "$tree"

  dist=gradle-7.6.4-bin.zip
  timeout -k 5 205 curl -q -fsSL --proto '=https' --proto-redir '=https' \
    --max-time 198 --max-filesize 150000000 -o "$dist" "https://services.gradle.org/distributions/$dist"
  printf '%s  %s\n' bed1da33cca0f557ab13691c77f38bb67388119e4794d113e051039b80af9bb1 "$dist" | shasum -a 256 -c -
  timeout -k 3 35 unzip -nq "$dist"
  cd source
  export JAVA_TOOL_OPTIONS="-XX:ActiveProcessorCount=2 -Duser.home=$HOME -Dmaven.repo.local=$lab/m2 -Djava.io.tmpdir=$TMPDIR -Dfile.encoding=UTF-8"
  jvmargs="-Xms128m -Xmx1536m -XX:MaxMetaspaceSize=512m -XX:+UseSerialGC -XX:ActiveProcessorCount=2 -Dfile.encoding=UTF-8"
  timeout -k 8 600 "$lab/gradle-7.6.4/bin/gradle" --no-daemon --no-parallel --max-workers=1 \
    --no-build-cache --no-watch-fs --console=plain -Dorg.gradle.jvmargs="$jvmargs" \
    -Dorg.gradle.java.installations.auto-download=false -Dorg.gradle.java.installations.auto-detect=false \
    -Duser.home="$HOME" -Dmaven.repo.local="$lab/m2" \
    :chainbase:compileJava :actuator:compileJava :framework:compileJava > "$lab/compile.log" 2>&1
  git diff --quiet "$tree"
  git diff --cached --quiet "$tree"
)
```

Recheck the compiled classes **offline**, without running Gradle or loading
the node. Point `GOTRON_TRACE_V37_BUILD` at the **patched** checkout, not
the clean `GOTRON_TRACE_V37_ROOT`. Omission skips the test.

```sh
GOTRON_TRACE_V37_BUILD="$lab/source" GOMAXPROCS=2 GOMEMLIMIT=512MiB GOPROXY=off \
  timeout -k 3 65 go test -mod=readonly -p 1 -count=1 -timeout 45s -v \
  -run '^TestCompiledV37Trace$' ./tools/jtron-oracle/trace
```

The [bytecode check](compiled_test.go) uses `javap` to check both pins in
`Manager` and all 16 static calls in six classes against the compiled
writer's JVM descriptors, including both VM commits and the storage lambda.
On 2026-12-21 the three compile tasks and this check passed; mixing in only
the clean v37 `Storage.class` failed as expected. This does not verify
control flow, runtime behavior, the packaged JAR or real state transitions.

## Package and inspect the local v37 JAR

Use the **same disposable build** and JDK as above. After the bytecode
check, freeze the three modules' class hashes **before** packaging. Record
the digest independently. Do not regenerate it from the JAR or after a
failed check. The packaging task may fetch additional runtime dependencies.
Never invoke `version`, `build`, `run` or `java -jar` as part of this check.

```sh
set -eu
umask 077
pkg=$(mktemp -d "$PWD/.cache/trace-package-v37.XXXXXXXX")
jar="$lab/source/framework/build/libs/FullNode.jar"
test ! -e "$jar" && test ! -L "$jar" || exit 1
(
  cd "$lab/source"
  git diff --quiet 95d94d4675a957868015fa7e606f3a192f32b6d8
  find actuator/build/classes/java/main chainbase/build/classes/java/main \
    framework/build/classes/java/main -type f -name '*.class' |
    LC_ALL=C sort | timeout -k 3 30 xargs shasum -a 256 > "$pkg/classes.sha256"
)
classSHA=$(shasum -a 256 "$pkg/classes.sha256" | cut -d' ' -f1)
printf 'Reviewed classes.sha256 digest: %s\n' "$classSHA"
(
  unset JAVA_TOOL_OPTIONS JDK_JAVA_OPTIONS _JAVA_OPTIONS GRADLE_OPTS JAVA_OPTS CLASSPATH
  export HOME="$lab/home" GRADLE_USER_HOME="$lab/gradle-home" TMPDIR="$lab/tmp/"
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1
  export JAVA_TOOL_OPTIONS="-XX:ActiveProcessorCount=2 -Duser.home=$HOME -Dmaven.repo.local=$lab/m2 -Djava.io.tmpdir=$TMPDIR -Dfile.encoding=UTF-8"
  jvmargs="-Xms128m -Xmx1536m -XX:MaxMetaspaceSize=512m -XX:+UseSerialGC -XX:ActiveProcessorCount=2 -Dfile.encoding=UTF-8"
  cd "$lab/source"
  timeout -k 8 600 "$lab/gradle-7.6.4/bin/gradle" --no-daemon --no-parallel --max-workers=1 \
    --no-build-cache --no-watch-fs --console=plain --dependency-verification=strict \
    -Dorg.gradle.jvmargs="$jvmargs" -Dorg.gradle.java.installations.auto-download=false \
    -Dorg.gradle.java.installations.auto-detect=false -Duser.home="$HOME" -Dmaven.repo.local="$lab/m2" \
    :framework:buildFullNodeJar > "$pkg/package.log" 2>&1
)
shasum -a 256 "$jar"
timeout -k 4 90 python3 -B tools/jtron-oracle/trace/inspect_jar.py \
  --build "$lab/source" --jar "$jar" --expect-classes-sha256 "$classSHA" > "$pkg/inspection.json"
```

The [inspector](inspect_jar.py) reads every ZIP occurrence without extracting
or executing it. It shares the [strict ZIP32 reader](jar_zip.py) with the
pair check; see the [format and shared-offset rules](TARGET_BUILD.md#archive-format-and-shared-offsets).
It checks the upstream manifest, revision, dirty build
marker, launcher signature and the exact content and multiplicity of
project classes across eight modules. The launcher and eight trace classes
must each occur once and match the reviewed build byte for byte. A missing
class, unexpected variant, duplicate protected entry or mismatched pin is
an error. Only the three instrumented modules have an independent pre-build
digest; the other five are checked against their local class directories.

- `PACKAGED_LOCAL` (0): local checks matched without duplicates.
- `REVIEW_REQUIRED` (2 **with a complete JSON report**): the checks matched
  but the archive contains duplicate class or resource paths. Inspect each
  occurrence, not just a name lookup. Compare with a separate clean checkout
  of the same commit packaged using the same JDK, Gradle and cached dependencies
  (`--offline`). Preserve duplicate ordering and bytes. Do not silently
  deduplicate, change the upstream build or call this a production pass.
- `FAIL` (1), no valid report or any other failure: stop. Neither result above proves
  runtime equivalence or authorizes the local JAR for a capture.

Offline archive controls (no JVM or Gradle):

```sh
timeout -k 3 60 python3 -B -m unittest discover -s tools/jtron-oracle/trace -p 'test_*.py' -v
```

## Linux build handoff

Use the [target build runbook](TARGET_BUILD.md) for the offline Linux
x86-64 / JDK 8 preflight and ordered control-vs-instrumented JAR comparison.
The two tools never build, extract or run a node. Do not substitute the
macOS archive, an inventory of hashes, or a successful synthetic test for
either target JAR.

## Before a traced capture

1. Independently review the base revision, patch, compiler/dependencies and
   build provenance. Save the printed `patchSHA256` with the build record.
   Apply the reviewed patch **only in a separate disposable clean copy** at
   that revision, not the checkout used by the other oracles. Build the
   instrumented FullNode there. Check the node and unchanged consensus
   results against a reference before relying on it. The macOS package
   above is only a local rehearsal, never the capture artifact.
2. Use the [capture runbook](../../checkpoint-capture/README.md) with a
   trusted mainnet cold copy on isolated Linux x86-64. Add **both** fields
   from `pins.json` to the plan and set `fullNodeSHA256` to the independently
   checked **instrumented** JAR digest. The patch embeds the revision and
   `SHA256(prepare.py bytes || 0x00 || BlockTrace.java bytes)`. The verifier
   embeds the same sources. The hook digest is not a JAR attestation.
3. Only the child launch gets `-Dgotron.trace.block=<full child ID>`.
   No trace is expected for the source, parent, pending pool, local
   production or fork switching. Start over with a fresh output if the
   normal signed block path was not taken. The writer publishes
   `OUT/child/trace.json` exclusively after the block session commits and
   closes. The launcher still requires clean process exit and the exact
   persisted tips. Failed runs are not evidence, even if a file exists.
4. Preserve that read-only file **outside** `frozen/`. Its SHA-256 and
   counts are in `frozen/manifest.json` under `child.javaTrace`. Transfer
   the unmodified databases, trace, original trusted plan and an independently
   authenticated manifest digest. A traced handoff requires the sidecar:

```sh
bin/checkpoint-capture -handoff /received/frozen -plan /trusted/plan.json \
  -expect-sha256 "$TRUSTED_MANIFEST_SHA256" -trace /received/child/trace.json \
  -timeout 12h -out /private/probes-001
```

## Evidence contract v1

The wire format is the exact compact JSON of [Block](verify.go), followed
by one LF. Limit 64 MiB, lowercase hex without `0x`, zero-based indices.
`transactions` must match the child Merkle body one-for-one, including
native transactions. No omitted fields, nulls, duplicate keys or implicit
empty arrays. A missing hook or malformed recording fails the **entire**
traced capture. Untraced captures remain untraced.

- `info` is the hex-encoded final java-tron `TransactionInfo` protobuf,
  not an HTTP rendering. It contains the overall and VM results, return
  bytes, messages, ordered logs/topics, contract, total SUN and resource
  receipt. `energyTotal` and `energyPenalty` are separately sampled from
  the final program result even when zero and checked against the receipt.
- `owner` pays caller Energy usage and Energy SUN, net SUN, memo,
  multisignature and actuator fees. `origin` accounts for origin Energy
  (empty for native); `netPayer` accounts for bandwidth units. A different
  net payer requires a TRC10 issuer payment and matching V2 metadata.
  Charges must add up to the native fee, **including failures**. These are
  attribution and consistency checks, not a reconstruction of balances.
- `COMMIT` requires the root storage walk (including its expected store
  count) and VM commit. `writes` are sorted net changes by 21-byte contract
  and 32-byte logical slot with 32-byte `before` and `after`. Root dirty
  rows are observed before the backing write. First old/last new wins;
  a restored value is omitted and deletion ends at zero. `[]` on commit
  means observed no net changes. `REVERT` and `FAULT` are failed VM
  executions with **no committed logs or writes**, not empty successes.
  `NATIVE` has no VM state. Block-level system changes are not attributed
  to a transaction.
- Both freeze and handoff independently check the first and last value
  of each **reported** slot against the logical native readers and require
  continuity between transactions. Only proven absence reads as zero.
  Unsupported payer types, missing metadata, or incompatible layouts fail;
  no inference from a failed lookup. Endpoint agreement cannot discover
  unreported slots or prove intermediate values. The trusted writer,
  original receipt comparison and independent full replay are still required.

The trace remains separate from the HTTP archive and never fills a missing
field in that archive or changes a strict gate. `-verify-probes` checks
admission reads only; it neither exports nor revalidates the trace.
