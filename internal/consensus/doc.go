// Package consensus contains the guarded DPoS validation/production boundary. The current
// slice verifies parent/number/time/transaction-root/witness invariants, records bounded
// shadow comparisons, and produces empty blocks through a guarded scheduler. Local
// secp256k1 signing/recovery is available behind an environment-key boundary; explicitly
// unsigned blocks are restricted to private bring-up. Active-set election, maintenance
// scheduling rotation, transaction-pool policy, and java-tron wire conformance remain
// production gates.
//
// CONSENSUS-CRITICAL. Never enable unsigned production on a public network.
package consensus
