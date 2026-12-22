# jtron-oracle

For per-transaction evidence **during an actual FullNode block session**,
see the separate [opt-in trace overlay and verifier](trace/README.md).
The in-memory oracle below does not generate that evidence.

`jtron-oracle` is the java-tron half of go-tron's differential TVM harness. It executes a
fully specified in-memory world through java-tron's real `Program` and `VM`, then emits the
same normalized `Execution` JSON as `internal/vmoracle`.

The source lives in go-tron, while the Gradle init script compiles it as an additional
isolated Gradle source set in java-tron's `framework` project. This keeps its source unmodified.
The oracle stubs the supplied chain cycle, not the dynamic-energy arithmetic: the pinned VM
and ContractStateCapsule compute charges and committed usage. The mainnet gate verifies the
actual compatibility Git revision (`a79693e4508c05650cc474f23e7f97451d2861ec`) and rejects a dirty checkout.
For block #86495208, `make oracle-target-v37 JAVA_TRON_V37_ROOT=/path/to/java-tron-v37`
also requires the exact clean release `d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071`.
Its top-level transaction table is `prepareAndGetTable(false)`, not the constant-call table.
The v37 common-admission report includes all 556 transaction IDs, payers,
permission IDs and 563 recovered signing addresses in wire order. It compares
keys via the original transaction decoder, not historical weights or thresholds.
The separate `v37-permissions.json` report uses the original
`TransactionCapsule.validateSignature` and `ForkController.pass` with controlled
stores. It compares 556 default-account decisions, 44 boundary cases and three
history-backed owner projections under both duplicate rules. None supplies
a native parent state or counts as additional VM execution.
The common-admission probe also executes Manager.consumeMultiSignFee for
all 556 signed transactions at a controlled post-bandwidth balance, plus
nine balance and signature-count controls. It checks the actual native
receipt, account debit, writes and burn, not a historical balance snapshot.
The 71 successful holdouts, independently bounded first-op fault and 121 physical
storage keys have separate reports under `.cache/contract-signoff/v37-{metering,faults,storage-keys}.json`.
The two metering controls are not holdouts. The storage check verifies key derivation
on controlled values, not native parent data or a full-block sign-off.

The separate `v37-sweeps.json` report compares 62 ordered transfers at two
controlled Energy budgets and tests the exact fault boundary. The compatibility
run writes `mainnet-sweeps.json` (override with `SWEEP_REPORT`). Storage reports
separate 125 conditional sweep keys from the 121 ordinary positions. Gross
grants do not establish net resources; do not add these to ordinary coverage.
The report's `priorRecovery` also compares two controlled stake histories. For
each signed recall, the delegation adapter optionally runs the native
`EnergyProcessor.useEnergy` at the earlier charge slot and returns the account
bytes before executing the recall. Both JVM versions must match Go after the
charge and after the recall. Only the receiver's Energy window carries to the
next round. These historical amounts are inputs, **not** target VM receipts.

## Requirements

- macOS ARM64: JDK 17 (verified with Temurin 17.0.19)
- a local java-tron checkout pinned to `GreatVoyage-v4.8.1.1`
- by default the checkout is expected at `../java-tron`; override with `JAVA_TRON_ROOT`

## Protocol

The process reads newline-delimited JSON from stdin and writes exactly one JSON object per
line to stdout. Diagnostics go to stderr.

Health check:

```json
{"method":"ping"}
```

Execution request:

```json
{"world":{"version":23,"dynamicProps":{"energyFee":100},"block":{},"accounts":{}},"tx":{"type":"TriggerSmartContract"}}
```

The complete schema is defined by `internal/vmoracle.Request`, `World`, `Tx`, and
`Execution`. Hex strings are lowercase and do not include `0x`.

## Run

```bash
tools/jtron-oracle/run.sh
```

The launcher builds only the required java-tron classes, writes a cached runtime classpath,
and then replaces itself with the persistent oracle JVM. Gradle output is sent to stderr so
stdout remains valid NDJSON.

## Mainnet runtime corpus

`test/differential/testdata/mainnet_contracts.json` is an offline snapshot captured from
TronGrid's `wallet/getcontractinfo` endpoint. It contains deployed runtime bytecode, the raw
ABI, and deterministic ABI calldata for USDT plus the USDC implementation/proxy pair. Validate
the fixture without a JVM, or run every vector through both VMs, with:

```bash
go test -run TestMainnetContractCorpusFixture ./internal/vmoracle
make oracle-mainnet
```

Refresh the snapshot (including provenance timestamp, runtime code hash, ABI, and calldata) with
`make capture-mainnet-corpus`. The checked-in fixture keeps the differential suite offline and
reproducible; network access is needed only for an intentional refresh.

The first live-state vertical slice is `test/differential/testdata/mainnet_live_usdt.json`.
`make capture-mainnet-live` reads the latest USDT runtime/storage words and `eth_call` results
from TronGrid, while the offline replay is checked by:

```bash
go test -run TestMainnetLiveUSDTFixture ./internal/vmoracle
make oracle-mainnet-live
```

The live fixture is explicitly tagged with the captured block number/hash. TronGrid's public
`eth_getStorageAt` currently supports `latest`, so historical N-block sign-off still requires an
archive node or a local java-tron state snapshot.

## Determinism contract and v0 boundary

- java-tron is pinned to `GreatVoyage-v4.8.1.1`.
- requests are processed serially by one JVM.
- wall-clock and CPU timeout checks are disabled through java-tron's debug setting.
- block number, timestamp, witness, fork version, bytecode, calldata, balances, and storage
  are request inputs.
- every request receives a fresh in-memory repository; no state crosses request boundaries.
- Trigger calls run the reference `Program`/`VM`. The creation path requires the original
  protobuf transaction (`signedTransaction`), independently derives its address with
  `WalletUtil` and checks its initcode and fee limit. With a fixture repository in place
  of a node store, the pinned `VMActuator.execute` performs the actual code-deposit charge,
  exception handling and commit. Creation reports stored runtime **and** returned bytes.
- The normalized execution budget comes from `VMActuator.getTotalEnergyLimit`, with the
  mainnet parent-height switch, real `RepositoryImpl` stake and window recovery, and (if
  supplied) the contract origin's resource-sharing terms. `ReceiptCapsule.payEnergyBill`
  calculates caller usage, origin usage and SUN burn. Account/burn stores are isolated
  and pre-execution Stake 2.0 window reservations are not written to a real DB. This
  does not establish the historical account snapshots, bandwidth or full-node admission.
