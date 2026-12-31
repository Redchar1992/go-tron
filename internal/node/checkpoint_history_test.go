package node

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// The system runtime and deployer are pinned independently to v37 and two
// node observations. The old value here is deliberately a synthetic sentinel.
func historyControl(t *testing.T, s nativeStores, child bool, parent []byte) {
	t.Helper()
	addr, _ := hex.DecodeString("410000f90827f1c53a10cb7a02335b175320002935")
	origin, _ := hex.DecodeString("413462413af4609098e1e27a490f554f260213d685")
	code, _ := hex.DecodeString("3373fffffffffffffffffffffffffffffffffffffffe14604657602036036042575f35600143038111604257611fff81430311604257611fff9006545f5260205ff35b5f5ffd5b5f35611fff60014303065500")
	s.add("properties", []byte("BLOCK_HASH_HISTORY_INSTALLED"), n64(1))
	s.add("properties", []byte("ALLOW_TVM_SHANGHAI"), n64(1))
	s.add("account", addr, enc(t, &core.Account{Address: addr, Type: core.AccountType_Contract}))
	s.add("contract", addr, enc(t, &core.SmartContract{ContractAddress: addr, OriginAddress: origin, Name: "BlockHashHistory", ConsumeUserResourcePercent: 100}))
	s.add("code", addr, code)
	key := append(bytes.Clone(crypto.Keccak256(addr)[:16]), make([]byte, 16)...)
	key[30], key[31] = 0x19, 0x26 // 86495207 % 8191 = 6438
	value := bytes.Repeat([]byte{0xa5}, 32)
	if child {
		value = parent
	}
	s.add("storage-row", key, value)
}

func checkHistoryFirstCall(t *testing.T, p replay.BlockFixture, pb, child *core.Block, dir string, signer *crypto.BlockSigner) {
	t.Helper()
	for _, gate := range []int64{1, 0, 2} {
		t.Run(fmt.Sprintf("system getter sees the parent before tx zero Shanghai=%d", gate), func(t *testing.T) {
			src, e := checkpoint.Open(dir, checkpoint.Anchor{Number: p.Number, ID: p.BlockID, Timestamp: p.Timestamp})
			if e != nil {
				t.Fatal(e)
			}
			defer src.Close()
			o := &checkpointOverlay{Snapshot: src, read: map[string]bool{}, writes: map[string]db.Mutation{}}
			m := NewManager(db.NewDatabase(o), 0)
			m.checkpointAdmission = true
			if gate != 1 {
				// Controlled alternative parent. The header version is still v37.
				m.db.BuildSession()
				if err := m.state.Properties.PutInt64([]byte("ALLOW_TVM_SHANGHAI"), gate); err != nil {
					t.Fatal(err)
				}
			}
			if e = m.khaos.Start(pb); e != nil {
				t.Fatal(e)
			}
			b := proto.CloneOf(child)
			b.Transactions = b.Transactions[1:]
			addr, _ := hex.DecodeString("410000f90827f1c53a10cb7a02335b175320002935")
			param, e := anypb.New(&core.TriggerSmartContract{OwnerAddress: checkpointTestKey(t, 11).Address(), ContractAddress: addr, Data: append(make([]byte, 24), n64(p.Number)...)})
			if e != nil {
				t.Fatal(e)
			}
			b.Transactions[0].RawData.Contract[0].Parameter = param
			b.Transactions[0].RawData.Contract[0].PermissionId = 0
			signCheckpointTx(t, b.Transactions[0], 11)
			h := b.BlockHeader
			h.RawData.TxTrieRoot, e = block.CalcTxTrieRoot(b.Transactions)
			if e != nil {
				t.Fatal(e)
			}
			digest, e := block.HeaderRawHash(h.RawData)
			if e != nil {
				t.Fatal(e)
			}
			h.WitnessSignature, e = signer.Sign(digest)
			if e != nil {
				t.Fatal(e)
			}
			var got []*actuator.Receipt
			m.SetReceiptSink(func(_ int64, rs []*actuator.Receipt) { got = rs })
			e = m.PushBlock(b)
			if gate == 2 {
				if e == nil || !strings.Contains(e.Error(), "invalid ALLOW_TVM_SHANGHAI") || len(got) != 0 {
					t.Fatalf("malformed Shanghai switch: %v", e)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			if len(got) != 1 {
				t.Fatalf("got %d VM receipts", len(got))
			}
			if gate == 0 {
				if got[0].Result != "ILLEGAL_OPERATION" || got[0].FaultOp != 0x5f || got[0].FaultPC != 33 {
					t.Fatalf("explicit Shanghai off ignored: %+v", got[0])
				}
				return
			}
			if got[0].Result != "SUCCESS" || got[0].BaseEnergy != 173 || !bytes.Equal(got[0].Return, h.RawData.ParentHash) || len(got[0].StorageWritesCopy()) != 0 {
				t.Logf("result=%s fault=%s pc=%d op=%x limit=%d base=%d", got[0].Result, got[0].VMError, got[0].FaultPC, got[0].FaultOp, got[0].EnergyLimit, got[0].BaseEnergy)
				t.Fatalf("first TVM getter returned %x, want %x; system write must be outside VM receipts", got[0].Return, h.RawData.ParentHash)
			}
		})
	}
}

// These are invocation controls only; versions do not stand in for the marker.
func TestMainnetContractBlockHistoryGate(t *testing.T) {
	for _, tc := range []struct {
		height, marker int64
		slot           int
		reject         bool
	}{
		{0, 1, -1, false}, {1, 0, -1, false}, {1, 1, 0, false}, {1, 2, -1, true},
		{8190, 1, 8189, false}, {8191, 1, 8190, false}, {8192, 1, 0, false},
	} {
		t.Run(fmt.Sprintf("block=%d/installed=%d", tc.height, tc.marker), func(t *testing.T) {
			m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
			seedHistoryIdentity(t, m, tc.marker)
			addr, _ := hex.DecodeString(block.HistoryAddress)
			parent := bytes.Repeat([]byte{27}, 32)
			m.db.BuildSession()
			got, e := m.writeCheckpointHistory(&core.BlockHeaderRaw{Number: tc.height, ParentHash: parent})
			if (e != nil) != tc.reject {
				t.Fatalf("gate result: %+v %v", got, e)
			}
			rows, err := m.db.Scan([]byte("s/"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.slot < 0 {
				if len(rows) != 0 || got != nil {
					t.Fatal("unexpected storage write")
				}
			} else {
				var slot [32]byte
				binary.BigEndian.PutUint64(slot[24:], uint64(tc.slot))
				val, ok, err := m.state.Storage.Get(addr, slot)
				if err != nil || !ok || len(rows) != 1 || !bytes.Equal(val[:], parent) || got == nil || got.Slot != uint64(tc.slot) {
					t.Fatalf("wrong history update: %+v %v", got, err)
				}
			}
			m.db.Revoke()
			if rs, err := m.db.Scan([]byte("s/")); err != nil || len(rs) != 0 {
				t.Fatalf("history write escaped rollback: %v", err)
			}
		})
	}
}

// Replay only the system action over real linked header inputs. This models
// successful installation, not a 8192-block transaction or state replay.
func TestMainnetContractBlockHistoryWrites(t *testing.T) {
	f, e := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if e != nil {
		t.Fatal(e)
	}
	target, e := f.SignedBlock()
	if e != nil {
		t.Fatal(e)
	}
	a, e := f.AuditHeaderAdmission(target)
	if e != nil || a == nil || a.HashHistory == nil {
		t.Fatalf("no linked history: %v", e)
	}
	headers, e := f.HistoryHeaders()
	if e != nil || len(headers) != 8192 {
		t.Fatalf("history count %d: %v", len(headers), e)
	}
	base := db.NewMemKV()
	m := NewManager(db.NewDatabase(base), 0)
	seedHistoryIdentity(t, m, 1)
	addr, _ := hex.DecodeString(block.HistoryAddress)
	for _, h := range headers[1:] {
		update, err := m.writeCheckpointHistory(h.RawData)
		if err != nil || update == nil || update.PreviousID != "" {
			t.Fatalf("early overwrite at %d: %+v %v", h.RawData.Number, update, err)
		}
	}
	parent := state.New(db.NewDatabase(base))
	for _, name := range []string{"ALLOW_TVM_SHANGHAI", "ALLOW_TVM_PRAGUE"} {
		if err := parent.Properties.PutInt64([]byte(name), 1); err != nil {
			t.Fatal(err)
		}
	}
	m.db.BuildSession()
	update, e := m.writeCheckpointHistory(target.BlockHeader.RawData)
	if e != nil {
		t.Fatal(e)
	}
	if e = verifyHistoryWindow(parent, m.state, update, a.HashHistory); e != nil || update.ParentRowsMatched != 8191 || update.GoChildRowsMatched != 8191 {
		t.Fatalf("wrong system rows %+v: %v", update, e)
	}
	t.Logf("system actions only: 8191 parent and child words, slot %d key %s replaced %s with %s", update.Slot, update.PhysicalKey, update.PreviousID, update.WrittenID)
	// A matching ring must not conceal disabled feature switches in the
	// native parent, even if none of the target transactions uses PUSH0.
	for _, name := range []string{"ALLOW_TVM_SHANGHAI", "ALLOW_TVM_PRAGUE"} {
		parent.DB.BuildSession()
		if err := parent.Properties.PutInt64([]byte(name), 0); err != nil {
			t.Fatal(err)
		}
		check := *update
		err := verifyHistoryWindow(parent, m.state, &check, a.HashHistory)
		parent.DB.Revoke()
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("contradictory native %s accepted: %v", name, err)
		}
	}
	// Not only the overwritten slot: both an unrelated missing word and a
	// different word must fail before a matching digest can be credited.
	for _, missing := range []bool{true, false} {
		m.db.BuildSession()
		if missing {
			e = m.state.Storage.Delete(addr, block.HistorySlot(123))
		} else {
			e = m.state.Storage.Put(addr, block.HistorySlot(123), [32]byte{1})
		}
		if e != nil {
			t.Fatal(e)
		}
		check := *update
		check.ParentRowsMatched, check.GoChildRowsMatched = 0, 0
		if e = verifyHistoryWindow(parent, m.state, &check, a.HashHistory); e == nil || check.ParentRowsMatched != 8191 || check.GoChildRowsMatched != 0 {
			t.Fatalf("wrong child ring accepted: %v", e)
		}
		m.db.Revoke()
	}
	update.PreviousID = update.WrittenID
	if e = verifyHistoryWindow(parent, m.state, update, a.HashHistory); e == nil {
		t.Fatal("accepted overwritten old ID")
	}
	m.db.Revoke()
	prior, present, e := m.state.Storage.Get(addr, block.HistorySlot(6438))
	if e != nil || !present || hex.EncodeToString(prior[:]) != a.HashHistory.PreviousID {
		t.Fatalf("failed to restore previous ID: %x %v", prior, e)
	}
}

func checkHistoryPortable(t *testing.T, fixture string, r *CheckpointReport, child nativeStores, pack, points map[string]json.RawMessage) {
	t.Helper()
	update := r.Settlement.HashHistory
	if update == nil || update.Slot != 6438 || update.WrittenID != r.ParentID || update.PreviousID != strings.Repeat("a5", 32) || update.ParentRowsMatched != 0 || update.GoChildRowsMatched != 0 {
		t.Fatalf("wrong scope for a one-row control: %+v", update)
	}
	key := "properties:" + hex.EncodeToString([]byte("BLOCK_HASH_HISTORY_INSTALLED"))
	off, _ := json.Marshal(n64(0))
	short, _ := json.Marshal(n64(1)[4:])
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{"unknown", nil, "unknown checkpoint point"},
		{"explicit-absence", json.RawMessage("null"), ""},
		{"zero", off, ""},
		{"short", short, "not a long"},
	} {
		t.Run("install-"+tc.name, func(t *testing.T) {
			data, rows := maps.Clone(pack), maps.Clone(points)
			if tc.raw == nil {
				delete(rows, key)
			} else {
				rows[key] = tc.raw
			}
			data["points"], _ = json.Marshal(rows)
			rr, e := CheckpointReplayFile(fixture, writeControlReadSet(t, data), "")
			if tc.want == "" {
				if e != nil || rr.Settlement == nil || rr.Settlement.HashHistory != nil {
					t.Fatalf("fabricated installation: %v", e)
				}
			} else if e == nil || !strings.Contains(e.Error(), tc.want) || rr.AcceptedTransactions != 0 {
				t.Fatalf("bad marker: %v", e)
			}
		})
	}
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrong native history missing=%t", missing), func(t *testing.T) {
			cut := maps.Clone(child)
			cut["storage-row"] = maps.Clone(child["storage-row"])
			raw, e := hex.DecodeString(update.PhysicalKey)
			if e != nil {
				t.Fatal(e)
			}
			if missing {
				delete(cut["storage-row"], string(raw))
			} else {
				cut.add("storage-row", raw, bytes.Repeat([]byte{0xa5}, 32))
			}
			dir := t.TempDir()
			saveStores(t, dir, cut)
			bad, e := CheckpointReplayFile(fixture, r.ParentReadSet, dir)
			want := "postState:" + hex.EncodeToString([]byte("s/")) + block.HistoryAddress + fmt.Sprintf("%064x", 6438)
			if e == nil || bad.BillsMatched != 2 || len(bad.Divergences) != 1 || bad.Divergences[0].Field != want {
				t.Fatalf("history mismatch not isolated: %v", e)
			}
		})
	}
}

func seedHistoryIdentity(t *testing.T, m *Manager, marker int64) {
	t.Helper()
	s := nativeStores{}
	historyControl(t, s, false, nil)

	addr, _ := hex.DecodeString("410000f90827f1c53a10cb7a02335b175320002935")
	meta := new(core.SmartContract)
	if e := proto.Unmarshal(s["contract"][string(addr)], meta); e != nil {
		t.Fatal(e)
	}
	if e := m.state.Contracts.PutMetadata(meta); e != nil {
		t.Fatal(e)
	}
	if e := m.state.Contracts.PutCode(addr, s["code"][string(addr)]); e != nil {
		t.Fatal(e)
	}
	if e := m.state.Properties.PutInt64([]byte("BLOCK_HASH_HISTORY_INSTALLED"), marker); e != nil {
		t.Fatal(e)
	}

}

type historyCheckpoint struct{ *db.MemKV }

func (*historyCheckpoint) CheckpointView() {}

func TestHistoryOptimizedPutWithoutPriorRead(t *testing.T) {
	for _, proposal := range []string{"ALLOW_OPTIMIZE_TVM_STORAGE", "ALLOW_OPTIMIZE_TVM_STORAGE_KEY"} {
		t.Run(proposal, func(t *testing.T) {
			m := NewManager(db.NewDatabase(&historyCheckpoint{db.NewMemKV()}), 0)
			seedHistoryIdentity(t, m, 1)
			addr, _ := hex.DecodeString(block.HistoryAddress)
			key := block.HistorySlot(6438)
			hash := crypto.Keccak256(addr)
			physical := append(bytes.Clone(hash[:16]), crypto.Keccak256(hash, key[:])...)
			oldKey := append([]byte("sr/"), hash[:16]...)
			oldKey = append(oldKey, key[16:]...)
			newKey := append([]byte("sr/"), physical...)
			old, prior, next := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
			if err := m.db.Put(oldKey, old); err != nil {
				t.Fatal(err)
			}
			if err := m.db.Put(newKey, prior); err != nil {
				t.Fatal(err)
			}
			if err := m.state.Properties.PutInt64([]byte(proposal), 1); err != nil {
				t.Fatal(err)
			}
			m.db.BuildSession()
			report, err := m.writeCheckpointHistory(&core.BlockHeaderRaw{Number: 86495208, ParentHash: next})
			if err != nil || report.PreviousID != hex.EncodeToString(prior) || report.PhysicalKey != hex.EncodeToString(physical) {
				t.Fatal(report, err)
			}
			if v, ok, err := m.state.Storage.Get(addr, key); err != nil || !ok || !bytes.Equal(v[:], next) {
				t.Fatal("stale history in child session", v, ok, err)
			}
			if v, err := m.db.Get(newKey); err != nil || !bytes.Equal(v, next) {
				t.Fatal(v, err)
			}
			if ok, err := m.db.Has(oldKey); err != nil || ok {
				t.Fatal("audit read protected legacy row", ok, err)
			}
			m.db.Revoke()
			if v, err := m.db.Get(oldKey); err != nil || !bytes.Equal(v, old) {
				t.Fatal("legacy rollback", v, err)
			}
			if v, err := m.db.Get(newKey); err != nil || !bytes.Equal(v, prior) {
				t.Fatal("optimized rollback", v, err)
			}
		})
	}
}
