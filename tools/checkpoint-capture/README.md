# Capture, verify and package a stopped java-tron pair (G0.5-02–06)

This tool does **not** fetch snapshots, run Go replay or sign off a block.
Its [offline scanner](#offline-interval-scan) identifies the first eligible
block in a predeclared interval. Before a new capture, it rescans that
interval and matches the selected pair and the stored tip of an offline
**mainnet LevelDB**. It can supervise a pinned Java node on private copies.
Capture records physical
file checksums. The [offline handoff](#offline-handoff) separately checks
the signed inputs. Neither establishes provenance or consensus equivalence.

## Before running

- Use a dedicated, authenticated, **cold** snapshot. Supply the database
  directory containing `properties/`, `block-index/` and `block/`, **not**
  an archive, live datadir, node home, or portable read set. Prefer a
  read-only mount. Keep the snapshot, JDK and JAR immutable throughout.
  No symlinks, hard-linked files, special files or external table locations.
  The tool takes shared locks on existing LevelDB LOCK files and checks the
  file inventory for changes. Neither detects every writer or replaces
  offline preparation, especially on exports without LOCK files.
- Use an isolated Linux x86-64 host, a dedicated unprivileged account, local
  disk and a private empty workspace. Budget for **two additional uncompressed
  databases**, growth, compaction, logs and JVM memory. Budget one full
  sequential read of both databases at freeze and another at handoff.
  Use an external resource limit. Do not launch FullNode on a developer Mac.
- Review the exact FullNode build and its standalone mainnet HOCON base.
  No secrets, witness settings (an empty `localwitness = []` is OK), includes,
  substitutions, plugin paths, custom store paths or shutdown rules. The tool
  appends storage, network, API and stop overrides; it is **not** a HOCON
  sandbox. A trusted foreground JVM/JAR and restricted network are required.
  Never pass an arbitrary launcher. Keep private logs and data out of Git.
- For transaction evidence, prepare the [reviewed trace overlay](../jtron-oracle/trace/README.md)
  **before** running H. An ordinary FullNode pair cannot supply this later.

## Inspect and predeclare

```sh
make test-checkpoint-capture                     # offline; no real Java or P2P
go build -o bin/checkpoint-capture ./tools/checkpoint-capture
bin/checkpoint-capture -inspect -source /snapshots/cold/database
```

`INSPECTED` reports the persisted height S, ID, timestamp (ms), parent ID
and count of verified v1 journal rows. It checks the mainnet genesis index,
the tip index, header hash and transaction Merkle root. It does not use
the snapshot date or the largest block in history.

Select a finalized H **before** Go execution and independently record the
selection rule, IDs and block evidence. For a new target, [scan the interval](#offline-interval-scan)
before preparing this Java plan. Require S ≤ H−1. Example plan for
the **original** case only, assuming a real source already at #86495207.
Replace all placeholders with trusted values. For a new target, replace
all three anchors and the signing address, and supply the
[mandatory scan inputs](#capture-preflight). Do not reuse this case's strict gate.

**Pin the parent's effective signing address before capture.** Resolve it
independently from the producer's witness permission at H−2, not from the
signature under test or the post-state at H−1. It may differ from the
producer address. Only the public 21-byte address is needed. A capture-only
plan can omit this field, but the resulting pair cannot pass handoff.

```json
{
  "network": "mainnet",
  "source": {"number": 86495207, "blockID": "000000000527cfe7844fa0733a0b2b013a53ddce1c7297e5e541feced9960d15", "timestamp": 1790157948000},
  "parent": {"number": 86495207, "blockID": "000000000527cfe7844fa0733a0b2b013a53ddce1c7297e5e541feced9960d15", "timestamp": 1790157948000},
  "child": {"number": 86495208, "blockID": "000000000527cfe8b6a608a53f567089b3792c7124280028ca61273a5c7a4eeb", "timestamp": 1790157951000},
  "parentSigningAddress": "<42 lowercase hex characters starting with 41>",
  "javaSHA256": "<lowercase digest of the java executable>",
  "javaVersion": "<exact first line of java -version with LANG=C>",
  "fullNodeSHA256": "<lowercase digest of FullNode.jar>",
  "configSHA256": "<lowercase digest of the base config>"
}
```

The example above is an **untraced** capture. For a traced run, include
both `traceRevision` and `traceHookSHA256` from the reviewed overlay's
`pins.json` in the same plan and pin the **instrumented** JAR. Both pins
must match the verifier's supported source and recipe. Dry run cannot
establish whether the JAR was correctly instrumented.

```sh
# Bash; original pair ONLY. The parent of -out must exist, -out must not.
args=(-source /snapshots/cold/database -plan /private/plan.json
      -java /opt/jdk/bin/java -jar /opt/tron/FullNode.jar
      -config /private/mainnet.conf -out /private/capture-001 -timeout 12h)
bin/checkpoint-capture "${args[@]}"             # PLANNED: no writes or processes
```

The dry run checks inputs and hashes but cannot confirm JVM version output,
free disk space, peers, configuration semantics or a future stop. Only
**adding `-execute`** runs the pinned Java launcher, checks its version,
copies data and allows FullNode to use P2P. The timeout covers both stages;
a stop near the network head may require later blocks to reach disk.

## Offline interval scan

`-scan` uses **local files only**. It does not open a database, run the VM,
contact peers or start Java. Use `-inspect` above to identify the actual
source tip S. The pre-registration and solid-chain records are separate
from the later Java capture plan. Keep both and their independently reviewed
pins with the original evidence, **outside Git**.

1. **Before** examining candidate blocks, register a mainnet interval
   `0 < S < fromHeight ≤ throughHeight` (at most 65,536 included heights)
   and the fixed [rule](../../internal/replay/checkpoint_target.go). Preserve
   the timestamped approval and SHA-256 separately. No thresholds or
   preferred candidate can be passed on the command line.
2. After the interval is finalized, obtain an **independent** solid-chain
   observation at F ≥ throughHeight. Record F's height, ID, timestamp and
   SHA-256 of its exact signed capsule, together with the registered pin.
   Pin this second record separately. An archive head or a height alone
   is not finality evidence. The scanner checks the binding, not the
   observer's trustworthiness, time of registration or DPoS finality.
3. Stage the following flat directory. Each input must be a nonempty
   read-only regular file without links. Use an immutable mount. File names
   use decimal heights without padding. The two control files are ≤1 MiB
   each, canonical JSON (`json.MarshalIndent(v, "", "  ")` plus LF, field
   order below). These **synthetic** examples use S=2 and F=4; replace all
   placeholders and example anchors.

`registration.json`:

```json
{
  "schemaVersion": 1,
  "network": "mainnet",
  "genesisID": "00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc",
  "source": {
    "number": 2,
    "blockID": "<source ID from inspection>",
    "timestamp": 6000
  },
  "fromHeight": 3,
  "throughHeight": 3,
  "ruleSHA256": "ff82633a5d3dd0b09d985ee4476ea74e6ac7a1ee19f96c765fb74fedbe17f118"
}
```

`solid.json`:

```json
{
  "schemaVersion": 1,
  "registrationSHA256": "<separately registered lowercase SHA-256>",
  "solid": {
    "number": 4,
    "blockID": "<independently observed solid ID>",
    "timestamp": 12000
  },
  "blockSHA256": "<independently recorded SHA-256 of 4.pb>"
}
```

- `N.pb` for **every height S+1 through F**, including both bridges
  (here `3.pb` and `4.pb`). Use original canonical signed `protocol.Block`
  protobuf capsules (≤4 MiB each), not a header, HTTP projection, fixture
  or `BlockExtention`. The scanner verifies height, time, full parent link,
  body Merkle root, derived ID and recoverable witness signature. Effective
  signing authority still needs the native handoff.
- `N.receipts.json` for **every registered height**, inclusive (here only
  `3.receipts.json`). Preserve the uncompressed HTTP transaction-info array
  in signed order (≤32 MiB each, `[]` for a real empty block). The tool
  rederives contract types, multisigned count, txIDs and VM outcomes,
  checking receipt identity and position. Invalid evidence aborts the
  scan rather than excluding the block. No transaction is executed.

```sh
# Cached dependencies; build once. Never derive either trusted pin from
# the received directory. Use new output directories outside the archive.
GOPROXY=off timeout -k 3 120 go build -mod=readonly -p 1 -o bin/checkpoint-capture ./tools/checkpoint-capture
args=(-scan /received/interval -expect-sha256 "$TRUSTED_REGISTRATION_SHA256"
      -solid-sha256 "$TRUSTED_SOLID_SHA256" -timeout 30m)
timeout -k 5 1820 bin/checkpoint-capture "${args[@]}" -out /private/scan-a
timeout -k 5 1820 bin/checkpoint-capture "${args[@]}" -out /private/scan-b
cmp /private/scan-a/scan.json /private/scan-b/scan.json
cmp /private/scan-a/report.json /private/scan-b/report.json
```

| Status | Exit | Action |
| --- | --- | --- |
| `CANDIDATE` | 0 | Review the first match, not the easiest to execute. All heights through F were checked. |
| `NO_CANDIDATE` | 2 | Retain the completed negative result. Predeclare another interval; never reduce the floor. |
| `BLOCKED` | 2 | Missing pin, block or receipt: no output. If the first match is reserved #86495208, retain the completed scan without a candidate and use the original gate. |
| `FAIL` | 1 | Inconsistent input, broken link, malformed data or I/O failure. Never consume partial output. |

For a completed scan, stdout pins `scan.json` (≤32 MiB) and the completion
marker `report.json`. Both are deterministic. The report commits to raw
inputs separately: `archiveSHA256` hashes one ASCII line per height S+1…F,
`N<TAB>blockSHA256<TAB>receiptsSHA256<LF>` with `-` for the bridge receipt
digest. Whitespace changes in HTTP input change this digest even when the
scan counters remain identical.

For `CANDIDATE` only, stdout also gives `childVersion` to help choose a
trace build. This is a hint, **not** a plan input. The sealed scan files
are unchanged: the signed capsule digest already binds the version.
Independently review and freeze `report.json` before Java capture. Use
`candidate.parent` and `candidate.child` for the plan.
Compare the child capsule hash, transaction root and ordered txIDs at
handoff. Copy `scan.json` and the exact selected HTTP bytes as `receipts.json`
into the [bundle inputs](#reproducible-fixture-bundle); copy `candidate.selection`
unchanged into the recipe and use `candidate.receiptArchiveSHA256`.
Retain the report, raw interval and both original pins separately. Send
the approved `report.json` digest through a trusted channel **before**
capture. A [receiver-side scan review](#receiver-side-scan-review) needs
these separate inputs. A replay failure is **not** permission to select
the next row.

## Capture preflight

For a new target, supply the same three selection inputs to **both** the
dry run and the isolated execution. The plan still contains the independently
reviewed anchors and toolchain pins. Use a fresh output path outside the
database, raw archive and scan result. Mount all three inputs read-only.

```bash
# Bash; dry run only. Use the approved report.json digest from a separate
# channel, NOT a digest recomputed from the directory being checked.
args=(-source /snapshots/cold/database -plan /private/new-target.json
      -java /opt/jdk/bin/java -jar /opt/tron/FullNode.jar
      -config /private/mainnet.conf -out /private/capture-002 -timeout 12h
      -verify-scan /private/scan-a -scan-archive /private/interval
      -scan-report-sha256 "$TRUSTED_SCAN_REPORT_SHA256")
timeout -k 5 43300 bin/checkpoint-capture "${args[@]}"
```

- Require exit 0, `status=PLANNED` and `scan.status=SCAN_PRECHECKED`.
  The tool inspects the locked native tip S, checks it against the plan,
  rebuilds both scan files from S+1 through F, and requires the registered S
  and selected H−1/H to match the plan by height, full ID **and timestamp**.
  Only a `CANDIDATE` is usable. Missing scan inputs yield `BLOCKED` (2);
  conflicting evidence yields `FAIL` (1). A preflight rejection leaves no
  output, copies or launcher invocations, not even `java -version`.
- Only on the isolated Linux x86-64 host, append `-execute` to the same
  command to run Java. Execution repeats the full preflight; saved dry-run
  output is not an authorization. Budget for one interval read per invocation
  in addition to the copy, checksum and JVM time.
- The **only** exception to the three flags is the exact parent and child
  of the [original archive](../../test/differential/testdata/contract_block.target.json).
  The height alone is insufficient. The original plan without scan flags
  acquires no scan receipt. `-inspect` is separate and needs no scan.

### Traced captures

Both dry run and execution check `traceRevision` against **H's protocol
header version**. For a new target the version comes from the first
eligible signed block during the full rescan, never from the parent,
terminal bridge, saved stdout or JSON schema. The exact original pair
uses its pinned v37 child. The [supported revisions](../jtron-oracle/trace/README.md#block-version-compatibility)
are checked again against the native child at freeze and handoff.

An incompatible trace plan exits 1 before creating the output directory,
copying data or invoking the launcher. Keep the selected H and obtain a
reviewed compatible build; do not skip to a later candidate or remove
the pins to get a usable trace. An untraced plan still permits a database
capture, **not** a traced fixture bundle.

## What is published

1. Work on a fresh copy. If S = H−1, skip the parent FullNode launch.
   Otherwise use [conditional shutdown](https://tronprotocol.github.io/documentation-en/using_javatron/installing_javatron/)
   with `node.shutdown.BlockHeight = H−1`. Wait for exit, reject nonzero
   status or remaining group members, check for writers, and verify the
   exact native tip. Protect the parent before making a separate writable
   child copy. Run the same checks at H including the full parent ID.
2. Java performs the actual merge. In java-tron `a79693e45`,
   `TronNetDelegate.processBlock` checks the persisted height, while
   `SnapshotManager.flush` writes v1 `tmp` before refreshing stores.
   A clean stop may leave that last batch. Check **every** remaining
   operation directly against the stores, including deletes, empty puts and
   optimized account assets. Only already-flushed journals can be set aside
   on the private copies. Never delete a journal or repair a partial flush
   by hand. Nonempty v2 checkpoints, unsupported stores and unapplied v1
   rows require a separately consolidated offline input.
3. Reopen both sealed directories with the strict reader. Only the renamed
   `OUT/frozen/` containing `parent/`, `child/` and `manifest.json` with
   `status: FROZEN` is a capture. The manifest records pins, effective
   config hashes, launches, exit codes, observed tips and both database
   checksums. Keep
   `OUT/{parent,child}/` for diagnostics, including any retained `input-tmp`
   or `verified-tmp`. A timeout or interruption kills the supervised
   process group; failed stages are not resumed or accepted. Inspect them
   privately and use a **new** output directory for the next attempt.
4. With trace pins, also preserve `OUT/child/trace.json` read-only, outside
   `frozen/`. Its digest and counts are bound into `child.javaTrace` in the
   manifest. Missing, partial, inconsistent or unsealed traces prevent
   publication. This file is private raw evidence, not a diagnostic log.
5. For a scanned target, the tool rereads the sealed scan files before
   each FullNode launch and before publication. It checks the stored child
   against the rebuilt **ordered txIDs, transaction root and signed bytes**.
   The manifest's `scan` records `SCAN_PRECHECKED`, the input and result
   digests and counts. A failure after launch may leave diagnostic files
   but cannot publish a valid pair. Keep the raw interval and the original
   report pin for the [receiver](#receiver-side-scan-review).

## Offline handoff

On the trusted capture host, record the exact SHA-256 of
`OUT/frozen/manifest.json` alongside the original plan through a separate
trusted channel. Transfer the **entire** read-only `frozen/` directory
unchanged. Do not regenerate pins from the received data. Older manifests
without checksums must be recaptured, not edited to add evidence.
For a traced pair, also send the sidecar unchanged and add
`-trace /received/child/trace.json` to the first command. The tool rejects
adding a sidecar to an untraced manifest or omitting a required sidecar.

```sh
# No JVM, peers, archive or fixture needed. Omit -out to write nothing.
bin/checkpoint-capture -handoff /received/frozen -plan /trusted/plan.json \
  -expect-sha256 "$TRUSTED_MANIFEST_SHA256" -timeout 12h -out /private/probes-001

# On the verifier, record the SHA-256 of probes-001/handoff.json separately.
# Later the bundle alone can be checked against that pin, without LevelDB.
bin/checkpoint-capture -verify-probes /private/probes-001 \
  -expect-sha256 "$TRUSTED_HANDOFF_SHA256"
```

- **`HANDOFF_OK`:** verifies the pinned plan, stage/exit evidence and
  file trees. Each digest covers relative paths, directories, file lengths
  and SHA-256 of file contents (including files never read by the probe).
  An empty LOCK is hashed as empty without reopening it. Timestamps and
  inode numbers are not hashed. This is physical integrity, **not** a state
  root; compaction or dropping files changes it.
- Both sides must open every [required replay store](../../internal/checkpoint/handoff.go)
  as LevelDB, even for empty tables. Both tips, the retained signed parent,
  both witness signatures, complete candidate ranges, active schedules,
  fee counters and tip indices/rings are checked. H−1 supplies the child's
  effective witness key, scheduled slot, transaction permissions, TAPOS and
  prior txID absence. H−2 permissions are **not** independently rebuilt.
- Optional `-out` must be new and outside the capture. Only after reopening
  both content-addressed probe files and reproducing the checks does the
  tool publish `handoff.json`. A nonzero exit or a directory without this
  marker is not a handoff. Never reuse failed output directories.
- **`PROBES_OK`:** confirms the pinned observed reads and admission checks
  only, not the presence of physical tables. A recorded missing key is
  distinct from an omitted key. Missing witness or required asset ranges
  fail. Keep these files private: they contain native data, not just hashes.

With trace pins, `HANDOFF_OK` also requires rechecking the trace against
the child body, reported slots in both states, and the pinned summary.
`PROBES_OK` does **not** repeat this or export the trace. Neither status
certifies the sample-selection criteria, execution equivalence, complete
VM writes or per-payer fees. Probe reads are **not full replay inputs**.

## Reproducible fixture bundle

For a **new** predeclared mainnet target, keep two parts together: the
original sealed `frozen/` (never copied into the fixture or Git) and one
private bundle per target. Each build and verification locks, opens and
checksums **both full databases** again. Budget for that I/O. No Java,
network, Go execution results or probe read sets are used in this step.
Use the same reviewed binary for both runs. This is not a way to relabel
the [immutable historical sample](../../README.md#pinning-a-different-mainnet-checkpoint-target).

Stage these five nonempty read-only regular files (no symlinks or hard
links) in `/private/inputs`. Preserve the independent originals:

| File | Required input |
| --- | --- |
| `handoff.json` | Exact `HANDOFF_OK` report with `javaTrace` from the trusted [handoff](#offline-handoff) above. Its embedded plan includes source, signer, executable, JAR, config and trace pins. |
| `trace.json` | Original child sidecar, ≤64 MiB. Never reconstruct it from the HTTP archive or Go execution. |
| `receipts.json` | Raw, uncompressed HTTP transaction-info array in signed order, ≤32 MiB. Keep whitespace and omitted fields. |
| `scan.json` | Pre-execution record of the **entire** declared solid interval, ≤32 MiB. See below. |
| `recipe.json` | Independently reviewed selection and input pins. Deliver its SHA-256 by a separate trusted channel. |

The following examples show the **synthetic test shape only**. Replace the
placeholders and example counts/heights. Use lowercase hex; encode the two
control files exactly as `json.MarshalIndent(v, "", "  ")` plus one LF,
in the field order shown (map keys sorted, without duplicate or extra keys).
The recipe and handoff each have a 1 MiB limit. All pins cover exact bytes.

`scan.json` has one row per height in ascending inclusive order. Use
positive counts for observed types and VM outcomes, `{}` for none. Each
row must connect to its predecessor. The tool applies the same fixed rule
to reject an earlier candidate and rederives the selected row from the
signed body and receipts. An operator must still independently review
the interval registration, earlier counts, provenance and solid height.

```json
{
  "schemaVersion": 1,
  "network": "mainnet",
  "sourceID": "<source block ID>",
  "ruleSHA256": "ff82633a5d3dd0b09d985ee4476ea74e6ac7a1ee19f96c765fb74fedbe17f118",
  "rows": [
    {
      "number": 3,
      "blockID": "<child block ID>",
      "parentID": "<parent block ID>",
      "contractTypes": {
        "DelegateResourceContract": 1,
        "TransferAssetContract": 1,
        "TransferContract": 345,
        "TriggerSmartContract": 208,
        "UnDelegateResourceContract": 1
      },
      "multisigned": 556,
      "outcomes": {
        "REVERT": 1,
        "SUCCESS": 207
      }
    }
  ]
}
```

`recipe.json` for this single-height example (S = H−1):

```json
{
  "schemaVersion": 1,
  "parentID": "<parent block ID>",
  "childID": "<child block ID>",
  "handoffSHA256": "<trusted handoff.json SHA-256>",
  "receiptArchiveSHA256": "<raw receipts.json SHA-256>",
  "selection": {
    "sourceHeight": 2,
    "fromHeight": 3,
    "throughHeight": 3,
    "solidThrough": 4,
    "firstEligibleID": "<child block ID>",
    "scanSHA256": "<scan.json SHA-256>"
  }
}
```

```sh
# Disconnected host; both output paths must be new and outside the inputs.
bin/checkpoint-capture -bundle /private/inputs -handoff /received/frozen \
  -expect-sha256 "$TRUSTED_RECIPE_SHA256" -out /private/case-a -timeout 12h
# No need to retain the first input directory for the repeat. The native
# pair IS required. Generated fixtures, capsules and manifests are not seeds.
bin/checkpoint-capture -bundle /private/case-a -handoff /received/frozen \
  -expect-sha256 "$TRUSTED_RECIPE_SHA256" -out /private/case-b -timeout 12h
diff -r /private/case-a /private/case-b

# After separate review, on the receiver: pin bundle.json, NOT recipe.json
# or target.json. Rebuild in memory and compare every byte, without writes.
bin/checkpoint-capture -verify-bundle /private/case-b -handoff /received/frozen \
  -expect-sha256 "$TRUSTED_BUNDLE_SHA256" -timeout 12h
```

- `BUNDLED`: the five input files plus canonical `plan.json`, exact
  `native-manifest.json`, signed `parent.pb` and `child.pb` from the locked
  tips, `block.json`, deterministic `block.receipts.json.gz` and `target.json`.
  The thirteenth file, `bundle.json`, binds the other twelve by size and
  SHA-256, both database checksums and the target and recipe pins. A
  failed run, writable directory or missing marker is not a sealed bundle.
- `BUNDLE_VERIFIED`: the pinned manifest, rechecked handoff, exact file set
  and bytes all match. The standard target loader must also reopen the
  fixture. HTTP/Java identities, returns, logs, fees and reported resource
  values must agree. Only committed post-values supplement storage; `{}`
  means a verified trace reported no writes, not unknown. Omitted HTTP
  Energy totals/penalties are **never filled in**, even when traced.
- Neither status is a replay verdict. Use the [strict bundle comparison](../../README.md#strict-bundle-comparison)
  with independently reviewed **bundle** and **target** pins and the
  original frozen pair. Do not write into the bundle. Verification runs
  again before execution; a saved receipt or exported probes cannot replace it.

## Receiver-side scan review

For a new target, recheck the original selection as part of the **same**
read-only bundle verification. The basic `-verify-bundle` command above
checks the submitted scan and the selected row but cannot reconstruct
the other rows without the raw archive. Supply all three extra flags:

```sh
timeout -k 5 43300 bin/checkpoint-capture \
  -verify-bundle /received/case-b -handoff /received/frozen \
  -expect-sha256 "$TRUSTED_BUNDLE_SHA256" \
  -verify-scan /received/scan-a -scan-archive /received/interval \
  -scan-report-sha256 "$TRUSTED_SCAN_REPORT_SHA256" -timeout 12h
```

- `-verify-scan` names the sealed directory containing exactly `report.json`
  and `scan.json` from `-scan`. Pin **report.json**, not the row-only
  `scan.json` or the strict replay report. The independently approved report
  commits to the original registration and solid-record digests.
- `-scan-archive` names the [original interval](#offline-interval-scan),
  including both bridge segments. Keep all inputs immutable for the full
  run. The receiver recomputes both scan files in memory and requires exact
  bytes, including the commitment to unselected block and receipt inputs.
  Only an original `CANDIDATE` may be bound. No `-out`, `-execute` or
  new candidate selection is allowed.
- The registered source, parent and child (including timestamps), entire
  recipe selection, scan rows and exact HTTP receipt bytes must match.
  The verifier checks the transaction count, **every ordered txID**, root
  and signed capsule SHA-256 against the child read from the locked cold
  database, not just `child.pb`. The block ID alone omits the witness
  signature. Both scan files are checked again after native verification.
  If the frozen manifest carries a capture precheck, it must also agree
  with this independent review, including unselected bridge inputs.
  A capture precheck alone never produces `SCAN_VERIFIED`.
- Require exit 0, `status=BUNDLE_VERIFIED` **and** `scan.status=SCAN_VERIFIED`
  in stdout. Retain the receipt alongside the separately reviewed pins.
  Missing scan inputs yield `BLOCKED` (2); conflicting evidence yields
  `FAIL` (1). Neither a plain bundle receipt nor a saved scan receipt is
  accepted as a fresh review. The [strict gate](../../README.md#strict-bundle-comparison)
  accepts the same three inputs as `--scan-dir`, `--scan-archive` and
  `--scan-report-sha256` and records the proof in its comparison evidence.

This establishes consistency, not the independence of the archive, actual
finality, execution by the declared Java source or mainnet sign-off.

`make test-checkpoint-capture` uses cached Go dependencies, Python 3 and
temporary native stores. It compares two builds and a read-only rebuild,
checks the independent Python target reader and exercises tampered inputs.
The signed test transactions and simulated trace are **not mainnet evidence**.
