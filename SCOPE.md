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
- One selected USDT `TriggerSmartContract` (tx
  `8e3efb2ba844658ce649b57b5775463c579043da3b935e40b68833298d7e23f3`) executes through the
  actuator/TVM replay path. Result, return, Transfer event and base energy match the confirmed
  receipt (64,285 total − 49,635 dynamic penalty = **14,650**). On the old zero-recipient
  fixture Go used 29,650. The dynamic penalty is **subtracted from the oracle only**; it is
  not injected into Go or billed to make either engine match.
- All **207 other VM transactions** are listed as skipped in the report, not matched.
  The remaining 348 non-VM transactions also contribute to the Merkle root, not the execution check.
- Both storage writes agree with the pinned java-tron oracle (`a79693e4508c`) on the supplied
  inputs. The recipient write has additional historical evidence; the sender write does not.

### Historical input evidence

| Input | Independent evidence | What it establishes |
|---|---|---|
| Caller and contract TRX | Two [historical balance nodes](https://developers.tron.network/reference/getaccountbalance) queried with parent height **and hash**; the last-change block headers are also pinned. | 7,132,752,368,462 and 1,087,827,062,696 sun, respectively. No synthetic caller funds. |
| Runtime bytecode | [USDT deployment transaction](https://tronscan.org/#/transaction/3b27180746e68744e5e2e981ae6fa54d502f2aa6e18b8a98824fd1a69069d55a) at #8418292. The test rehashes its raw transaction, derives the contract address from txID then owner, and checks the exact 14,945-byte legacy deployed suffix. | The constructor returned 14,689 bytes; replacing the stored runtime with just the returned bytes would drop 256 bytes. This is not a full deployment execution test. |
| Recipient USDT mapping slot | [TRONSCAN daily balances](https://docs.tronscan.org/en/api/deep-analysis/holder-token-change-balance) and [confirmed Transfer history](https://docs.tronscan.org/en/api/transactions-and-transfers/token-trc20-transfers) for 2026-09-23 UTC. | Prior close 16,102 + earlier transfer 9,200 = 25,302 USDT before; 30,102 after. All 19 events reconcile to the closing 4,596. This is an indexer reconstruction, not an archive storage proof. |

Inputs and query provenance are in `test/differential/testdata/contract_block{,_inputs,_receiver}.json`.
Captures are staged under `.cache/` by default; do not overwrite the regression sample with latest state.

```sh
make contract-signoff        # offline: block, selected execution, input provenance, capture guards
make oracle-contract-block  # independent JVM run, requires the pinned java-tron checkout and JDK
```

## Explicitly unverified / deferred

- No parent-height resource snapshot: the VM does not reproduce the dynamic penalty,
  64,284 caller energy, 1 origin energy, or the full fee and bandwidth bill here.
- Sender USDT and remaining storage were read at `latest` during the original capture.
  Missing storage reads can fall through to zero. No complete historical PreState, independent
  sender post-state, whole-block execution or consensus equivalence is claimed.
- Next gate: obtain a historical read set / state delta for parent #86495207 plus caller,
  origin and per-contract resource state. Verify reads at that height and in block order. An
  archive capture verifies the height and ID before and after its reads; never substitute
  head state or derive a billing parameter from the receipt under test.
- To get the precise archive request list, run `go run ./cmd/gotron --contract-replay
  test/differential/testdata/contract_block.json` and inspect `storageReads`. The sample
  requests seven distinct USDT slots. Four were not supplied: slots 3, 4, 10 (decimal), and
  `1f2d7eca1188915f3e7db3aee762640e6188544712b06dcae697e9838476002d`. A supplied slot
  is not automatically historical; query **all seven**. An anchored prestate that omits an
  observed slot is rejected. A zero exit on the mixed fixture means its **scoped checks**
  passed; the report still lists `block:prestate`, the unverified bill and skipped IDs.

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
