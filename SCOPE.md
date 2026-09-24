# Contract-block sign-off scope

This ledger describes the first verifiable milestone only. It is intentionally narrower than
"go-tron is a full node".

## Signed off

- Mainnet block `86495208` is reconstructed from all 556 captured transactions.
- The canonical transaction `ret` fields are included in each Merkle leaf; the recomputed
  `txTrieRoot` and block id match the captured values.
- The target block links to its captured parent identity through the `Manager`/`KhaosDB` path.
- One selected USDT `TriggerSmartContract` (tx
  `8e3efb2ba844658ce649b57b5775463c579043da3b935e40b68833298d7e23f3`) executes through the
  production actuator/TVM path. Its normalized result and event log match the captured
  `gettransactioninfobyid` oracle.
- Its net storage delta matches the pinned java-tron oracle when the gated integration check is
  run with `JTRON_ORACLE_INTEGRATION=1`.

Run the acceptance test with:

```sh
make contract-signoff
```

## Explicitly unverified / deferred

- Energy usage/fee and origin-energy accounting for the selected transaction: no historical
  resource (`ChainState`) snapshot is committed yet.
- On-chain storage-delta provenance: the fixture's storage map is independently checked by
java-tron over the captured state, but TronGrid does not expose a historical storage trace.
- The committed pre-state was captured from the latest-state endpoint for this bring-up slice;
  it is not an archive proof for an arbitrary historical height. An archive `PreState` is an
  explicit input to `capture_contract_block.py` for subsequent sign-offs.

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
