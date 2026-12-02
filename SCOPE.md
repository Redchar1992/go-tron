# Contract-block sign-off scope

This ledger describes the first verifiable milestone only. It is intentionally narrower than
"go-tron is a full node".

## Signed off

- Mainnet block `86495208` is reconstructed from all 556 captured transactions.
- The canonical transaction `ret` fields are included in each Merkle leaf; the recomputed
  `txTrieRoot` and block id match the captured values.
- The independently fetched header of parent #86495207 hashes to the target's `parentHash`.
  `Manager.Start` is seeded with that header; no synthetic parent or trusted ID override is used.
  This does not check the parent's body, either witness signature, or earlier consensus history.
- The raw [gettransactioninfobyblocknum](https://developers.tron.network/reference/gettransactioninfobyblocknum)
  response is preserved byte-for-byte in a gzip companion. The loader verifies its SHA-256
  and all 556 transaction IDs, positions, heights and timestamps; for 208 VM transactions it
  also checks the outcome against the block-committed `ret` (201 SUCCESS, 7 OUT_OF_ENERGY).
  An omitted penalty in a failed receipt is not an explicit measured zero. **Receipt coverage is not execution.**
- The Manager/actuator/TVM replays three same-sender USDT transfers in order (indexes 1, 54
  and 97). Result, return, event and base energy match their receipts. All six storage
  writes agree with the independent holder ledger and the pinned java-tron reference.
  Omitting the first transaction makes the next two post-balances diverge, even though the events still match.
- The report lists the **205 other VM transactions** as skipped, not matched. The 348 native
  transactions contribute to the root and receipt identity checks, not the local execution check.

### Held-out VM metering (not a payer bill or an archive snapshot)

Two **different** signed USDT transfers from the same block calibrate the active
[TIP-491](https://github.com/tronprotocol/tips/blob/master/tip-491.md) factor. Both IDs are
recomputed from their raw signed transaction bodies' `raw_data`. TRONSCAN's confirmed
Transfer rows establish a positive recipient balance in one case (13 rows in a 30-minute
window give a nonnegative running lower bound) and zero in the other (reverse 10 rows
from the UTC close). Both next pages are empty. The control senders are modeled with
enough tokens: exact balances or historical state roots for these controls are **not** claimed.

| Role (zero-based index) | On-chain base | On-chain penalty | On-chain total |
|---|---:|---:|---:|
| Positive recipient (#3, `f8cf76ff…`) | 14,650 | 49,635 | 64,285 |
| Zero recipient (#4, `0fb94452…`) | 29,650 | 100,635 | 130,285 |
| Holdout (#1, `8e3efb2b…`) | 14,650 | 49,635 | 64,285 |
| Holdout (#54, `1a8e2374…`) | 14,650 | 49,635 | 64,285 |
| Holdout (#97, `2d4be362…`) | 29,650 | 100,635 | 130,285 |

The two controls have the same traced PCs/opcodes with exactly one differently priced
instruction: recipient SSTORE, 5,000 vs 20,000. The observed surcharge difference 51,000
admits exactly one basis-point factor: `2f − floor(f/2) = 51,000`, hence **34,000**.
Go and the pinned JVM run both calibration controls in isolation, then each carries its **own**
storage and usage forward across all three holdouts. The production Go actuator also executes
the three signed holdouts on one DB. Each instruction is rounded before summing. The JVM gate checks the actual clean reference revision, not just a version label.
The same-cycle label in this test is a normalization: it does **not** establish the historical
cycle number, policy cap, accumulated usage, resource stakes or who paid. The two controls
are not added to the whole-block Manager coverage count.

For an actual parent checkpoint, the capture helper accepts `--dynamic-energy <file>
--compare-vm-energy`. The JSON contains parent `number`/`blockID`, `params`
(`currentCycle`, `threshold`, `increaseFactor`, `maxFactor`), and `contracts` (canonical
21-byte hex address to explicit `energyUsage`, `energyFactor`, `updateCycle`). Missing
fields, a wrong parent, or an unknown accessed contract are not zeros. The Manager report
prints measured and expected total/penalty separately. Cross-cycle decay fails closed if the
integer factor depends on unresolved JVM power rounding; this is **not** full governance parity.

### Historical input evidence

| Input | Independent evidence | What it establishes |
|---|---|---|
| Caller and contract TRX | Two [historical balance nodes](https://developers.tron.network/reference/getaccountbalance) queried with parent height **and hash**; the last-change block headers are also pinned. | 7,132,752,368,462 and 1,087,827,062,696 sun, respectively. No synthetic caller funds. |
| Runtime bytecode | [USDT deployment transaction](https://tronscan.org/#/transaction/3b27180746e68744e5e2e981ae6fa54d502f2aa6e18b8a98824fd1a69069d55a) at #8418292. The test rehashes its raw transaction, derives the contract address from txID then owner, and checks the exact 14,945-byte legacy deployed suffix. | The constructor returned 14,689 bytes; replacing the stored runtime with just the returned bytes would drop 256 bytes. This is not a full deployment execution test. |
| Recipient USDT mapping slot | [TRONSCAN daily balances](https://docs.tronscan.org/en/api/deep-analysis/holder-token-change-balance) and [confirmed Transfer history](https://docs.tronscan.org/en/api/transactions-and-transfers/token-trc20-transfers) for 2026-09-23 UTC. | Prior close 16,102 + earlier transfer 9,200 = 25,302 USDT before; 30,102 after. All 19 events reconcile to the closing 4,596. This is an indexer reconstruction, not an archive storage proof. |
| Four holder mapping slots | [Confirmed ordered Transfer logs](https://developers.tron.network/reference/eth_getlogs) and two explicit UTC daily closes per address. Twenty contiguous block ranges bracket the day; the sender and three recipients appear at exactly three positions in the block's independent raw receipts. | Parent balances (six-decimal raw units): sender **58,659,506,932,253**; recipients **25,302,000,000**, **7,010,551,448**, and **0**. All 17,547 distinct log positions are pinned; transfers between tracked addresses are counted only once. The former latest sender value (**58,625,957,437,222**) was wrong. |

Inputs and query provenance are in `test/differential/testdata/contract_block{,_inputs,_receiver,_metering,_holders}.json`.
The holder ledger also checks confirmed contract events for the whole UTC day: no Issue,
Redeem, DestroyedBlackFunds, or Deprecate; a nonempty Transfer query on the target block
serves as the positive control. A nonempty or incomplete admin-event page rejects this
Transfer-only reconstruction. This is indexer/log evidence, not a storage Merkle proof. The checked-in
CSV gzip and raw receipt gzip can be verified without network access.
Captures are staged under `.cache/` by default; do not overwrite the regression sample with latest state.

```sh
make contract-signoff        # offline: block, selected execution, input provenance, capture guards
make oracle-contract-block  # independent JVM run; writes .cache/contract-signoff/mainnet-metering.json
# Optional free, read-only network recapture; stages to .cache, not testdata:
make capture-holder-ledger
# To recapture a raw receipt companion, add --include-block-receipts to CAPTURE_ARGS
# for make capture-contract-block; TRONGRID_BASE selects your historical FullNode /wallet.
```

## Explicitly unverified / deferred

- The isolated metering check reproduces the dynamic penalty and VM total. Without the
  parent resource snapshot it does **not** sign off 64,284 caller energy, 1 origin energy,
  the full fee/bandwidth bill, or the actual persisted dynamic ContractState.
- The sender and three recipient token balances now have historical evidence; other contract
  storage from the original capture is still mixed with latest/missing inputs. Missing
  storage can fall through to zero. No complete historical PreState, whole-block execution
  or consensus equivalence is claimed.
- Next gate: obtain a historical read set / state delta for parent #86495207 plus caller,
  origin and per-contract resource state. Verify reads at that height and in block order. An
  archive capture verifies the height and ID before and after its reads; never substitute
  head state or derive a billing parameter from the receipt under test.
- To get the precise archive request list, run `go run ./cmd/gotron --contract-replay
  test/differential/testdata/contract_block.json` and inspect `storageReads`. The sample
  requests nine distinct USDT slots. Four were not supplied: slots 3, 4, 10 (decimal), and
  `1f2d7eca1188915f3e7db3aee762640e6188544712b06dcae697e9838476002d`. A supplied slot
  is not automatically historical; query **all nine** for an archive-backed sign-off. An anchored prestate that omits an
  observed slot is rejected. A zero exit on the mixed fixture means its **scoped checks**
  passed; the report still lists `block:prestate`, three unverified bills and the skipped IDs.

## Follow-up milestones

The persistence slice is implemented outside this contract-block ledger: accepted blocks are
written to `meta/chain/journal/` and retained by content id under `meta/chain/blocks/`,
`Node.Stop` atomically flushes open canonical sessions, records `meta/chain/head`, and compacts
the journal, while startup rebuilds the durable canonical ancestry and replays journal entries
left by an unclean close after checking `meta/chain/root`. This is bounded crash recovery plus
historical lookup retention, not long-term solidification or a claim that corrupted journal or
block bytes can be repaired.
The live fee slice now covers bandwidth recovery/burn, TRX/TRC10 transfer,
`AccountCreateContract`/account-creation, and account-name update paths; contract-specific
surcharges and the complete fee matrix remain open. Bounded internal
`GTS1` peer sync, HTTP/JSON-RPC reads, and the high-value protobuf gRPC Wallet/WalletSolidity
read/submission surface, including retained transaction lookup and basic transaction info, are
implemented, but java-tron libp2p/gRPC method parity is not claimed. Transaction/API history is
bounded by the retained canonical window until a durable solidification index is added.
Signed transaction admission/relay and local block-pool inclusion now exist, but broad
transaction-type/mempool policy and the remaining gRPC method matrix are not claimed. A guarded
shadow monitor and Witness scheduler (including optional secp256k1 signing via an environment
key) are implemented for private bring-up; top-27 ranking is available behind an explicit
schedule gate and refreshes after maintenance, while standby/isJobs election details, HSM/KMS
custody, transaction-pool policy, and public-network production parity remain open.
