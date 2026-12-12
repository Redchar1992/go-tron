package vmoracle

import (
	"bytes"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func TestJavaOracleMainnetContractBlockCheckpointStorage(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires original java-tron Storage")
	}
	j, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	requireMainnetReference(t, j)
	checkCheckpointStorage(t, j, mainnetOracleRevision)
}

func checkCheckpointStorage(t *testing.T, j *OracleClient, revision string) {
	t.Helper()
	f, e := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test/differential/testdata/contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	const contract = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	a, _ := hex.DecodeString(contract)
	terms := f.PreState.Accounts[contract]
	if len(terms.Storage) != 121 {
		t.Fatal("missing observed USDT slots")
	}
	// Keep the conditional cohort separate in the report, but require
	// collision freedom across the two sets, not just within each.
	batch := verifiedSweepBatch(t)
	all := maps.Clone(terms.Storage)
	maps.Copy(all, batch.words)
	if len(all) != 246 {
		t.Fatal("missing or overlapping sweep slots")
	}
	slots := make([]string, 0, len(all))
	for k := range all {
		slots = append(slots, k)
	}
	slices.Sort(slots)
	keys, sweepKeys := map[string]string{}, map[string]string{}
	physical := make(map[string]string)
	var controls int
	for i, slotHex := range slots {
		slot, e := hex.DecodeString(slotHex)
		if e != nil || len(slot) != 32 {
			t.Fatal("invalid slot")
		}
		v, e := hex.DecodeString(all[slotHex])
		if e != nil || len(v) > 32 {
			t.Fatal("invalid historical example")
		}
		var word [32]byte
		copy(word[32-len(v):], v)
		for _, variant := range []struct {
			version int32
			salt    []byte
		}{{0, nil}, {1, nil}, {0, bytes.Repeat([]byte{0x83}, 32)}, {1, bytes.Repeat([]byte{0x83}, 32)}, {0, make([]byte, 32)}} {
			if i != 0 && (variant.version != 0 || variant.salt != nil) {
				continue
			}
			input := &StorageInput{Address: contract, Slot: slotHex, TrxHash: hex.EncodeToString(variant.salt), Value: hex.EncodeToString(word[:]), Version: variant.version}
			var got struct{ NativeKey, Word string }
			if e = j.roundTrip(Request{Method: "storageRow", StorageRow: input}, &got); e != nil {
				t.Fatal(e)
			}
			want, e := checkpoint.PhysicalRowKey(a, [32]byte(slot), &core.SmartContract{ContractAddress: a, Version: variant.version, TrxHash: variant.salt})
			if e != nil || got.NativeKey != hex.EncodeToString(want[:]) || got.Word != hex.EncodeToString(word[:]) {
				t.Fatalf("slot %s native Java=%+v Go=%x err=%v", slotHex, got, want, e)
			}
			if variant.version == 0 && variant.salt == nil {
				if other, exists := physical[got.NativeKey]; exists {
					t.Fatalf("slots %s and %s collide in native storage", other, slotHex)
				}
				physical[got.NativeKey] = slotHex
				if _, conditional := batch.words[slotHex]; conditional {
					sweepKeys[slotHex] = got.NativeKey
				} else {
					keys[slotHex] = got.NativeKey
				}
			} else {
				controls++
			}
		}
	}
	t.Logf("%d separate modeled sweep positions; no native balances inferred", len(sweepKeys))
	t.Logf("%d actual read positions matched original Storage/StorageRowCapsule; %d additional metadata controls; no raw mainnet state supplied", len(keys), controls)
	if path := os.Getenv("GOTRON_STORAGE_KEY_REPORT"); path != "" {
		if e = writeMeteringReport(path, map[string]any{"blockID": f.Block.BlockID, "parentID": f.ParentHeader.BlockID, "javaTronRevision": revision, "address": contract, "keysUsingLegacyLayout": keys, "conditionalSweepKeys": sweepKeys, "additionalControls": controls, "notVerified": []string{"native database values at parent", "full state coverage"}}); e != nil {
			t.Fatal(e)
		}
	}
}
