# v37 fee ledger control

This runs the **original** `BandwidthProcessor`, `ResourceProcessor`,
`ReceiptCapsule.payEnergyBill` and `DynamicPropertiesStore` from the release
jar. Only the property KV, stores and surrounding services are test doubles.
It distinguishes ordinary bandwidth, the fixed account-creation bandwidth
charge, energy for success/fault and a rejected charge. No full node starts.
The starting stocks are controls, **not** a historical checkpoint.

Use JDK 17 and the [v4.8.2.2 release](https://github.com/tronprotocol/java-tron/releases/tag/GreatVoyage-v4.8.2.2).
From the repository root set `JAR` to the absolute path of
`FullNode-aarch64.jar` (SHA-256
`82fc2ce15dd7197541d2f9e2ececf4005c0cb30dfb7e190d035d04c57141c201`).
Set `MOCKITO_CP` to the absolute classpath of the oracle's Mockito inline/core
4.11.0, Byte Buddy and agent 1.12.19, and Objenesis 3.3 jars **only**. Do
not include another java-tron build. No credentials or database are needed.

```sh
set -eu
printf '%s  %s\n' 82fc2ce15dd7197541d2f9e2ececf4005c0cb30dfb7e190d035d04c57141c201 "$JAR" | shasum -a 256 -c -
out=$(mktemp -d)
timeout 20 javac -J-Xmx192m -J-XX:ActiveProcessorCount=2 -proc:none -cp "$JAR:$MOCKITO_CP" -d "$out" tools/jtron-oracle/checks/FeeLedgerCheck.java
( cd "$out" && timeout 30 java -Xmx192m -XX:ActiveProcessorCount=2 -cp ".:$JAR:$MOCKITO_CP" FeeLedgerCheck )
```

Expected: `PASS native fee control: burn=113279 ordinary=47 creation=100029 payer=1886794`.
The Go integration and independent mainnet evidence checks run separately:

```sh
timeout 180 env GOMAXPROCS=2 GOMEMLIMIT=512MiB go test -p=1 -timeout=45s -count=1 \
  -run '^Test(NativeFeeLedger.*|ManagerNativeFeeLedger.*|MainnetContractBlock(CheckpointStrictPath|BandwidthEvidence))$' \
  ./internal/node ./internal/replay
```
