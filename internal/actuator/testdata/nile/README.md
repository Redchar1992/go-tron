# Nile TVM regression fixtures

These cases exercise the TVM on selected transactions in block order. The
tests run offline. All transaction bodies, runtime code and expected receipts
come from the public [Nile TronGrid API](https://nile.trongrid.io).
The initial storage maps are minimal reconstructions. They do not represent a
complete historical snapshot or the intervening blocks.

Each JSON entry includes the original unsigned `raw_data_hex`, its transaction
ID, height and timestamp. Use `wallet/gettransactionbyid` and
`wallet/gettransactioninfobyid` with the ID to verify the payload, return
bytes, energy total, log addresses, topics and data. The tests supply caller TRX
for billing and compare execution independently of the actual fee payer split.
The gzip files hold raw TVM bytecode from `eth_getCode` for the addresses in
the JSON. The test only interprets them inside the Go TVM.

## Shielded TRC-20

The 14 calls from blocks 73951420 through 73952503 append leaves 597 through
610. The starting tree uses the contract's earlier `MintNewLeaf` and
`TransferNewLeaf` events in order, including positions 544 through 596 for
the lower frontier. The still-unchanged upper subtrees come from contract
storage. The starting root is the one after leaf 596. Each minting account
has a test balance and allowance of two JST so the test can focus on note
verification and persistence. Every subsequent tree update, nullifier,
commitment and historical root must be produced by contract execution.

## Proxy refund

The test begins with the USDT contract and the proxy's logic contract.
The relevant token balances were reconstructed using the public TRC-20
transfer history. Deployment in block 73957217 must produce both the proxy
and its receiver implementation. A transfer in 73957489 funds the predicted
receiver with 40,021,687 token units. The refund in 73957517 must deploy the
clone and distribute 35,503,106 and 4,518,581 units. The test also checks the
unfunded receiver, the previous nonce-zero deployment error and a repeated
refund after settlement.
