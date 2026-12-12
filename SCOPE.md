# Contract-block sign-off scope

This ledger describes the first verifiable milestone only. It is intentionally narrower than
"go-tron is a full node".

## Signed off

- Mainnet block `86495208` is reconstructed from all 556 captured transactions.
- The canonical transaction `ret` fields are included in each Merkle leaf; the recomputed
  `txTrieRoot` and block id match the captured values.
- The independently fetched header of parent #86495207 hashes to the target's `parentHash`.
  `Manager.Start` is seeded with that header; no synthetic parent or trusted ID override is used.
  The historical-input check also rehashes all six preceding block bodies. The target witness signature
  is checked against its declared producer; this does not verify all earlier consensus history.
- The raw [gettransactioninfobyblocknum](https://developers.tron.network/reference/gettransactioninfobyblocknum)
  response is preserved byte-for-byte in a gzip companion. The loader verifies its SHA-256
  and all 556 transaction IDs, positions, heights and timestamps; for 208 VM transactions it
  also checks the outcome against the block-committed `ret` (201 SUCCESS, 7 OUT_OF_ENERGY).
  An omitted penalty in a failed receipt is not an explicit measured zero. **Receipt coverage is not execution.**
- The Manager/actuator/TVM replays **72 of 208** VM transactions against one evolving state.
  **70 USDT transfers** (1/5/6/54/97, ten recurring callers and twelve individual payers) and **one approval**
  (110) match returns, logs and base energy. Six ledgers reconcile **140** balance writes;
  the allowance write follows signed intent and history since activation. Failure **125**
  matches its first-op fault, empty result and rollback. Removing transfer 1 breaks 54
  and 97; removing 380 changes the storage write and energy of 387. Indices are zero-based.
- The other **136** VM transactions are skipped, not matched. Among them, 131 is separately
  reproduced on Go TVM and v37 java-tron under an independently bounded budget. This gives
  **73 distinct VM outcomes** in two scopes, not 73 ordered Manager executions. The 348 native
  transactions contribute to the root and receipt identity checks and the independent fee audit
  below, not the local execution check.

### Block header and signed TAPOS references (not VM executions)

For target **#86495208**, the 556 signed transactions reference 27 distinct heights.
The SHA-256-bound companion contains all **1,129** consecutive raw-header projections from
**#86494079 to #86495207**, not just the 27 referenced hashes. Recompute every header ID,
walk its parent link from the target, then compare every signed two-byte slot and eight-byte
hash fragment. Replacing a middle unreferenced header also fails. The actual target signature
matches on two solid nodes and verifies against the declared address with SHA-256(header.raw):
the height-prefixed block ID does **not** verify. Signature recovery alone proves neither historical permission nor scheduled turn.

The pinned v37 JVM receives protobuf headers and the complete signed block, not Go's expected
rows. Native `Manager.updateRecentBlock` repopulates the table; `validateTapos` accepts all
556 signed transactions and rejects an altered or missing row. Its child write is
`cfe8:b6a608a53f567089`. `BlockCapsule.validateSignature` accepts the declared/default-key
controls and rejects a different assigned key. Neither control reconstructs a parent account.
Native checkpoint replay separately requires the **actual** parent permission property/account
and recent-block table, plus the native active-witness order. The new child row is revocable, and its independently observed value
and the stored child signature are checked when a child checkpoint is supplied.

Offline: `make contract-signoff`; native: `JAVA_TRON_V37_ROOT=/path/to/clean/v37 make oracle-target-v37`.
Opt-in `make capture-recent-headers` caches 23 paged [TRONSCAN block-list](https://docs.tronscan.org/en/api/block/block-list)
responses and two solid target responses. Rebuild from those raw files with
`python3 -B test/differential/capture_recent_headers.py --cache-dir <raw-directory> --out <file>`
(no network without `--fetch`). VM coverage remains **72/208**, not 556/556.

### Transaction signing keys (not historical authorization)

For all **556** signed transactions, Go and the pinned v37 JVM independently
derive the txID and payer, read the permission ID and recover **563** key
addresses in wire order. Neither side receives the other's expected addresses.
`v37-common-admission.json` records the rows separately from admission counts.

- Permission 0: 436 single signatures recover the payer's key. Seven transactions
  each have two distinct signers, neither equal to the payer.
- Permissions 2–5: 113 transactions have a single signature, seven matching
  the payer address. The remaining 106 are not, by that fact alone, invalid.
- The signature at index 162 is **68 bytes**. The JVM's transaction decoder
  reads r, s and the recovery byte at offset 64. Truncating a clone leaves
  its txID and signer intact but changes the Merkle root and cuts bandwidth
  from 271 to 268 bytes. All signed inputs retain the suffix. The block
  witness verifier still requires exactly 65 bytes.
- These are signing keys, not verified account permissions. Thresholds,
  key weights and allowed operations require actual pre-transaction state.

### Parent transaction permissions

The strict checkpoint path models v37 receiving a block with an empty local pool.
It checks the entire batch against the same parent **before** the history write,
transaction index checks or fees. A failure rejects the block, not just the bad
transaction. A successful settlement records `transactionPermissions`.

- Read `properties/TOTAL_SIGN_NUM` as a signed four-byte integer. Select the
  duplicate rule from the parent timestamp, maintenance interval and the
  `FORK_VERSION_27` vote vector. Before VERSION_4_7_1 the identity is the
  normalized compact signature; after it the identity is the recovered address.
- Resolve the payer's owner or selected active permission from `account`.
  Check active operations, every key and the total weight. An implicit owner is
  not a substitute for an explicit owner. Only a **known absent** payer can use
  `ACTIVE_DEFAULT_OPERATIONS` for permission 2. An omitted portable read is fatal.
- `v37-permissions.json` compares Go with the original
  `TransactionCapsule.validateSignature`. With deliberately address-only accounts,
  both accept 436/556 and reject 113 active and seven multisigned transactions.
  This is a negative control, not a judgement about any mainnet transaction.
  Another 44 vectors exercise weights, operation bits, signature length, key
  counts and the fork boundary.
- Three single-signature owner calls have independent, narrower evidence.
  At indices **110 and 131**, complete signed activation windows rule out a
  permission update since creation. At **125**, the two later solid responses
  agree on a one-key owner. Carrying that rule back relies on continuity of the
  Normal account and completeness of the 114-row confirmed outgoing index
  through both observations. It contains only asset transfers and contract
  calls. The principal companion binds both owner projections and source hashes.
  Both implementations admit all three at a signature limit of one under
  **both** duplicate rules. No historical limit, votes or whole accounts are
  inferred. These checks do not change the 72/208 ordered VM count.

### TIP-2935 system history before transaction zero

The SHA-256-bound history companion adds **7,063** older header projections to
the 1,129 above. Rehash the complete parent-linked interval **#86487016–86495207**.
If the system contract was installed, block #86495208 replaces the oldest
ID (#86487016) with the full parent ID (#86495207) at **6438** =
`(86495208 - 1) % 8191`. This is not the two-byte TAPOS index. Each window
digest hashes 8,191 consecutive 32-byte IDs in **slot order**, not height order.

The pinned v37 oracle gets the header inputs and signed target, not Go's
predicted keys or values. It calls the original `HistoryBlockHashUtil.deploy`
and `write` with controlled backing stores, first exercising a collision,
then checking 8,192 writes, the 8,191 physical keys, both window digests and
the one overwrite. The deployed 83-byte getter runs in both VMs at offsets
-8192, -8191, -8190, -1, 0 and +1 from the target height. Reading the parent
costs 173 Energy. Its `PUSH0` (2 Energy) obeys native `ALLOW_TVM_SHANGHAI`
in the strict path; a version preset alone is only a diagnostic approximation.

Proposal 107 and two **later** FullNode identity observations do not prove
installation. Strict replay reads the native `BLOCK_HASH_HISTORY_INSTALLED`
marker. Explicit absence or zero disables the write; an uncaptured portable
point fails. The installed path checks metadata and runtime, writes inside the
revocable block session before transaction zero and charges no transaction for
the write. This target's additional window check requires installation, checks the
native Shanghai and Prague switches against governance, and reads **all**
native parent and Go child rows; an independent child, if supplied,
must agree too. Never infer missing storage from the header projections.

Use `make capture-hash-history` for opt-in recapture or
`python3 -B test/differential/capture_hash_history.py --cache-dir <raw-directory> --out <file>`
for offline rebuilding. See `.cache/contract-signoff/v37-hash-history.json`
after `make oracle-target-v37`. The header evidence and controlled system actions
are not historical database reads, a state root or additional VM transactions.

### Historical producer rotation (not an election replay)

The parent-linked archive has no missing 3-second slots in this interval.
Under proposal 88, a parent that closed a maintenance round would skip two
slots. Use **#86494079** only as the time anchor and **#86494080–86494106**
to infer the ordered 27 addresses. Without using any later producer to assign
a seat, Go and the pinned v37 `DposService.validBlock` predict **1,102/1,102**
subsequent headers, including #86495208 at zero-based seat **12**. The original
`WitnessScheduleStore` encodes the same **567 bytes**; rotating those addresses
rejects the target. A separate maintenance control checks the two skipped
wall-clock slots do not advance the producer rotation.

Strict replay reads the actual parent `witness_schedule/active_witnesses` row
and checks the scheduled **producer**, separately from its signing permission.
When the complete rotation can also be inferred, it compares **all seats**:
swapping even two non-producing seats rejects this target. The child comparison
includes the native row. The observed order is evidence about production, not
a database backup or proof of the votes behind the election; it is never used
to fill a missing checkpoint key.

### Post-transaction production and rewards (not a state sign-off)

- **Header evidence.** The original v37 `StatisticManager` and `DposService`
  applied **129** held-out headers ending at #86495208, using the inferred
  rotation and no election. The first 128 replace every entry of an initially
  empty fill ring. At the parent and child, all 128 entries are filled and
  the most recent height and absolute slot for every active producer match
  the last 27 headers. The 70% rule yields **86495189 → 86495190**. The
  rotation does not establish the historical cursor, cumulative counters,
  votes, allowances or reward balances. The strict path checks these inferred
  production fields against the parent and Go result; it never seeds them.
- **Reward policy.** The approved proposals in the pinned archive enable
  delegation and optimized witness sorting. Proposal 102 sets the producer
  and standby budgets to **8,000,000** and **128,000,000 SUN**. The strict
  path reads the actual properties and checks them against the proposal
  history. With fee pooling off, it pays the producer, then up to 127 positive
  vote candidates, using the cycle-specific brokerage on each separate share.
  The standby ranking is not the active 27-seat producer schedule.
- **Controlled JVM checks.** `make oracle-target-v37` also runs native
  `Manager.payReward`, `MortgageService`, `WitnessStore` and `DelegationStore`
  with explicitly modeled opening stocks. In the 128-candidate target-policy
  case Go and Java match each allowance, reward key and final pool, witness
  capsule, slot ring, cursor and solid height. Standby payouts sum to
  127,999,981 SUN **for these synthetic votes only**. Other cases exercise
  126/127 recipients and separate truncation, the old tie order with 133
  missed slots, zero votes, zero shares and direct allowance payment.
  See `.cache/contract-signoff/v37-rewards.json`. None count as additional
  historical transaction executions.

### Whole-block bandwidth and native fees (556 transactions, not 556 state transitions)

Two FullNodes return the same [block balance trace](https://developers.tron.network/reference/getblockbalance)
at the target hash, including 186 nonempty transaction traces. The SHA-256-pinned companion
also contains contiguous proposals 1–107 and the creation time of proposal 108 as a cutoff.
Only historically approved parameters apply. Nine recipient activations are identified from
signed native transfer amounts and ordered balance changes, then checked against both nodes'
immutable recipient creation times (parent time, not target time). No fee receipt is used to
select a budget, activation or resource source.

| From the target receipt archive | Compared with separate evidence |
|---|---|
| 494 covered / 62 bandwidth burns | 168,838 billable bytes; 148,076 covered units and 20,092,000 SUN reported burned |
| 9 receiver activations / 7 multisignature transactions | 9,000,000 / 7,000,000 SUN respectively; the fixed activation bandwidth burn is separate |
| 71,057,400 SUN reported energy burn | All components reconcile to **107,149,400 SUN** total native fees |

**What these fees imply for native state at #86495208.** Proposal 52 (fee pool)
was rejected; proposal 54 enabled optimized burning. Under the
[v37 fee rules](https://github.com/tronprotocol/java-tron/blob/d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071/chainbase/src/main/java/org/tron/core/db/BandwidthProcessor.java),
the **fee contribution** to `BURN_TRX_AMOUNT` is +107,149,400 SUN. Fixed paid
creation bandwidth contributes +400,000 SUN to `TOTAL_CREATE_ACCOUNT_COST`, not
the 9,000,000 SUN activation surcharge. The trace constrains ordinary
`TOTAL_TRANSACTION_COST` to +9,171,000…19,692,000 SUN; the ordered receipts
report +19,692,000. These are increments, not raw parent/child values or proof
that a contract caused no additional non-fee burn.

The Manager writes those three counters inside the revocable block session
when the native properties select optimized burn without pooling. It posts only
fees actually debited by the Go account/VM processors. Strict replay reads all
three raw parent stocks and compares all three child rows, including unchanged
ones, when a child snapshot is supplied. Missing inputs or an unsupported
fee disposition stop strict replay rather than silently dropping the destination.
The [release-jar control](tools/jtron-oracle/checks/README.md) uses synthetic
stocks; neither it nor the trace projection increases the 72/208 execution count.

For **527** transactions the signed inputs and ordered native debits uniquely identify the
split. For **29**, a single debit equal to the byte price times size can equally be a bandwidth
burn or an energy burn with covered bandwidth. The receipt selects one; the trace **does
not**. The JSON report retains all 29 IDs. For example, #5 has one debit of 345,000 SUN,
whereas #231 has two ordered debits of 345,000 and 900 SUN. Empty traces contribute zero
net fee; they do not establish whether stake, free or TRC10 issuer bandwidth was consumed.

`make oracle-contract-block` additionally sends all original signed transactions to the
pinned java-tron `BandwidthProcessor.consume`. The oracle starts the native contract registry
as java-tron does, requires a nonempty 21-byte owner decoded from each signed transaction,
and compares the actual serialized `AccountStore.put` and the public pool after each charge.
It uses the real chain clock (parent timestamp 1,790,157,948,000 ms, slot 596,719,316).
Proposals 84, 87 and 88 respectively set the 14-day unfreeze delay, free allowance 600 and
scaled windows at this height. The local Manager now uses genesis-relative slots for
account and public bandwidth; the separate account operation timestamp remains milliseconds.
Staked admission and writes honor fractional TRX, the per-account window and its 1/1000-slot
weighting. Free bandwidth requires both the account and global quota; a failed lane writes
neither counter. A dry run or rejected block must not consume either quota.

Across **2,800 controlled charges** (including repeated use of the same stocks and fork/limit
boundaries), 566 spent stake, 546 used free bandwidth and 1,688 burned TRX. Those are
**not historical counts**. The inputs, exact payer bytes, units, debits and public counters
are in `.cache/contract-signoff/mainnet-bandwidth.json`. No issuer bandwidth is supplied in
these controls. This does not expand the Manager's 72 historical VM matches or verify
energy-window reservations during the VM. Old Go-created state charged with millisecond
consume times must be rebuilt from a trusted base; dividing the old counters by 3000
would not undo wrong historical fee choices.

**TRC10 issuer sponsorship, block 86,495,208.** The 50 signed TRC10 transfers reference six
asset IDs. The fixture includes each signed issuance and its inclusion proof, independent
native ID allocation receipts, and two later solid-node views of the same assets. All six were
issued after proposal 14 activated unique IDs. A successful issuer charge writes the parent's
slot to the asset's public last-use clock; asset updates and Wallet's usage-decay read do not
reset it. Both views have a clock below that slot for every ID, excluding sponsorship for
**50/50** without copying target fee receipts. The four closed, confirmed issuer histories
(35 signed calls, including the births) additionally show unchanged, zero limits for **37/50**.
The other two histories are paginated and incomplete (13 transfers); do **not** infer their
parent limits from today's values. These are API-backed historical observations, not a parent
state snapshot, proof of ordinary free-vs-staked allocation, or additional TVM executions.

The separate JVM sponsor suite uses the same 50 signed wire bodies with **controlled** stocks:
610 Go/native state transitions, 104 sponsor hits. It compares the payer, issuer, issue, legacy
ID mirror and public pool after each step, including repeated charges and same-account writes.
The inputs/results are in `.cache/contract-signoff/mainnet-asset-bandwidth.json`. The full
historical pass still requires authentic parent state. Never feed these controls or later
asset capsules into that replay as parent inputs.

### Stake 2.0 delegation: real receiver clocks and controlled state transitions

The signed target contains 95 grants and 64 recalls (52 Energy, 12 Bandwidth). Native
execution moves the principal, ages usage in slots, returns proportional consumed usage to
the owner, and merges its remaining window. Expiries, in contrast, use milliseconds: a lock
is still live *at* its deadline. The native delegation table and both index edges are kept
while either resource is still delegated. Grant validation subtracts consumed own V2 stake;
it must not persist its admission probe. These transitions affect later VM budgets in the block.

The first later solid node provided identity, creation time and last-consumption timestamps
for all 57 distinct recall recipients (64 receiver/resource pairs). A second solid node
corroborated **five** exact Energy clocks and two advanced-clock controls. At indices **20,
115, 353, 435, 473** the Wallet field is still the target parent's 1,790,157,948,000 ms,
corresponding to native slot **596,719,316**. Their accounts predate the parent. These fields
can be checked at block close irrespective of initial usage; the other 59 have advanced and
do **not** give an exact historical value. Neither Wallet's later decayed usage nor a later
stake balance is used as a parent input. Strict replay compares these five fields only after
applying all 556 transactions. Archived observations alone never set that check to passed.

Pinned java-tron and Go independently validate and execute all 159 signed native operations
against **controlled** raw stocks. 959 state comparisons include both sides of admission,
expiry, the proportional/global cap, missing or re-created receivers, scaled and unscaled
windows, and an ordered grant/recall pair (#467/#491). The five *additional* unsigned lock
probes are not signed mainnet transactions. The local report is
`.cache/contract-signoff/mainnet-delegation.json`. A real Manager session on controlled
native parent data also reproduces the five held-out clock fields and rolls back a rejected
recall. None of these runs adds to the 72 historical VM matches or supplies the raw parent.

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
| Liquid holdout (#5, `53ded452…`) | 29,650 | 100,635 | 130,285 |
| Liquid holdout (#6, `8d9091dc…`) | 14,650 | 49,635 | 64,285 |
| Holdout (#54, `1a8e2374…`) | 14,650 | 49,635 | 64,285 |
| Holdout (#97, `2d4be362…`) | 29,650 | 100,635 | 130,285 |
| Repeated callers (13 transfers to positive balances) | 14,650 | 49,635 | 64,285 |
| Repeated callers (16 transfers to zero balances) | 29,650 | 100,635 | 130,285 |
| High-activity callers (8 transfers to positive balances) | 14,650 | 49,635 | 64,285 |
| High-activity callers (9 transfers to zero balances) | 29,650 | 100,635 | 130,285 |
| Two-signature payer (7 transfers to positive balances) | 14,650 | 49,635 | 64,285 |
| Single-action senders (7 transfers to positive balances) | 14,650 | 49,635 | 64,285 |
| Single-action senders (5 transfers to zero balances) | 29,650 | 100,635 | 130,285 |
| Approval holdout (#110, `24295e4a…`) | 22,688 | 77,076 | 99,764 |

The two controls have the same traced PCs/opcodes with exactly one differently priced
instruction: recipient SSTORE, 5,000 vs 20,000. The observed surcharge difference 51,000
admits exactly one basis-point factor: `2f − floor(f/2) = 51,000`, hence **34,000**.
Go and the pinned JVM run both calibration controls in isolation, then each carries its **own**
storage and usage forward across all 71 successful holdouts. The production Go actuator also executes
the 71 signed holdouts on one DB. Each instruction is rounded before summing. The JVM gate checks the actual clean reference revision, not just a version label.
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

### Transfers at indices 5 and 6: liquid-only funding and full-day reconciliation

Two nodes returned identical native balances for the exact parent height and hash. Nine
rehashed headers link both last-change records to that parent. No earlier native trace
operation in the target touches either payer. The signed calls have one signature, no memo
and no native transfer. At 1,000 SUN/byte, subtract the **full 345,000 SUN** wire price
before applying the signed fee limit and 100 SUN/energy. This is a conservative budget,
not a claim about actual bandwidth or staking.

| Index | Parent TRX balance (SUN) | Liquid-only affordable energy | Go/JVM energy consumed | Parent USDT: sender → recipient (raw units) |
|---:|---:|---:|---:|---|
| 5 | 40,251,461 | 150,000 | 130,285 | 14,352,520,000 → 0 |
| 6 | 83,398,187 | 830,531 | 64,285 | 1,467,023,831 → 829,449,110 |

For these four holders, 20 contiguous ranges per direction bracket the UTC day; all
**16** distinct Transfer log positions reconcile to explicit independent opening and closing
balances. Only pre-target activity enters the parent. The target's four writes are checked
against the signed transactions and all target-block USDT logs touching these addresses.
The caller-specific blacklist histories are explicitly empty. This is not based on an
empty indexer page alone: both callers later signed successful direct transfers, at
#86496965 and #86499070. The full-day ledger independently confirms both receipts.
Three contiguous log ranges from #86495208 through #86499070 show no USDT blacklist
add/remove events; the identical filter reproduces a known positive in #73882652.
Neither target success is an input to its own blacklist check. Omitting a zero storage
word fails scoped replay; this is still not a raw state proof.

### Two repeated callers: 29 ordered transfers

Select **all** signed direct USDT calls from the owners at indices 30 and 254.
Do not select on a successful receipt. The first sends at **30, 295**; the second
at **254, 270, 272, 316, 317, 354, 355, 356, 357, 359, 361, 377, 380, 381,
382, 387, 388, 389, 396, 398, 401, 402, 403, 404, 407, 409, 410**.

- Both FullNodes report 285,124,829 and 920,665,738 SUN at the parent. Their
  last-change rows are 6 and 227 blocks back on the rehashed ancestry.
  Earlier signed transfers at #86495201 and #86494958 exercise both callers'
  blacklist guards. Check the complete add/remove interval through the target,
  including a positive filter control. Never assume the target itself succeeds.
- Each VM keeps its own balance across calls. Charge the full signed bandwidth
  cost first, then cap affordable energy at the signed fee limit. Deduct the
  VM's own metered cost at 100 SUN/Energy before the next transfer. Reject
  unexplained prior native movements. No stake, origin contribution, target
  fee or usage from the receipt is an input. These are **conservative funding
  checks**, not the actual on-chain payer split. The two groups consume
  194,570 and 2,725,695 Energy, respectively. After allowing 345,000 SUN
  for each signed transaction's bandwidth, the modeled balances finish
  at 264,977,829 and 638,781,238 SUN.
- Reconcile both directions of all Transfer logs over the UTC day, with
  **27 holders** and **58** writes. For 21 holders the previous close is
  explicit. For the other six do **not** convert a missing row into zero:
  require a single first-day statement, a nonempty closed confirmed USDT
  history from timestamp zero (11 transfers across the six), and exact
  agreement with every log and the UTC close. The same query for an older
  holder returns an earlier transfer at #85787150 and a continuation token;
  confirm that event with a separate FullNode receipt. This evidence relies on
  index completeness, not a state proof. A full, paginated or missing page fails.
- Six contiguous ranges, each queried in both directions, yield **587**
  distinct log positions. Two fall just outside the UTC day. Only **178**
  in-day transfers before the target update the opening balances. Signed
  calldata gives the successive writes. All **29** target touches are checked
  against the full receipt archive. The remaining **378** in-day events
  reconcile the close but do not fund the target.
- The caller at 254 exhausts **13,058,840,000** token base units across
  **27** calls. With one unit less, only the last call (410) changes result.
  With one unit more, results agree but the written balances do not. Skipping
  380 makes 387 price its recipient as zero instead of positive (29,650 vs
  14,650 base Energy).

Use `make capture-ordered-transfers` to stage a recapture, or
`python3 -B test/differential/capture_ordered_transfers.py --cache-dir <raw> --out-dir <staging>`
for offline reconstruction. The two approval owners, calibration controls and
completed administrative history are not replaced by generated target receipts.

### Seven high-activity callers: 17 ordered transfers

The seven complete signed sequences start at **10, 32, 40, 41, 74, 315 and 468**.
Six contain two transfers each; 315 also pays at 347, 444, 461 and 501.
Each of the 17 recipients is distinct. Selection uses signed arguments and
prior funding, not a target result, log or fee.

- Fifteen original 68-byte calls include a `0x41` prefix in the address word.
  The other two use 20-byte addresses with zero padding. Both use the low
  20 bytes for the mapping key. Never normalize the signed calldata or use
  an implicit zero for an unobserved key. Dropping 315 breaks the four later
  writes from that sender and no others.
- Two parent liquid-balance sources agree for every caller. The last change
  for 468 lies outside the 1,129 recent headers; the linked 8,192-header
  walk covers it. Each payer can fund its entire sequence even charging
  full billable bytes and measured Energy to liquid TRX. This does not
  establish stake, resource windows or actual fee splits.
- Seven earlier signed transfers, five in #86495207 and one each in
  #86495200–201, exercise the sender guard. The holder ledger corroborates
  them. Added/removed blacklist filters are empty from #86494958 through
  #86495208; the same filter at #73882652 is a positive control.
- Twenty explicit prior closes and four closed first-day activity pages
  establish openings. The 24 holders reconcile through **109,081**
  distinct RPC transfer positions across #86483008–86512008 to independent
  UTC closes. Twenty outgoing and seven incoming filters tile that interval.
  A transfer between watched accounts must appear in both directions and
  is applied once. Only events before the target enter parent balances;
  target receipts are held out for comparison.
- An independent [SQD archive](https://portal.sqd.dev/datasets/tron-mainnet/stream)
  returns **7,175** matching transfers in 1,500 consecutive blocks
  (#86495008–86496507). The offline check rehashes the three original
  NDJSON responses and joins events to transaction IDs. RPC indices are global
  to a block, whereas archive indices are local to a transaction. Check
  ordering and multiplicity, not equality of those two ordinals. This
  second-source overlap is not an independent full-day replay.

Use `make capture-active-transfers` to stage a recapture. Offline, run
`python3 -B test/differential/capture_ordered_transfers.py --active --cache-dir <raw> --out-dir <staging>`.
Truncated, missing or contradictory intervals must not be promoted.

### One payer with seven two-signature transfers

All double-signed calls occur at **55, 114, 156, 232, 400, 499, 555**. They have
permission ID 0. Neither signer equals the payer. Both recover, in the same order,
on a separate successful transfer from that account in the rehashed parent
(#86495207, index 556). Its Merkle leaf binds the signatures; a matching txID alone
does not. The independent transfer and the empty blacklist change interval establish
the sender guard. This is not a reconstruction of authorized keys or weights.

- Eight explicit prior and current UTC closes reconcile against 43 Transfer positions
  in six inbound and six outbound RPC ranges. A separate [SQD](https://portal.sqd.dev/datasets/tron-mainnet/stream)
  window matches 29 events from #86495008 through #86496507, including the parent
  control and all seven target calls. Only 17 earlier events enter opening-state
  reconstruction. The seven signed amounts take the sender from 296,249,795,083
  to 278,267,795,083 raw USDT units. The 14 resulting balance writes match the
  executions. Omitting 55 changes exactly the six later sender writes.
- Two parent-height balance queries give 309,131,092 SUN. The signed caps add
  to 1,050,000,000 SUN, but a cap is not a debit. Each modeled call reserves
  412,000 SUN for all 412 billable bytes and 1,000,000 SUN once for multiple
  signatures, then caps the VM budget. All seven spend 64,285 Energy each.
  Charging every unit to liquid TRX leaves 254,247,592 SUN. No receipt-derived
  refund or cross-call reset enters this model. TRC10 credits are not SUN.
- The pinned v37 `Manager.consumeMultiSignFee` checks **all 556 signed wires**
  against controlled post-bandwidth balances. The payer debit, burn and native
  receipt agree: seven levies, 549 zeroes. Nine separate fee-only controls vary
  signature counts 1/2/3 and balances one SUN below, at and above the levy.
  Neither the controlled charges nor the conservative liquid budget give the
  actual payer split. See `v37-common-admission.json` and `v37-metering.json`.

To rebuild offline with the request-addressed cache:
`python3 -B test/differential/capture_ordered_transfers.py --dual --cache-dir <raw> --out-dir <staging>`.
`make capture-dual-transfers` opts into read-only network capture instead.

### Twelve independent single-action senders

At positions **9, 169, 213, 215, 225, 260, 297, 386, 424, 521, 523 and 549**,
each sender has exactly one signed action. The 24 addresses are disjoint and
each participates in exactly one USDT Transfer in this block. Neither index 3
nor 4 (the calibration controls) is counted. Removing any one of the new calls
leaves all 71 remaining scoped results unchanged.

- Starting with the signed calls, the capture checks original calldata (including
  the `41` address prefix at 215), signatures, zero native value and no memo.
  Funding uses two matching parent-height TRX reads and a separate earlier
  signed transfer per sender in #86494958–86495207. Each earlier receipt matches
  the holder ledger, with the same independently checked blacklist interval.
  This proves neither parent signing authority nor the historical payer split.
- The six contiguous inbound and outbound RPC ranges contain **9,289** distinct
  log positions for these addresses. **4,326** precede the target, **12** are
  in it, and **4,951** follow. Only earlier activity enters the parent words.
  The 12 signed transfers move 12,848,803,495 token base units and predict 24
  writes. An independent 1,500-block SQD window matches **550** ordered events.
  All 24 UTC closes reconcile. Of the 24 openings, 23 have prior daily statements.
- The first-day receiver at 386 has no prior daily statement. A closed lifetime
  page ending at **1,790,157,950,999 ms** (one millisecond before the target)
  contains one inbound transfer of 100 USDT. It matches the prefix of the three
  events on the separate closed full-day page. The parent value is **100,000,000**,
  not zero. This inference depends on the completeness of published indexes.
- The receiver at 215 has **one** base unit. Substituting zero changes both
  its write and the base charge (14,650 to 29,650); two units change only the
  write. At 213 the supplied value is explicitly zero. Missing any of these
  words rejects the scoped check rather than substituting a default.
- At 9, 11,696,196 SUN minus 345,000 SUN of full wire charges buys at most
  113,511 liquid Energy. The positive recipient balance makes the actual
  64,285-unit path affordable; the 130,285-unit zero-recipient path would not
  be. A conservative full charge leaves 4,922,696 SUN. Actual fees are not
  inferred from this bound.

Rebuild with `python3 -B test/differential/capture_ordered_transfers.py --singles --cache-dir <raw> --out-dir <staging>`.
`make capture-single-transfers` opts into read-only network access.

### Shared recipient sweeps (conditional only)

At indices 217–416, 62 distinct signers call USDT transfer to
`417452f02038a6039b730c7ec929a3380ff1b4a6e7`. Select by signed intent, not
outcome. Anchor 63 balances at the previous UTC close, apply only earlier events
to construct the parent, then advance by signed amounts. All 62 senders reach
zero. The recipient advances from 167,775,015,964,764 to 167,835,901,466,315
base units. The independent parent-ending queries, overlapping event stream,
target logs and following close are checks, not seeds. Empty blacklist searches
with a known positive control are **not** raw historical guard words.

Block 86,495,201 contains 62 Energy grants of 7,593 TRX each. Check the grant
block, its seven successors and their internal actions. A different, newly
activated holder (#538) paid for 64,285 Energy from stake following a grant
of 6,752 TRX. The conservative 9.5 Energy/TRX rate gives a **gross** floor of
72,133 per sweep; it does not establish the historical net quota.
At controlled budgets of 72,133 and 75,930 without liquid or sponsor funding,
Go and java-tron agree on all 62 returns (one zero word each), logs, ordered
writes and 64,285 Energy (14,650 base plus 49,635 penalty). For the first sweep
(#217), 64,284 faults and reverts; 64,285 and 64,286 succeed. Omitting an earlier
write shifts later recipient deltas even when the logs still agree. The combined Manager check is **134/134 under
assumptions**; its 125 additional physical storage keys are reported separately.
Neither these tests nor the calibration add any IDs to ordinary scope.

For the strict checkpoint path, `checkpointStorageSHA256` commits an ordered
array of `{txID,writes}` for every VM position in native order, encoded as
compact JSON with sorted keys. It distinguishes unknown (`null`), explicitly
unchanged (`{}`) and nonempty maps, including writes of zero. The signed block
and native receipt archive bind the ordering and receipt identities; they do
not themselves supply these projected storage values. For this fixture
`receiptOracle.checkpointStorage` reports 133 nonempty deltas (265 words),
one empty (#125) and 74 unknown. Missing or mutated entries invalidate the
pin before state replay. A local digest guards consistency, not provenance;
legacy fixtures without a pin have no such guarantee. Full native checkpoints
and payer resources remain required.

Offline rebuild into a separate directory:
`python3 -B test/differential/capture_sweeps.py --cache-dir <raw> --out-dir <staging>`.
Only `--fetch` (or `make capture-sweeps`) opts into read-only network requests.

### Energy recovery before the sweeps

`energyActivitySHA256` binds the decompressed
`contract_block.energy-activity.json.gz` for the 62 signers. Rebuild the earlier
20,608 header IDs locally, join them to the existing 8,192 headers and check
#86,466,408–86,495,207 inclusive. The oldest predecessor is an anchor, not an
extra available clock. Require a full address-index page to cross the lower
boundary even when the index returns exactly 200 entries without a next page.
Check the positions, signed owners, transaction leaves and Merkle branches of
147 Energy grants, 84 calls and 85 recalls across 243 blocks. A positive
control tests both transaction
and internal-action filtering. The Transfer history independently checks the
84 earlier calls. Match each prior stake and total on two indexes (TronGrid
and SQD); require explicit zero fees on the address history even when the
second index encodes an empty fee as null. **Amounts charged are index
observations, not fields committed by the transaction root.** Inclusion is not proof of index completeness.

44 payers have no indexed Energy writer in the window; a 28,800-slot-old
charge expires at the boundary, not one slot earlier. For the other 18,
use the preceding head slot for each charge and recall, including recalls
without an intervening charge. Go and java-tron compare the charge bytes
and then the native recall result at a controlled 9.5 Energy/TRX. Carry
the receiver window, not a reconstructed ledger for the delegator.
With no initial debt and only the grant, #305 ends its 34th recall at
slot 596,718,666 with zero usage; adding equal self-stake leaves 62,959
usage at that same slot. Both models reproduce the 62 ordered sweeps.
Neither proves the actual initial stock, absence of sponsor charges,
historical guards, net quota or fee split.

Only after normal admission and application does strict checkpoint replay
compare the original **parent** accounts, not Go's resulting child. It checks
acquired V2 principal against the outstanding grant and the consume clock
against the last observed recall. A newer clock is explicitly unverified;
an earlier one than the last recall is a divergence. A missing companion
for a pinned fixture fails before execution. Unpinned inputs have no such
check. Nothing here funds an account or changes ordinary replay coverage.

Rebuild offline with
`python3 -B test/differential/capture_sweep_activity.py --cache-dir <raw> --out-dir <staging>`.
`make capture-sweep-activity` opts into read-only public queries. Stage the
fixture and its companion together. The local hash is not an archive signature.

### Approval at index 110: independent storage and funding

The two direct USDT approval holders first appeared within six blocks of the target.
Their complete [confirmed address histories](https://developers.tron.network/reference/get-transaction-info-by-account-address)
are cross-checked against the canonical signed transactions, the immutable account creation
time (the activation block's parent time), and **2,592** ordered receipt rows in #86495202–207
plus all 556 rows in the target. Some address-index responses reserialize native transactions:
only canonical block bytes establish identity. Neither holder previously called USDT or
appeared as an Approval owner in this interval. The account index is not used for internal
calls; token logs from all receipts are inspected regardless of the top-level callee.

For [index 110](https://tronscan.org/#/transaction/24295e4a54faf64489db02b7abfb984a3bf22e155c453a6cb8d6777b50962f62),
the initial allowance is reconstructed as zero; the signed call sets it to **30,000,000,000**
raw units. The nested key is `keccak(spenderWord || keccak(ownerWord || uint256(1)))`.
The deployed `allowance` getter distinguishes owner/spender order and reads the new amount;
disposable controls also check equal-value approval, lowering, and revocation. The confirmed
Approval event, return word one and the pinned JVM independently check the executed path.

Two parent-height balance nodes agree on **10,000,000 SUN**. No earlier target-block native
operation reduces this balance. At 100 SUN per energy it buys 100,000 units, **236 more**
than the independently metered execution. The executed path contains neither GAS nor a
subcall; additional unmeasured stake is unnecessary to reproduce its effects. This does not
mean the actual fee was burned. At index 131 the other holder had **811,801 SUN** (8,118
units) and a signed incoming delegation of **30,436,881,227 staked SUN**. Principal alone
does not determine available energy. Index 131 remains **excluded from the ordered Manager run**.

#### A separate, bounded replay of approval 131

The two public sources use different identifiers. For all seven signed blocks of the holders’
lifetimes, join the [TRONSCAN pages](https://docs.tronscan.org/en/api/transactions-and-transfers/internal-transaction)
by parent transaction hash to the [SQD archive](https://sqd.dev/chains/tron/) by signed position.
The 217 actions (216 calls, one creation) agree on internal hash, caller, recipient, type, rejection and
value; neither holder appears. The pages close at 30/27/24/3/67/48/18 rows. Two other signed blocks,
one before and one after this interval, cross-check that **both** publishers include actual
`delegateResourceOfEnergy` internals, including their non-zero principals. This is a check of
published index coverage, **not** a native proof of absence: the two publishers may share upstream data.

- Funding control **110**, a distinct fresh holder, had only **28,401 TRX** of signed energy
  principal. Its confirmed receipt charged **99,764** to the caller's stake, with no origin energy
  or energy fee. At 3.5 Energy/TRX that stake could supply at most 99,404 including a unit of
  rounding. Density therefore exceeded 3.5 under the indexed history. Between 110 and 131
  the signed operations consist only of transfers, delegations/returns or direct USDT transfer/approval;
  none has internal actions. Native delegation reallocates weight; the [v37 transaction loop](https://github.com/tronprotocol/java-tron/blob/d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071/framework/src/main/java/org/tron/core/db/Manager.java#L1897-L1914) updates the adaptive limit **after** processing the transactions.
- For **131**, round the signed principal down to **30,436 TRX**: stake alone guarantees
  **106,526 Energy**, below its signed fee cap. Its own receipt is not used to derive the
  allowance, available budget, or dynamic factor. Trace every TVM storage read and exclude
  budget-sensitive opcodes, child frames, or external state reads. At the conservative rate with
  **zero spendable TRX**, and again at a higher modeled rate with the actual liquid balance,
  Go and the original v37 JVM return one, emit the same Approval and write the single derived
  allowance to **100,000,000**. Both match the held-out receipt: **22,688 base + 77,076
  penalty = 99,764 Energy**. The allowance is a signed-history/runtime derivation, not a raw
  post-state query. Request USDT words 2, 10 and
  `4bf042ca084510156788fc46396b5417bc623db6b68ab2af2edf280827adc2e7`
  for this call; only the last is additional to the Manager’s 121 observed keys.
  No invented global stocks enter the Manager fixture.
- This is an additional VM outcome under the published-history assumption, **not** exact
  historical resource stocks/fee attribution, a checkpoint, or full-block execution.
  Run `go test ./internal/vmoracle -run 'TestMainnetContractBlock(BoundedApproval|FundingGuardrails|RejectsIncompleteActionIndexes)'`
  offline; `make oracle-target-v37 JAVA_TRON_V37_ROOT=...` adds the pinned JVM and writes
  `.cache/contract-signoff/v37-bounded-approval.json`.

### Resource clock and raw checkpoint inputs

Mainnet's independently hashed genesis (#0) has timestamp **0**. The timestamp
1,529,891,469,000 belongs to **block 1**, not genesis. The VM reads the parent time:
at #86495207 this gives **596,719,316** slots. This matches the java-tron
[genesis configuration](https://raw.githubusercontent.com/tronprotocol/java-tron/develop/framework/src/main/resources/config.conf)
and [repository clock](https://raw.githubusercontent.com/tronprotocol/java-tron/develop/actuator/src/main/java/org/tron/core/vm/repository/RepositoryImpl.java).
For an anchored resource snapshot the JVM receives the raw parent milliseconds, not
a Go-computed slot. Both engines retain V1/V2 self and incoming delegated energy,
usage, last consume slot, and the raw recovery window. A wrong fork, altered parent
timestamp, conflicting balance or future consume slot rejects the oracle input.

A **counterfactual** checkpoint with both kinds of self-stake and delegation and a
half-recovered window is applied to index 110. Go production, Go TVM and the actual
JVM agree on a 170,000-unit budget, 60,000 caller stake, 10,000 origin stake and
2,976,400 SUN burned. These are diagnostic values, **not the historical bill**.
Private-chain initialization records its configured epoch. A go-tron data directory
with consume slots written under the former block-1 epoch is not auto-migrated;
use a trusted checkpoint or rebuild before evaluating resource parity.

### Seven first-op failures: historical funding, conditional execution

All seven failed calls in #86495208 are signed USDT transfers. Two FullNodes answered
[`getaccountbalance`](https://developers.tron.network/reference/getaccountbalance) at the exact
parent height and hash; the decoded balance anchors and all **186** target-block native
balance traces are checked against signed transaction order. At entry the callers had
**0, 38, 0, 0, 8, 0, 0 SUN** (indexes 105, 125, 170, 299, 352, 447, 530). The price was
100 SUN per energy, so the **balance-funded** contribution was zero. A response anchored to
the queried block with balance zero need not mean the account changed there.

The original deployment assigned **30%** of energy to the caller and an origin cap of
**10,000,000**. We verified all 498 signed transactions in the deployer's three-page
[confirmed outgoing history](https://developers.tron.network/reference/get-transaction-info-by-account-address)
up to the target: the deployment and subsequent token ownership transfer are positive
controls; no native resource-policy updates appear. Token ownership and the native contract
origin are different. These policy terms are reconstructed, not a raw parent ContractCapsule.

For this [sharing rule](https://developers.tron.network/docs/set-feelimit), zero caller budget
means zero deployer allowance even with a fully funded origin. Positive-stake controls
can move the fault past the first instruction. Only one call now has a historical bound
on the stake side of that budget.

**Index 125 — independently bounded failure.** Two later solid views of the same normal
account (heights 88,526,356–364 and 88,526,364–372) retain its creation time
1,763,491,632,000 ms and last Energy clock 1,785,678,228,000 ms, strictly before the
target parent. Both report zero V1/V2 self, incoming and outgoing Energy principal.
Later stake alone would not prove earlier stake. The reconstruction checks:

1. This incarnation was born after proposal 84 disabled new V1 freezes. It could not
   have received a legacy delegation. The account is still normal: CREATE2 clearing of
   delegations changes it into a contract; a subsequent re-creation would lose its birth.
2. Any V2 recall from this continuously existing account writes the parent slot to the
   receiver, including a recall made by contract bytecode. The retained older clock rules
   out a decrease of incoming principal during or after the target block. No later
   decayed usage or zero-usage reading is treated as a parent snapshot.
3. The [confirmed only-from index](https://developers.tron.network/reference/get-transaction-info-by-account-address)
   from the start of the target block through **both** observations has one closed page:
   **114** unique owner signatures verified from the raw bytes (60 TRC10 transfers, 54
   contract calls). None can unfreeze a normal caller’s own stake. Delegating shifts
   stake between self and outgoing; a contract inheritance can only add to that total.
   The index supplies completeness, not a Merkle proof of absence. A separate index
   was not available anonymously and is not counted as corroboration.
4. The two parent balance queries match at 38 SUN; no native operation touches the
   caller before its call. At 100 SUN/Energy it buys zero. The first opcode costs positive
   energy and a positive caller percentage caps the origin contribution at zero.

The Manager and the clean [block-version-37 JVM](https://github.com/tronprotocol/java-tron/releases/tag/GreatVoyage-v4.8.2.2)
both fault at PC 0 (`PUSH1`); no logs, return bytes or storage writes survive. The JVM
matches the full independently archived error. No target receipt or committed outcome
is needed to derive the budget. Base energy, penalty and VM total are not measured
in this HTTP receipt. Six other callers still have **conditional**, not verified, faults.

The later snapshots use protocol 39. The native and TVM Energy-recall writes and the
normal-account identity rules were checked through releases [37](https://github.com/tronprotocol/java-tron/tree/d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071),
[38](https://github.com/tronprotocol/java-tron/tree/5c449a18a2bb995d3b688d1587e664d909b473c7)
and [39](https://github.com/tronprotocol/java-tron/tree/4e8389f159d0782f1ebcd9dab2fd88388c0e6fe9).
Newer observation versions require review. This bounds one caller at one call; it does
not reconstruct recovery-window bytes, a global resource weight, or other accounts.

### Historical input evidence

| Input | Independent evidence | What it establishes |
|---|---|---|
| Caller and contract TRX | Two [historical balance nodes](https://developers.tron.network/reference/getaccountbalance) queried with parent height **and hash**; the last-change block headers are also pinned. | 7,132,752,368,462 and 1,087,827,062,696 sun, respectively. No synthetic caller funds. |
| Runtime bytecode | [USDT deployment transaction](https://tronscan.org/#/transaction/3b27180746e68744e5e2e981ae6fa54d502f2aa6e18b8a98824fd1a69069d55a) at #8418292. The production Go actuator and the pinned JVM execute its signed constructor and derive the same address and stored code. | The constructor returned 14,689 bytes but the pre-Constantinople node stored 14,945. Charging the returned length and persisting the legacy suffix are separate rules. |
| Recipient USDT mapping slot | [TRONSCAN daily balances](https://docs.tronscan.org/en/api/deep-analysis/holder-token-change-balance) and [confirmed Transfer history](https://docs.tronscan.org/en/api/transactions-and-transfers/token-trc20-transfers) for 2026-09-23 UTC. | Prior close 16,102 + earlier transfer 9,200 = 25,302 USDT before; 30,102 after. All 19 events reconcile to the closing 4,596. This is an indexer reconstruction, not an archive storage proof. |
| Four holder mapping slots | [Confirmed ordered Transfer logs](https://developers.tron.network/reference/eth_getlogs) and two explicit UTC daily closes per address. Twenty contiguous block ranges bracket the day; the sender and three recipients appear at exactly three positions in the block's independent raw receipts. | Parent balances (six-decimal raw units): sender **58,659,506,932,253**; recipients **25,302,000,000**, **7,010,551,448**, and **0**. All 17,547 distinct log positions are pinned; transfers between tracked addresses are counted only once. The former latest sender value (**58,625,957,437,222**) was wrong. |
| Owner/paused, fee rates, deprecation, sender blacklist | The constructor, the [ownership transfer](https://tronscan.org/#/transaction/03b0577b46f116844701ec9cf8c7e9ccea9f0a7dc85638035130dcff89a2aebd), five [confirmed event filters](https://developers.tron.network/reference/get-events-by-contract-address) through the target, and [blacklist history](https://docs.tronscan.org/en/api/deep-analysis/blacklist) with a receipt-backed positive control. | Packed owner/paused (slot 2) and four explicit zero words: slots 3, 4, 10 and the sender's blacklist bit (mapping seed 9). Disposable setter/getter controls bind these words to the real bytecode. |

The previous signed transfer by the same sender (index 137 of #86495205) succeeded with the
active blacklist guard. All **1,355** ordered receipt rows in #86495205–207 are bound to their
rehashed block bodies. No subsequent receipt through the target contains a relevant admin
change. This corroborates an indexer's negative result; it is **not** an archive storage proof.

### Historical execution and fees

| Real signed case | Go / pinned JVM / chain: energy | Historical SUN per energy | Confirmed energy burn (SUN) | Confirmed bandwidth |
|---|---:|---:|---:|---|
| USDT deployment, #8418292, index 22 | 3,067,729 | 10 | 30,677,290 | 179,610 SUN burned |
| Ownership transfer, #29525861, index 270 | 7,836 | 140 | 1,097,040 | 314 units covered; no burn |

Both blocks' transaction roots and IDs are recomputed. Two nodes supply matching
[energy](https://developers.tron.network/reference/getenergyprices) and
[bandwidth](https://developers.tron.network/reference/getbandwidthprices) price histories.
At the target block they give 100 SUN/energy and 1,000 SUN/bandwidth unit, not the number
of units paid by a particular account. Native balance traces independently confirm the debits
in both earlier transactions; the Go post-execution caller balances match. In the deployment case
129,929 constructor energy + 14,689 returned bytes × 200 = 3,067,729. With one less energy
the deposit fails and code/storage roll back; at the exact limit it succeeds in both engines.
The bandwidth check uses signed size and the chain debit, **not** stateful bandwidth recovery.
Neither historical case increases target-block execution coverage.

Inputs and query provenance are in `test/differential/testdata/contract_block{,_inputs,_receiver,_metering,_holders,_liquid,_liquid_holders,_ordered,_ordered_holders,_active,_active_holders,_dual,_dual_holders,_singles,_singles_holders}.json`.
The holder ledger also checks confirmed contract events for the whole UTC day: no Issue,
Redeem, DestroyedBlackFunds, or Deprecate; a nonempty Transfer query on the target block
serves as the positive control. A nonempty or incomplete admin-event page rejects this
Transfer-only reconstruction. This is indexer/log evidence, not a storage Merkle proof. The checked-in
CSV gzip, raw receipt gzip and SHA-256-pinned `contract_block_history.json.gz` and
`contract_block_resources.json.gz` and `contract_block_approvals.json.gz` can all be verified without network access.
Captures are staged under `.cache/` by default; do not overwrite the regression sample with latest state.

```sh
make contract-signoff        # offline: block, selected execution, input provenance, capture guards
make oracle-target-v37 JAVA_TRON_V37_ROOT=/path/to/clean/GreatVoyage-v4.8.2.2
make oracle-contract-block  # pinned compatibility JVM; .cache/contract-signoff/mainnet-{metering,history,faults,clock}.json
# Optional free, read-only network recapture; stages to .cache, not testdata:
make capture-holder-ledger
# Independent liquid cohort. Capture output is staged, not written to testdata.
python3 test/differential/capture_holder_ledger.py --fetch --out-dir .cache/liquid-holders \
  --holder TXUhPbb6HTzuH9R54mM852RGksqRWeGpJH --holder TSenpRq9R54j3HY8KtPB4J3FtEvDPrCsbt \
  --holder TYq13ZDxaECwVMQV7LW1ifDunH5Wt576wi --holder TNDuB4Km9RUWoFRquRHBna9QX8tsC6bsxM
python3 test/differential/capture_transfer_funding.py --fetch \
  --holder-ledger .cache/liquid-holders/contract_block_holders.json
make capture-contract-history
make capture-resource-history
make capture-approval-history
make capture-internal-actions
make capture-bandwidth-history
make capture-asset-bandwidth
make capture-delegation-clocks
make capture-fault-principal
# To recapture a raw receipt companion, add --include-block-receipts to CAPTURE_ARGS
# for make capture-contract-block; TRONGRID_BASE selects your historical FullNode /wallet.
```

## Explicitly unverified / deferred

- The isolated metering check reproduces the dynamic penalty and VM total. Without the
  parent resource snapshot it does **not** sign off 64,284 caller energy, 1 origin energy,
  the historical resource sources/recovery, or the actual persisted dynamic ContractState.
  The whole-block independent native-fee check above does not supply these missing states.
- All 121 observed USDT storage words are explicitly supplied: 91 holder balances,
  the packed owner/paused word, two fee parameters, the deprecation flag, twenty-five caller blacklist
  bits and one allowance. This reconstruction does not substitute for raw parent storage, execution of the 136
  other VM transactions, or a full historical state root.
- Next gate: obtain a historical read set / state delta for parent #86495207 plus caller,
  origin and per-contract resource state. Verify reads at that height and in block order. An
  archive capture verifies the height and ID before and after its reads; never substitute
  head state or derive a billing parameter from the receipt under test.
- To get the precise archive request list, run `go run ./cmd/gotron --contract-replay
  test/differential/testdata/contract_block.json` and inspect `storageReads`. The sample
  reports 121 distinct USDT slots, none missing. The sender blacklist word is
  `1f2d7eca1188915f3e7db3aee762640e6188544712b06dcae697e9838476002d`.
  Cross-check **all 121**, caller/origin resource accounts and contract state at the same block ID
  for an archive-backed sign-off. An anchored prestate, or a partial fixture opting into `scope.requireKnownStorage`, rejects missing reads.
  A zero exit on the mixed fixture means its **scoped checks**
  passed; the report still lists `block:prestate`, 72 unverified full bills, the unmeasured fault base energy, and the skipped IDs.

### Transaction inclusion and rollover of the native recent-transaction index

For target **#86495208**, Go and the original v37 JVM generate the same 556
`trans[SHA256(raw_data)]` rows, each with value `000000000527cfe8`
(eight-byte big-endian block height). Signatures and `ret` affect the Merkle leaf,
not this key. The independent [SQD TRON archive](https://sqd.dev/chains/tron/)
positions agree with the rehashed native bodies and the target’s complete receipt archive.
At native `recent-transaction[cfe8]` the new JSON capsule is **37,287 bytes**,
SHA-256 `0696c4bae5131e1f682ac282c67796ea10bf026e16edba31465dfa27ac591c3a`.
The signed block **#86429672** occupied the same 16-bit slot with **324** IDs:
the new ordered list replaces it, it does not append to it.

The pinned JVM executes the original `Manager.validateDup`, `TransactionStore.put`
and `Manager.updateRecentTransaction` with a controlled backing KV. This verifies
the bytes and duplicate-check behavior, **not** that the actual native parent had
no such IDs. It adds **no** VM executions. The portable/LevelDB path must actually
read the parent index, do per-transaction admission before fees, and compare the
inclusion and ring rows with the independent child. A previously indexed transaction
or second inclusion in the same block rejects the block; a consensus-included
`OUT_OF_ENERGY` still gets an index. Omitted portable points are unknown, not absences.
The disk control also proves that rejection of tx 1 revokes tx 0’s index and account
debit before a subsequent valid block on the same parent. Use
`make capture-transaction-index` for opt-in recapture, `make contract-signoff` offline,
or `make oracle-target-v37 JAVA_TRON_V37_ROOT=...` for the JVM report.

### Signed transaction admission: size and expiration

For mainnet **86,495,208**, proposal history enables consensus optimization
(parameter 88). The parent header anchors the clock. The 556 signed transactions
expire between **8,000 ms and 86,334,000 ms** after the parent. In normal slots,
all 556 pass the Go and **v37 java-tron** count, size and expiry checks. Forcing
a post-maintenance slot rejects the same three transactions in both engines
(**553/556**); this is a counterfactual test, not a read of historical
`state_flag`. The original v37 DPoS checker assigns the signed child time slot 1 with
the normal clock, but slot 0 (inadmissible even with a permissive witness
schedule) after maintenance. Only the normal clock is compatible with this
canonical header. The report identifies the three affected transaction IDs.

Strict checkpoint replay reads the parent's optimization switch, timestamp and
(when optimized) native 4-byte `properties/state_flag` for transaction expiry. The DPoS header check also needs this flag on pre-optimization non-genesis slots. It validates before
indexing or charging, rejects unavailable inputs, and writes the child's flag
from the maintenance boundary. The reference exercises the original
`Manager.validateCommon`, next-slot clock and maintenance flag writer. There
are 21 separate count/byte/time controls per policy; passing these checks does
**not** verify transaction authorization, VM execution, or child-state parity.
Run `make contract-signoff` for offline coverage, or run `make oracle-target-v37 JAVA_TRON_V37_ROOT=...` for the pinned JVM comparison.

### Strict native checkpoint replay

`--contract-checkpoint` is a separate full-order execution path, not an option to lend
the 72 scoped calls more resources. It ignores the fixture's partial prestate, scope
filter and resource overrides, seeds only the fork head (never overwriting the historical
maintenance time), and reads native account, contract, code, storage, delegation, recent-block
and property records. All writes stay in one revocable in-memory block session. It checks
ordered bandwidth and total fees for every transaction and the results, returns, logs,
payer split and measured energy fields that exist for every VM call. Missing penalty/total
fields remain unverified. Supplying `--contract-post-checkpoint` also compares the
**union of the Go-observed reads and writes**, including storage and accounts, to separate
child state. This is not proof about changes outside that set, per-tx storage deltas
without independent evidence, the global state root, mempool policy or historical election results beyond the checked rotation.

- Use an immutable **consolidated LevelDB** directory (full or Lite with both the parent
  body and genesis index retained). The raw latest height, hash and timestamp, block index
  and rehashed parent body/root must match. Previously opened files and the tip are checked
  again; no LOCK/log file is created. A later database with an older block retained is wrong.
  RocksDB, unmerged V1/V2 java-tron recovery data and unsupported scans (e.g. maintenance)
  fail explicitly, rather than opening the other engine or assuming an empty result. Use the
  [upstream backup procedure](https://tronprotocol.github.io/documentation-en/using_javatron/backup_restore/)
  and, if needed, consolidate on a **different copy** with java-tron's Lite snapshot toolkit.
- State inside a native backup is trusted operator input. Neither the mainnet header nor
  a read-set content hash authenticates account contents. The latter protects transport.
  A standby scan requires the full `witness` table. Portable exports bind the
  sorted 21-byte keys and SHA-256 of each native value to a count and digest;
  the child comparison also detects added or missing unpaid candidates.
  Omitted point/range reads are distinct from known absent records. A changed execution
  path can require another read from the complete backup; never fabricate the missing row.
  An ordinary execution rejection can export its verified input **prefix** to reproduce the
  failure. The block remains unapplied; incomplete/corrupt source reads never certify a prefix.
- The offline acceptance control pairs the **real #86495207 header and body** with explicitly
  controlled balances, a different two-transaction child and an independent child database.
  The first payer exhausts the shared free pool; the next VM payer burns the full wire fee.
  It compares 62 keys, including the active-witness order, parent signature policy,
  the second payer's active permission,
  PUBLIC_NET_USAGE/TIME, fee stocks, witness permission, transaction inclusion,
  recent rings, the full candidate range, rewards, slots, solid height and
  one synthetic history overwrite (not a full-window native comparison).
  It also checks late rejection rollback, portable replay, independent
  end-state mismatch, and rejection of the actual 556-transaction target against those
  controlled inputs. The target first lacks permission 4 at zero-based index 13,
  before any fee is charged. Original JVM `Storage` also checks the 121 known USDT slot positions
  plus 125 conditional sweep keys and four version/CREATE2 controls. **None of these controls is a raw-state mainnet sign-off.**
  The exact parent and child state sources are still required for that result.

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
