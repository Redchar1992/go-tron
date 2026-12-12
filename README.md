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

Full-node mode now binds a real TCP listener and can exchange an ancestor-first block batch
with configured `net.peers`. The length-framed `GTS1` protocol validates version, frame size,
block protobufs, and routes received blocks through the normal Manager fork/fee path. Signed
transactions in the bounded local pool are relayed after the hello handshake and on new local
admission, then can be included by the guarded Witness producer. This is an interoperability bootstrap—not a
java-tron libp2p wire claim—and is bounded to the retained Khaos window until solidification
provides an archive-backed sync source.

The HTTP listener exposes `/healthz`, `/wallet/getnowblock`, `/wallet/getblockbynum`,
`/wallet/getblockbyid`, retained `/wallet/gettransactionbyid` and
`/wallet/gettransactioninfobyid`, `/wallet/getaccount`, `/wallet/getnodeinfo`,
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
