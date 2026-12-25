package node

import (
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Independent controls for consumers of MSTORE. The older point-read tests
// intentionally remain unmodified: these cases neither repair their missing
// observations nor supply a production default. Each world has one explicit
// memory proposal for both the simulation and execution.
func TestManagerMemoryTierConsumers(t *testing.T) {
	for _, tier := range []byte{0, 1} {
		name := "legacy"
		if tier == 1 {
			name = "adjusted"
		}
		t.Run(name, func(t *testing.T) {
			unit := int64(tier)
			one := 14 + unit // BASE_TIER 2, three pushes, one word, MSTORE
			t.Run("chainid", func(t *testing.T) {
				m := priceManager(t, "nile", memoryBase(t, tier), chainIDProgram())
				_, id := chainIDRoot(t, "nile")
				putChainIDFlags(t, m, 1, 0, 0)
				priceRun(t, m, chainIDTrigger(t, m, 37), id, 0, -1, one, one, 100)
			})
			for _, item := range []struct {
				name string
				op   byte
				flag string
			}{
				{"gas", 0x3a, "ALLOW_TVM_COMPATIBLE_EVM"}, {"base", 0x48, "ALLOW_TVM_LONDON"},
			} {
				t.Run(item.name, func(t *testing.T) {
					m := priceManager(t, "mainnet", memoryBase(t, tier), priceCode(item.op))
					putMemoTestProperty(t, m.state.Properties, item.flag, 1)
					putMemoTestProperty(t, m.state.Properties, "ENERGY_FEE", 337)
					if item.op == 0x3a {
						priceMetadata(t, m, addrC, 1)
					}
					priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(337), 0, -1, one, one, 337)
				})
			}
			t.Run("blockhash", func(t *testing.T) {
				m := priceManager(t, "nile", memoryBase(t, tier), historyCode(1))
				id := historyOracle(t, m.Head().Block)
				priceRun(t, m, chainIDTrigger(t, m, 37), id, 0, -1, 35+unit, 35+unit, 100)
			})
			for _, net := range []string{"mainnet", "nile"} {
				t.Run("shared-"+net, func(t *testing.T) {
					code := []byte{0x47, 0x60, 0, 0x52, 0x46, 0x60, 32, 0x52, 0x47, 0x60, 64, 0x52, 0x60, 96, 0x60, 0, 0xf3}
					m := priceManager(t, net, memoryBase(t, tier), code)
					_, id := chainIDRoot(t, net)
					putChainIDFlags(t, m, 1, 0, 0)
					selfBalanceSeed(t, m, addrC, 1_234_567)
					want := append(priceWord(1_234_567), id...)
					want = append(want, priceWord(1_234_567)...)
					used := 36 + 3*unit
					priceRun(t, m, chainIDTrigger(t, m, 18), want, 0, -1, used, used, 100)
				})
			}
			t.Run("child", func(t *testing.T) {
				m := priceManager(t, "nile", memoryBase(t, tier), priceCall(0xf1))
				putMemoTestProperty(t, m.state.Properties, selfIstanbul, 1)
				selfBalanceSeed(t, m, addrB, 567)
				if err := m.state.Contracts.PutCode(addrB, priceCode(0x47)); err != nil {
					t.Fatal(err)
				}
				priceRun(t, m, chainIDTrigger(t, m, 37), priceWord(567), 0, -1, 89+unit, 89+unit, 100)
			})
			t.Run("constructor", func(t *testing.T) {
				m := priceManager(t, "nile", memoryBase(t, tier), []byte{0})
				putChainIDFlags(t, m, 1, 0, 0)
				tx := activationContract(t, core.Transaction_Contract_CreateSmartContract, &core.CreateSmartContract{
					OwnerAddress: addrA, NewContract: &core.SmartContract{OriginAddress: addrA,
						ConsumeUserResourcePercent: 100, Bytecode: priceCode(0x47)},
				})
				head := m.Head()
				ms := head.Block.BlockHeader.RawData.Timestamp
				tx.RawData.Timestamp, tx.RawData.Expiration, tx.RawData.FeeLimit = ms, ms+60_000, 10_000_000
				b := historyBlock(t, 2, head.ID, ms+3000, tx)
				priceRun(t, m, b, priceWord(0), 0, -1, 6417+unit, 6417+unit, 100)
			})
		})
	}
}
