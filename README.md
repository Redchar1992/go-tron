# go-tron

A **Go implementation of a TRON full node**, protocol-compatible with the canonical Java node ([`tronprotocol/java-tron`](https://github.com/tronprotocol/java-tron)) — a client-diversity effort for the TRON network.

> **Status:** block #86495208 has a reproducible **scoped** mainnet sign-off: all 556
> transactions reproduce the block root and match the ordered receipt archive. The Manager replays **72 of 208
> contract transactions** in block order: 70 successful USDT transfers, one approval and one zero-budget failure.
> 140 balance writes and one allowance write match independent historical evidence;
> Go and pinned java-tron agree on all 71 measured VM energy totals. All 121 observed Manager storage words are supplied.
> Separately, [approval 131](SCOPE.md#a-separate-bounded-replay-of-approval-131) matches the v37 JVM and mainnet
> receipt under a stake-only lower bound derived from two published internal-action indexes. This is a separate
> VM outcome, not an additional ordered Manager execution or an archive-backed whole-block sign-off.
> All 556 transactions also reconcile to independent native balance operations (107,149,400 SUN
> in fees). Of those, 527 fee splits are uniquely identifiable and 29 are not. This is **not**
> full historical execution or proof of who supplied the resource units; see [scope](SCOPE.md).
> The first persistence slice is available too: a clean `Node.Stop`
> flushes applied state and the canonical head, and a subsequent start restores both. Live
> Manager processing now charges account bandwidth (free/staked/recovery/burn) and the native
> TRX/TRC10 transfer paths, with receipt callbacks. This is **not yet a usable full node**;
> crash-atomic solidification, the remaining fee/contract surface, java-tron wire/API parity,
> and full DPoS/Witness production parity remain. A guarded shadow/Witness bring-up slice is
> now available, but it is not a claim of public-network readiness.

### Replaying from an actual parent state

The mixed fixture's 72-call diagnostic is not a full-state run. Supply a trusted,
**consolidated immutable java-tron LevelDB** at **#86495207** to run all 556 signed
transactions, in order, with normal fees and no balance provisioning. These are paths
to offline copies, **not** a running node's data directory:

```sh
go run ./cmd/gotron --contract-replay test/differential/testdata/contract_block.json \
  --contract-checkpoint /snapshots/86495207/database \
  --contract-post-checkpoint /snapshots/86495208/database \
  --contract-export-readset /tmp/tron-readsets
```

Strict replay checks the producer's turn against the parent's native
`witness_schedule/active_witnesses`, the signature against the effective witness
permission, and every signed TAPOS reference against the native `recent-block`
table. The 27-seat rotation independently inferred from earlier mainnet headers
is compared with the parent row, never used to replace it.
For a received block with an empty pool, the strict path checks **all transaction
signatures against the parent** before any fee, history or inclusion write.
See [transaction permissions](SCOPE.md#parent-transaction-permissions).
Before transaction zero the strict path uses the native installation marker to
gate the [TIP-2935 parent-ID write](SCOPE.md#tip-2935-system-history-before-transaction-zero).
For this target a separate 8,192-header proof checks the overwritten ID and both
8,191-word windows. It **never fills missing storage**.
Before charging each transaction the strict replay checks the native `trans` table for its raw-data hash.
Included transactions (even VM failures) post their block height. The optional child also checks
all inclusion rows and the ordered `recent-transaction` ring capsule, not just VM receipts.
At block end the strict path settles producer and top-127 standby rewards from the
native witness, account and delegation stores, then updates production, missed slots
and the solid height. It checks the recent production window against linked headers.
The optional second snapshot compares the Go-observed read/write set, including the
complete candidate range in both directions.
The optional export is outside both inputs and contains only native rows actually read,
including explicit absences, requested asset prefixes, the complete witness range
when scanned, and header evidence. Point-only exports cannot stand in for a range.
To repeat without shipping a multi-terabyte database, use the two
`<sha256>.readset.json.gz` paths printed in the report in place of the directories.
A missing key in a portable set is an error, not a zero. Current/head data cannot stand
in for a parent simply because its block index still contains the old header. See
[scope and evidence limits](SCOPE.md#strict-native-checkpoint-replay).

### Checking a mainnet #86495208 handoff

The opt-in gate requires **both** the exact parent and an independently produced
java-tron child. Each input may be an immutable LevelDB directory or a complete
portable read set. Use a **new** output directory outside both sources, with an
existing parent. Go dependencies must be cached; the gate builds with `GOPROXY=off`.

```sh
export PARENT=/snapshots/86495207/database CHILD=/snapshots/86495208/database
export OUT=/tmp/gotron-86495208-first-run
make contract-checkpoint-preflight
# Set JAVA_TRON_REVISION and CHECKPOINT_EXPORTER_REVISION from the operator's
# records before sign-off. Strict replay includes its own preflight.
make contract-signoff-strict
```

- `PREFLIGHT_OK` checks necessary inputs, **not execution**. The native
  `--contract-preflight` mode checks the tips, producer, permissions, TAPOS,
  transaction index and ring, fee counter inputs and full witness scans. For
  LevelDB, the digest covers only the rows probed, not the entire backup.
- The strict target accepts no saved report. After preflight it writes
  `target.json`, `preflight.json`, `report.json`, `stderr.log` and `verdict.json` in `OUT`,
  checks the fresh replay and reopens both exports under `inputs/`. Missing
  inputs or outstanding evidence produce `BLOCKED`; invalid inputs, replay
  errors or mismatches produce `FAIL`. Both are nonzero. Read the JSON status
  on stdout, not Make's generic error code. A rejected preflight creates no OUT.
- **Current evidence still blocks whole-block acceptance**: 74 VM write sets
  are unknown and seven failed calls lack both total and penalty measurements.
  Even matching counts cannot clear these 88 field gaps. A future machine
  `PASS` does not authenticate the operator, verify untouched state or replace a
  second independent replay. `make contract-signoff` remains an offline regression
  suite, including the gate's negative controls, not a whole-block result.

### Pinning a different mainnet checkpoint target

With no target, fixture or bundle overrides, the gate uses the
[immutable #86495208 manifest](test/differential/testdata/contract_block.target.json).
It still requires that block's historical header, rotation, production, hash
history, resource clocks, permission counts and fee deltas. A new target
cannot change the old verdict. To reproduce the archived manifest offline
without opening any state or running transactions:

```sh
( set -o pipefail; timeout -k 3 180 make contract-checkpoint-target |
    cmp - test/differential/testdata/contract_block.target.json )
```

For another target, **before Go execution**, predeclare the scan interval
and take its first eligible solid block above the source tip. The
[fixed rule](internal/replay/checkpoint_target.go) requires at least 556
transactions and 208 VM transactions; TRX, TRC10, delegation, undelegation,
trigger, multisignature, VM success and VM failure must all be represented.
Use the [offline selector](tools/checkpoint-capture/README.md#offline-interval-scan)
to rebuild `scan.json` from signed block capsules and ordered raw HTTP
receipts. It requires separate registration and solid-anchor pins and
checks the full interval even after finding a match. `CANDIDATE` is for
Java capture, not sign-off. Retain both scan files, the original interval
and the independently approved `report.json` pin for capture **and** handoff.
`timeout -k 3 100 make test-checkpoint-scan` runs the archive, synthetic
selection, capture preflight and [read-only handoff review](tools/checkpoint-capture/README.md#receiver-side-scan-review)
controls without network access.

Keep the independent scan record. A new mainnet contract fixture needs the
immediate parent header, signed child, complete ordered body, pinned receipt
archive and storage commitment (`null` is unknown, `{}` is known empty).
Include a `checkpointSelection` object with `sourceHeight`, `fromHeight`,
`throughHeight`, `solidThrough`, `firstEligibleID` and `scanSHA256`.
The interval is inclusive and must already be solid. The digest binds the
declared scan; it does **not** prove finality or independently repeat it.

For a traced native pair, use the [offline bundle procedure](tools/checkpoint-capture/README.md#reproducible-fixture-bundle)
to build and verify the fixture twice. It already produces `block.json`
and `target.json`. For sealed bundles, [use the bundled gate below](#strict-bundle-comparison)
instead of the following standalone commands. Never regenerate a target
inside the bundle.

```sh
# Registration only. Use a fresh private path and retain the exact output bytes.
export CHECKPOINT_FIXTURE=/private/case/block.json
( set -C; timeout -k 3 180 make contract-checkpoint-target > /private/case/target.json )
# After independent review, use the previously trusted pin, not a hash
# computed from the received file at verification time. Set PARENT/CHILD/OUT as above.
export CHECKPOINT_TARGET=/private/case/target.json
export CHECKPOINT_TARGET_SHA256="$TRUSTED_TARGET_SHA256"
timeout -k 5 380 make contract-checkpoint-preflight
timeout -k 5 1200 make contract-signoff-strict
```

The three overrides are all-or-none (Python flags: `--fixture`, `--target`,
`--target-sha256`). The [gate](test/differential/checkpoint_target.py)
checks the external SHA-256, fixture and receipt bindings. Preflight, replay
and reopening both exports pass **the same pin** to gotron. Each invocation
reconstructs the target from the bytes it actually uses, including the
Merkle root, block and parent IDs, full ordered txIDs, transaction types,
signature and outcome counts, and the recent-transaction ring digest.
Diagnostic scope never reduces the denominator. A mismatch fails, with
no automatic target replacement.

Standalone registration checks the wire format, not parent permissions
or trace provenance. A standalone `mainnet-v1` result cannot earn `PASS`.

### Strict bundle comparison

Use independent **bundle.json** and **target.json** pins for the same
predeclared target. The gate derives both paths from `CHECKPOINT_BUNDLE`.
If `CHECKPOINT_FIXTURE` or `CHECKPOINT_TARGET` is also set, it must name
the corresponding file in that directory. A recipe-bound fixture cannot
fall back to the standalone gate.

```sh
# On an isolated host with cached Go dependencies and Python 3.9+.
export CHECKPOINT_BUNDLE=/private/case-a
export CHECKPOINT_BUNDLE_SHA256="$TRUSTED_BUNDLE_SHA256"
export CHECKPOINT_TARGET_SHA256="$TRUSTED_TARGET_SHA256"
# Review the original selection as well as the sealed bundle:
export CHECKPOINT_SCAN_DIR=/received/scan-a
export CHECKPOINT_SCAN_ARCHIVE=/received/interval
export CHECKPOINT_SCAN_REPORT_SHA256="$TRUSTED_SCAN_REPORT_SHA256"
export PARENT=/received/frozen/parent CHILD=/received/frozen/child
export OUT=/private/strict-001  # new, outside all inputs
# Supply JAVA_TRON_REVISION and CHECKPOINT_EXPORTER_REVISION from operator records.
timeout -k 5 47000 make contract-signoff-strict
```

1. The [input gate](test/differential/checkpoint_bundle.py) builds the
   verifier and runs `-verify-bundle` against both cold LevelDB trees
   **before** preflight. With the three scan inputs above, the same process
   rescans the full archive and binds the selection to the observed native
   child and exact HTTP bytes. Expect `bundle.scan.status=SCAN_VERIFIED` in
   preflight and verdict evidence. Omitting **all three** keeps the older
   bundle-only check, without a scan proof. Partial inputs or a missing
   requested proof cannot silently downgrade. Budget for both the rescan
   and a full checksum pass (12 h combined limit).
   Keep the host and inputs immutable throughout. Directory identity
   checks between processes are not a substitute for a cold mount.
2. On successful preflight, `OUT/bundle.json` and `preflight.json` bind
   the target, verified inputs and executables. `report.json` contains
   Go observations from applied receipts. [`diff.json`](test/differential/checkpoint_diff.py)
   compares signed positions, outcomes, return data, logs, before/after
   storage words, energy split, bandwidth, payers and fees. It preserves
   HTTP omissions even when Java measured those values. A rejected block
   gets no credit for a prefix. A block-level failure has no invented txID.
3. After a clean first comparison, the same binary runs again in
   `OUT/repeat/` using **only the newly exported parent/child read sets**
   as state. The gate reopens both pairs, compares the ordered per-tx
   results and key-set digest, and requires identical reports apart from
   read-set directories. `verdict.json` records the first difference,
   denominators, hashes and `repeatMatched`. Review `stderr.log` on failure.

**Evidence boundary:** Differences or failed execution yield `FAIL`.
Even matching synthetic controls and repeat reports cannot authenticate
the actual source, selection or finality. New targets remain `BLOCKED`
pending independent real capture and review; the original archive is unchanged.

Run `GOMAXPROCS=2 GOMEMLIMIT=512MiB timeout -k 5 235 make test-checkpoint-diff`
offline. The [signed synthetic block](tools/checkpoint-capture/bundle_control_test.go)
uses real LevelDB stores and Go execution, but **simulated** Java and HTTP
evidence. The [controls](tools/checkpoint-capture/bundle_execution_test.go)
require all 556 bills, 208 VM calls, settlement and the observed child keys
to match on both native and read-set runs (`BLOCKED`, exit 2). Omitting the
fee-pool property must reject the block before any transaction is credited.
Changing only the native receiver balance by 1 SUN must fail after all
receipts match. Neither failure may start the repeat.

### Finding a mainnet snapshot for an independent Java replay

If the historical parent is unavailable, prepare a **separate** recent mainnet
case. Do not reuse its state for #86495208. An older backup can seed a forward
replay of the original case only if its actual state tip is at or before #86495207.

```sh
# Offline controls:
make test-snapshot-manifest
# Opt in to metadata requests; use a new directory for each observation.
export SNAPSHOT_DIR="$PWD/.cache/snapshot-manifests/mainnet-example"
make capture-snapshot-manifest
# Rebuild and compare against the recorded manifest, without network access.
make snapshot-manifest
```

The [inventory tool](test/differential/capture_snapshot_manifest.py) checks
the [documented mainnet LevelDB mirrors](https://developers.tron.network/docs/main-net-database-snapshots)
only. It inspects at most two recent dated directories per mirror, preferring
Lite. It reads directory listings and checksum files, uses **HEAD only** for
archives, and never downloads a database or starts a node. If `SNAPSHOT_DIR`
is omitted, capture creates a new local directory and prints its path.

`capture.json` records the observations; `manifest.json` binds them by SHA-256
and lists candidate URLs, compressed sizes, expected MD5s and per-source errors.
Only `CANDIDATES` exits successfully. `PARTIAL` retains usable entries plus
errors; `BLOCKED` means missing observations or no candidates; `FAIL` includes
replay mismatches. Public HTTP and a same-mirror checksum cannot establish
authenticity. Verify provenance and the actual archive separately before use.
Neither a backup date nor a historical block index proves the stored state
height. The existing strict gate stays pinned to its original block.

### Stopping and freezing a Java replay

Use the [checkpoint capture runbook](tools/checkpoint-capture/README.md)
on a **dedicated offline copy**, never a running node's data directory.
`make test-checkpoint-capture` runs offline controls. To read the native
state tip without starting Java or writing files:

```sh
go run ./tools/checkpoint-capture -inspect -source /snapshots/cold/database
```

The tool defaults to a dry run. For a new target, [capture preflight](tools/checkpoint-capture/README.md#capture-preflight)
requires `-verify-scan`, `-scan-archive` and `-scan-report-sha256` on
both dry run and execution. It rejects a wrong source or target before any
copy or JVM launch. `SCAN_PRECHECKED` is not the receiver's `SCAN_VERIFIED`.
Only explicit `-execute` on isolated Linux x86-64 can launch Java.
`FROZEN` records two sealed databases and their
physical checksums. The [offline handoff](tools/checkpoint-capture/README.md#offline-handoff)
checks an independently pinned manifest, both signatures, replay stores,
witnesses, permissions, TAPOS and transaction indices. `HANDOFF_OK` and
`PROBES_OK` are **input checks**, not execution or block acceptance.

For an opt-in [Java transaction trace](tools/jtron-oracle/trace/README.md),
pin the instrumented build before running H. Both dry run and execution
reject a trace revision that cannot cover H's signed header version before
starting Java. Freeze and handoff recheck the native version and compare
the sidecar against the ordered block and reported storage
endpoints. `make test-java-trace` runs the offline JDK/Go wire controls;
set `GOTRON_TRACE_V37_ROOT` to the absolute path of the [clean v37 checkout](tools/jtron-oracle/trace/README.md#verify-the-v37-source)
to check the pinned patch as well. Neither check builds or runs a FullNode.
Probe verification cannot substitute for a trace.

## What this is (and isn't)

- **Is:** a second TRON node implementation whose north star is *bit-for-bit consensus equivalence* with java-tron — same DPoS, same TVM execution & energy metering, same state roots — verified by differential replay against mainnet.
- **Isn't:** a client SDK. For signing/constructing/querying from Go, use [`fbsobreira/gotron-sdk`](https://github.com/fbsobreira/gotron-sdk). go-tron *reuses* that SDK's proto/address/crypto primitives but rebuilds execution, consensus, storage and P2P.

## Why Go

`go-libp2p` is first-class (java-tron uses a JVM port), goroutines fit the sync/production pipelines, a single static binary simplifies ops, and Pebble gives a pure-Go storage engine (no cgo).

## Layout

```
cmd/gotron      node entrypoint
cmd/toolkit     DB/keystore maintenance
internal/       types, crypto, address, db, state, actuator, tvm, consensus, node, p2p, api, ...
test/           differential replay harness + vectors
```

## Verified slice: 72 ordered transactions in a real mainnet contract block

The first acceptance slice is kept offline and reproducible:

```sh
make contract-signoff
# Machine-readable report for this or another fixture; no network or node services:
go run ./cmd/gotron --contract-replay test/differential/testdata/contract_block.json
```

`test/differential/testdata/contract_block.json` contains the complete transaction list for a
mainnet block. The test recomputes every transaction Merkle leaf (including modern transaction
`ret` fields), checks the block id and transaction root, links the block to its captured parent
header (rehashing it independently), and binds 556 archived receipts to the same transaction
order. Its 556 signed TAPOS references match 27 historical rows reconstructed from 1,129
linked and rehashed headers. Both Go and the v37 JVM verify the raw-header signature
against the declared producer; this alone does not prove its historical permission or
schedule. Both implementations also recover the same 563 transaction signing keys;
that does not establish historical account authorization. Three separate owner
checks (110, 125 and 131) use bounded account histories, **not** native parent rows.
The block contains **201 successful and 7 out-of-energy VM receipts**; those are
on-chain outcomes, not 208 local executions. The Manager executes 72 signed calls against one
evolving state. In addition to indices 1/5/6/54/97/110/125, two callers make
[29 interleaved transfers](SCOPE.md#two-repeated-callers-29-ordered-transfers),
seven more make [17 transfers](SCOPE.md#seven-high-activity-callers-17-ordered-transfers),
one makes [seven two-signature transfers](SCOPE.md#one-payer-with-seven-two-signature-transfers),
and [12 other senders](SCOPE.md#twelve-independent-single-action-senders) make one transfer each.
Each caller can pay its entire sequence even after charging full bandwidth,
applicable multi-signature fees and VM energy to liquid TRX. Six holder ledgers reconcile 140 balance writes; the
allowance at 110 follows from signed intent and history since activation.
Returns, logs and base energy match the 71 successful receipts. Two other transactions
calibrate the dynamic penalty. Go and pinned java-tron reproduce 38 transfers costing
64,285 Energy, 32 costing 130,285 and the approval costing 99,764.
This fixture rejects a missing storage word even if its value was zero. The 121 observed
words are reconstructed historical inputs, not a raw parent checkpoint or a payer bill.

A separate [conditional replay of 62 sweeps](SCOPE.md#shared-recipient-sweeps-conditional-only)
checks 124 more ordered USDT writes in Go and the pinned JVM. Each caller received an
Energy delegation seven blocks earlier, but gross capacity does not prove how much
was left. A [28,800-block recovery check](SCOPE.md#energy-recovery-before-the-sweeps)
binds earlier charges and recalls and tests two possible stake histories. They
give different remaining usage for the same payer. **72/208** remains the
ordinary scope. The strict checkpoint input now
pins the storage expectations for all 208 VM positions (265 words, one explicitly
empty delta, 74 unknown deltas). An expectation is not a verified state transition.

Two **earlier** signed transactions check the USDT code and administrative state used by this
replay. Go and the pinned JVM reproduce the original deployment at **3,067,729 energy**
(129,929 for the constructor plus 200 per returned byte) and the ownership transfer at
**7,836 energy**. Both energy burns match independent native balance traces. These are not
additional executions in the target block.

Of seven `OUT_OF_ENERGY` transfers, only **#125** now has an independently bounded
zero budget: its caller had 38 SUN at 100 SUN/Energy, and two later solid account views
plus a complete confirmed, signed owner history exclude usable Energy principal at the call.
It faults at the first `PUSH1`, before reading storage. The other six failures are conditional
on unverified stake and are not execution matches. The failed receipt does not measure base
energy or the dynamic penalty; omitted fields are not explicit zeroes.

The Java cross-check is intentionally gated because it starts Gradle/JDK tooling:

```sh
make oracle-contract-block  # clean compatibility reference
make oracle-target-v37 JAVA_TRON_V37_ROOT=/path/to/clean/GreatVoyage-v4.8.2.2  # actual block version
```

The exact signed-off and deferred dimensions are recorded in [`SCOPE.md`](SCOPE.md); this
ledger is the boundary for milestone 1 and does not claim full-node readiness.

## Incremental slice: clean restart persistence

The node persists two internal markers in the configured KV store: the genesis identity
(`meta/chain/root`) and the latest cleanly persisted canonical head (`meta/chain/head`). Live
accepted blocks are first written to a durable journal (`meta/chain/journal/`). On a clean stop,
the open revoking sessions, head marker, and journal compaction share one Pebble batch; accepted
block bodies are retained separately by content id. After an unclean close, startup replays
journaled blocks above the last clean head before services bind; after a clean restart, the
canonical ancestry through the durable head is rebuilt for historical block/API lookups.
The configured genesis is checked against the root marker and the recovered head is seeded into
`Manager` so state reads and the next block continue from the same tip.

This is a bounded crash-recovery journal plus retained canonical block index, not a claim of
long-term solidification or arbitrary mid-write filesystem recovery: live fork sessions remain
in memory until journal replay, and a corrupted journal or canonical ancestry fails startup
rather than being silently ignored. The acceptance tests are:

```sh
go test ./internal/node -run TestNodePersistsAppliedHeadAndStateAcrossRestart -count=1
go test ./internal/node -run TestNodeRecoversJournaledBlockAfterUncleanClose -count=1
```

The mainnet check also covers the 95 Stake 2.0 grants and 64 recalls in the pinned block:
Go and the reference JVM compare the raw account, delegation and index writes under controlled
stocks. Two later solid-node observations independently corroborate five exact block-close
receiver clocks, not the historical balances or the other clocks. See the [delegation evidence](SCOPE.md#stake-20-delegation-real-receiver-clocks-and-controlled-state-transitions).

## Incremental slice: live bandwidth and high-frequency transfers

`Manager` defaults to fee accounting for live nodes. It reads `FREE_NET_LIMIT`, `TOTAL_NET_LIMIT`,
`TOTAL_NET_WEIGHT`, and `TRANSACTION_FEE` from the property store, decays each account's 24-hour
free/staked usage, and charges bandwidth before actuator/VM admission in the same revoking session.
With the TVM proposal enabled, the billable size includes every signature, excludes committed
results and reserves 64 result bytes. For ordinary transactions the entire bill must fit one
source (stake, then free); otherwise all bytes burn at the dynamic rate. A new account uses
weighted stake or the fixed `CREATE_ACCOUNT_FEE` bandwidth burn, plus the independent
`CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT` activation charge. Native account-name updates are also applied
through the same revoking actuator path. For a TRC10 transfer to an existing account, the
issuer pays only if the entire bill fits the asset-wide quota, the holder's asset quota,
and the issuer's staked bandwidth. Otherwise the ordinary payer path applies. No sponsor
counters are committed on fallback or rejected transactions. The fee-receipt callback exposes size,
free/staked usage, net fee, and total native fee. Diagnostic replay explicitly disables this
path because historical resource windows are not part of the fixture; the separate bandwidth
audit checks signed inputs, historical prices and native debits without inventing resource stocks.

Acceptance tests:

```sh
go test ./internal/node -run 'TestManager(Charges|FallsBackToFullFree|RejectsInsufficient)' -count=1
go test ./internal/node -run TestManagerChargesAccountCreateContractFee -count=1
go test ./internal/actuator -run 'Test(TransferAsset|AccountCreate|AccountUpdate)' -count=1
```

## Incremental slice: bounded peer sync and read API

For Nile, use the [offline network identity check](configs/nile.md):
`go run ./cmd/gotron --check-network -c configs/nile.example.json`.
The profile does not start a node or enable live sync.

Full-node mode now binds a real TCP listener and can exchange an ancestor-first block batch
with configured `net.peers`. The length-framed `GTS1` protocol validates version, frame size,
block protobufs, and routes received blocks through the normal Manager fork/fee path. Signed
transactions in the bounded local pool are relayed after the hello handshake and on new local
admission, then can be included by the guarded Witness producer. This is an interoperability bootstrap—not a
java-tron libp2p wire claim—and is bounded to the retained Khaos window until solidification
provides an archive-backed sync source.

The HTTP listener exposes `/healthz`, `/wallet/getnowblock`, `/wallet/getblockbynum`,
`/wallet/getblockbyid`, retained `/wallet/gettransactionbyid` and
`/wallet/gettransactioninfobyid`, `/wallet/getaccount`, `/wallet/getaccountresource`,
`/wallet/getchainparameters`, `/wallet/getnodeinfo`,
`/wallet/getshadowstatus`, and signed `/wallet/broadcasttransaction`; optional JSON-RPC exposes
`web3_clientVersion`, `net_version`, `eth_chainId`, `eth_blockNumber`, `eth_getBalance`,
retained `eth_getBlockByNumber`/`eth_getBlockByHash` and transaction hash lookups, and
`eth_sendRawTransaction`. The protobuf gRPC listener exposes the high-value
`protocol.Wallet`/`WalletSolidity` reads (`GetNowBlock`, retained block-by-number/id,
`GetTransactionById`, `GetTransactionInfoById`, `GetAccount`), `GetNodeInfo`, and
`BroadcastTransaction`; generated-client compatibility is verified, while the remaining Wallet
method matrix and java-tron transport parity remain pending. Transaction lookup is bounded by
the retained canonical Khaos window until a durable solidification index is added. The acceptance
tests are:

```sh
go test ./internal/p2p -run TestBlockSyncAcrossPeers -count=1
go test ./internal/api -run 'Test(Wallet|JSONRPC|Server)' -count=1
go test ./internal/api -run TestGRPCWalletReadAndBroadcast -count=1
go test ./internal/p2p -run 'TestSignedTransactionRelay' -count=1
```

Both `/wallet/getaccountresource` and `/wallet/getchainparameters` accept GET and
POST and read the local ledger at one head. For an account lookup, pass
`address` in the GET query or POST a JSON object with a hex address. For a
Base58Check address, include `visible=true` in the query or `"visible":true`
in the JSON object. An unactivated address returns `{}`.

See [mainnet log rotation](deploy/README.md) for the sync log policy and setup.

### Checking balances with a Lite snapshot

During block execution, each native TRX and TRC10 transfer checks the sender
and recipient balances read back from the revocable state. The check uses
balances after transaction fees and the amount in the signed transfer. A
wrong debit or credit rejects the entire block, including with
`--warn-vm-mismatch`. No older blocks, second database, or external calls
are needed for this check.

To spot-check previously accumulated TRX drift, add
`--lite-balance-url "$BALANCE_HISTORY_ORIGIN"` to a live sync command.
Use a trusted HTTP(S) origin on the same network that records
[historical balances](https://developers.tron.network/reference/getaccountbalance).
Prefer HTTPS or a private connection. This is off by default. Every 30
seconds the node selects one native TRX recipient from the latest solid
block, reads its balance at that block, then releases the chain lock before
sending the public address, height and full block ID to the reference.
It skips previously compared blocks.

- `lite balance mismatch` reports both amounts in SUN. Investigate the
  indicated account at the logged block ID. Remote data never changes
  local state or block acceptance.
- `lite balance unverified` means that the sample provided no comparison.
  This includes missing history, a different block ID or height, a zero
  reference balance, unavailable state and blocks without TRX transfers.
- `lite balance sample matched` covers one account at one block. Neither
  check certifies the imported snapshot, contract storage, TRC20 balances,
  resource accounting or all other chain state.

## Incremental slice: guarded shadow and Witness bring-up

Witness mode now has an explicit safety boundary. Set `witness.address` and either provide a
32-byte secp256k1 key through `witness.privateKeyEnv` (the node signs and verifies
`[r||s||recovery-id]` block signatures) or set `witness.allowUnsigned=true` for an isolated
private-network bring-up. Unsigned production is rejected by default; never enable it on a
public network. The scheduler currently produces empty blocks, enforces parent/number/time/
witness rules, and can rank a top-27 witness set with `witness.enforceSchedule=true`. The
active ranking is refreshed after maintenance so a long-running private node does not stay
pinned to its genesis snapshot. Transaction-pool policy, HSM/KMS custody, and java-tron wire
signing policy remain open.

Set `shadow.enable=true` to retain bounded oracle/local comparisons. Feed an archive or
java-tron block with `Node.ObserveShadow`; `/wallet/getshadowstatus` exposes detached recent
reports and cumulative mismatches. Shadow observation never mutates canonical state, and an
enabled monitor without an oracle feed is not evidence of equivalence.

Focused acceptance tests:

```sh
go test ./internal/crypto -run TestBlockSigner -count=1
go test ./internal/consensus -run 'Test(Producer|Shadow)' -count=1
go test ./internal/node -run 'Test(Witness|NodeShadow)' -count=1
```

To capture another block (network access required):

```sh
python3 test/differential/capture_contract_block.py --block <height> --tx-id <txid> \
  --prestate <archive-prestate.json>
```

The capture script preserves the block's transaction `ret` entries so the offline root check is
canonical. A historical `PreState` is intentionally an explicit input: current-state RPC data
cannot prove a mid-chain execution equivalence.

For an archive JSON-RPC endpoint, capture parent-height code/storage with:

```sh
python3 test/differential/capture_archive_prestate.py --rpc <archive-jsonrpc> \
  --block <parent-height> --block-id <parent-id> --address <41-address> \
  --slot <41-address>:<32-byte-slot> --output prestate.json
```

The slot list and the separate `ChainState` resource snapshot are intentional: a generic archive
RPC cannot infer every TVM storage read or historical staking/resource field safely.

## License

TBD.
