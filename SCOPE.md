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

Run the acceptance test with:

```sh
make contract-signoff
```

## Explicitly unverified / deferred

- Energy usage/fee and origin-energy accounting for the selected transaction: no historical
  resource (`ChainState`) snapshot is committed yet.
- Storage-write equality: the current fixture carries the VM's historical code/storage bring-up
  data but no independently captured on-chain state-delta oracle.
- The committed pre-state was captured from the latest-state endpoint for this bring-up slice;
  it is not an archive proof for an arbitrary historical height. An archive `PreState` is an
  explicit input to `capture_contract_block.py` for subsequent sign-offs.

## Not part of this milestone

Persistent database/bootstrap, complete fee and high-frequency transaction coverage, live P2P
sync/API serving, and shadow/Witness production hardening are later milestones and are not
claimed by this ledger.
