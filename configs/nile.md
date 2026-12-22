# Nile network preflight

Run this from the repository root with dependencies already cached:

```sh
GOPROXY=off go run ./cmd/gotron --check-network -c configs/nile.example.json
```

The command prints one JSON object and exits. Expect `scope=offline-network-identity`,
`network=nile` under `identity` and **`ready=false`**. The check does not open
a database, dial a peer, start an API or read a signing key. Exit 1 means
invalid input; exit 2 means incompatible options when using the built binary.
No named profile is inferred from an empty configuration.

The example is the **block-identity subset** of the Nile configuration, not
initial state. In particular, the genesis witness schedule is not encoded
in the genesis ID. Do not import this as a full snapshot. Ordinary node
startup rejects this profile before opening storage, including in Solidity
and Witness modes. The test-only GTS1 transport is not a Nile transport.

## Sources and offline reproduction

* [Pinned Nile configuration](https://github.com/tron-nile-testnet/nile-testnet/blob/a83158dcb0b55fee47e2ee2159a448ee3d345c10/framework/src/main/resources/config-nile.conf)
  (raw file SHA-256 `b86fef9b5d679dcaa6a97f82358404e03598e234849dab604bbd73bbe26e348b`):
  use the ordered allocations, timestamp and parent, not the seed list or
  example credentials. Preserve signed integer balances exactly.
* Check [P2P version](https://tronprotocol.github.io/documentation-en/using_javatron/connecting_to_tron/)
  `201910292` and [RPC chain ID](https://developers.tron.network/reference/eth_chainid)
  `0xcd8690dc` separately. The chain ID is not a substitute for the full block ID.
* [Nile block 0](https://nile.trongrid.io/wallet/getblockbynum?num=0) supplied
  [the independent fixture](../internal/genesis/testdata/nile.json). Compare
  the destination bytes, amounts, header, transaction root and complete ID
  to the block rebuilt from the Base58 configuration.
* [Nile blocks 1–3](https://nile.trongrid.io/wallet/getblockbylimitnext?startNum=1&endNum=4)
  supplied [the first three empty blocks](../internal/p2p/testdata/nile-first-three.json)
  in replay format, without producer signatures. The test checks each ID,
  reconstructed transaction root, height and parent, starting from block 0.
  This is a historical consistency test, not proof of execution or finality.

```sh
GOPROXY=off go test -p=1 -count=1 -timeout=30s -run '^(TestNile|TestCheckNetworkFile)' \
  ./internal/config ./internal/genesis ./internal/node ./internal/p2p ./cmd/gotron
```

## Optional: inspect one saved peer advertisement

Append `--peer-hello PATH` to the preflight command. Supply **one deframed
binary application message**, byte `0x20` followed by serialized
`protocol.HelloMessage`, not a TCP frame, raw protobuf alone or GTS1.
The local input limit is 16 KiB including the type byte. See java-tron's
[message dispatch](https://github.com/tronprotocol/java-tron/blob/d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071/framework/src/main/java/org/tron/core/net/message/TronMessageFactory.java)
and [handshake](https://github.com/tronprotocol/java-tron/blob/d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071/framework/src/main/java/org/tron/core/net/service/handshake/HandshakeService.java).

The output's `peerClaims` are untrusted. Tests construct the envelope
locally. No live Java peer, transport negotiation, peer authentication,
local solid-history check or block download is implied. Never update a
cursor from these numbers.
