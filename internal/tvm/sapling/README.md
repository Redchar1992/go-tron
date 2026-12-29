# Sapling verification parameters

The two files are public Groth16 verification keys. They are the exact Bellman
headers from [java-tron's Sapling parameters](https://github.com/tronprotocol/java-tron/tree/develop/framework/src/main/resources/params)
at revision `a79693e4508c05650cc474f23e7f97451d2861ec`. The node embeds a total
of 3,080 bytes and reads no parameter files at runtime.

| Source | SHA-256 of the full public parameter file | Extract |
| --- | --- | --- |
| sapling-output.params | `6a631c287bc8ce9d1f02cb8f3a6d10b2867c54e9c1f5fa66225684602585fcae` | First 1,444 bytes as `output.vk` |
| sapling-spend.params | `2d386a8578212a9b2de5c99b9eb72ca93fa106712fd1f3d290bf62dc1415f71d` | First 1,636 bytes as `spend.vk` |

To reproduce the files, check the SHA-256 values, then take the indicated
prefixes with `head -c`. Each header has 864 bytes of uncompressed points,
a four-byte big-endian count and that many 96-byte G1 points. The counts
are 6 for Output and 8 for Spend.

The [Sapling constants](https://github.com/zcash/sapling-crypto/blob/main/src/constants.rs)
supply the value, binding, spending and first three Pedersen generators.
The verifier uses the [Sapling public input order](https://github.com/zcash/sapling-crypto/blob/main/src/verifier.rs)
and the [java-tron precompile ABI](https://github.com/tronprotocol/java-tron/blob/develop/actuator/src/main/java/org/tron/core/vm/PrecompiledContracts.java).

The files in [testdata/sapling](../testdata/sapling) contain the public
precompile inputs in hex, one 32-byte word per line. They were captured from
the runtime of Nile contract `41346cc7c4312cf7a47ee6c5796498ce76644e8a85`.
The mint and transfer use the reconstructed [Nile frontier](../../actuator/testdata/nile/README.md).

| Vector | Block | Transaction |
| --- | --- | --- |
| mint | 73952440 | `e9dd53a60b8e3b0408d13d440dc7571e51d8d13b137be017ee3e2aeca1cb52ac` |
| transfer | 73952101 | `ecd87efa6dc136d6346bacd037dcc4e7c91505d0870deb53b4452f990b6c6088` |
| burn | 73970380 | `e763da32163ecdec3e2710d11e754247db833d0b8083ea01c86b624d69fe8b90` |
