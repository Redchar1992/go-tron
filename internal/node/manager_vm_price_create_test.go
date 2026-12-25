package node

import (
	"bytes"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestManagerVMPriceDeploy(t *testing.T) {
	for _, tc := range []struct {
		name           string
		compatible     int64
		client, stored int32
		word           int64
	}{
		{"force-v1", 1, 0, 1, 420},
		{"clear-v1", 0, 1, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := priceManager(t, "nile", db.NewMemKV(), []byte{0})
			priceParams(t, m, tc.compatible, 0, 420)
			tx := activationContract(t, core.Transaction_Contract_CreateSmartContract, &core.CreateSmartContract{
				OwnerAddress: addrA, NewContract: &core.SmartContract{OriginAddress: addrA,
					ConsumeUserResourcePercent: 100, Version: tc.client, Bytecode: priceCode(0x3a)},
			})
			parent := m.Head()
			ms := parent.Block.BlockHeader.RawData.Timestamp
			tx.RawData.Timestamp, tx.RawData.Expiration, tx.RawData.FeeLimit = ms, ms+60_000, 10_000_000
			b := mkBlock(t, 2, parent.ID, ms+3000, tx)
			b.BlockHeader.RawData.Version = 37
			// Init 15, then 32 bytes deposited at 200 each.
			r := priceRun(t, m, b, priceWord(tc.word), 0, -1, 6415, 6415, 420)
			meta, err := m.state.Contracts.GetMetadata(r.ContractAddress)
			if err != nil || meta.Version != tc.stored {
				t.Fatalf("deployed version=%d, err=%v", meta.GetVersion(), err)
			}
			code, err := m.state.Contracts.GetCode(r.ContractAddress)
			if err != nil || !bytes.Equal(code, priceWord(tc.word)) {
				t.Fatalf("deposited code=%x, err=%v", code, err)
			}
		})
	}
}

// PUSH9 writes the constructor into bytes 23..31. Have the child return
// GASPRICE itself as runtime code, to check its frame and the committed row.
func priceFactory(create2, fail bool) []byte {
	c := append([]byte{0x68}, priceCode(0x3a)...)
	c = append(c, 0x60, 0, 0x52)
	op := byte(0xf0)
	if create2 {
		c = append(c, 0x60, 7)
		op = 0xf5
	}
	c = append(c, 0x60, 9, 0x60, 23, 0x60, 0, op, 0x50)
	if fail {
		return append(c, 0x48)
	} // London disabled, after successful creation
	return append(c, 0)
}

func TestManagerVMPriceCreate(t *testing.T) {
	for _, tc := range []struct {
		name          string
		create2, fail bool
		parent        int32
		want, used    int64
	}{
		{"create", false, false, 1, 100, 38436},
		{"create2", true, false, 0, 0, 38445},
		{"parent-fault", false, true, 1, 0, 100000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			program := priceFactory(tc.create2, tc.fail)
			m := priceManager(t, "mainnet", db.NewMemKV(), program)
			priceMetadata(t, m, addrC, tc.parent)
			priceParams(t, m, 1, 0, 100)
			b := chainIDTrigger(t, m, 37)
			// PUSH9+PUSH1+MSTORE=10, 3 PUSH1, CREATE 32000, init 15,
			// deposit 6400, POP 2. CREATE2 adds a PUSH1 and a 6-unit word.
			if tc.fail {
				priceRun(t, m, b, nil, 0x48, len(program)-1, tc.used, tc.used, 100)
			} else {
				priceRun(t, m, b, nil, 0, -1, tc.used, tc.used, 100)
			}
			n := 0
			for _, kv := range trcState(t, m) {
				if !bytes.HasPrefix(kv.Key, []byte("m/")) || bytes.Equal(kv.Key[2:], addrC) {
					continue
				}
				n++
				addr := kv.Key[2:]
				meta, err := m.state.Contracts.GetMetadata(addr)
				if err != nil || meta.Version != tc.parent || !bytes.Equal(meta.ContractAddress, addr) || !bytes.Equal(meta.OriginAddress, addrC) || (len(meta.TrxHash) > 0) != tc.create2 {
					t.Fatalf("wrong child metadata: %v", err)
				}
				code, err := m.state.Contracts.GetCode(addr)
				if err != nil || !bytes.Equal(code, priceWord(tc.want)) {
					t.Fatalf("child code=%x: %v", code, err)
				}
				t.Logf("created version=%d code=%x", meta.Version, code)
			}
			if tc.fail {
				if n != 0 {
					t.Fatal("parent fault retained child version")
				}
				for _, kv := range trcState(t, m) {
					if bytes.HasPrefix(kv.Key, []byte("c/")) && !bytes.Equal(kv.Key[2:], addrC) {
						t.Fatal("parent fault retained child code")
					}
				}
			} else if n != 1 {
				t.Fatalf("want one committed child, got %d", n)
			}
		})
	}
}
