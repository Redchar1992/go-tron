package actuator

import (
	"errors"
	"testing"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

func storageWorld(t *testing.T, storage, key int64) (*vmExecutionState, []byte, []byte, []byte) {
	t.Helper()
	addr := addr21(9)
	st, _ := newState(t, addr, 1)
	meta := &core.SmartContract{ContractAddress: addr}
	checkVMError(t, st.Contracts.PutMetadata(meta))
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_OPTIMIZE_TVM_STORAGE"), storage))
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_OPTIMIZE_TVM_STORAGE_KEY"), key))
	hash, version, _ := state.ContractAddrHash(addr, meta)
	n, o := state.PhysicalStorageKeysFromHash(hash, version, [32]byte{})
	return voteWorld(st), addr, append([]byte("sr/"), n[:]...), append([]byte("sr/"), o[:]...)
}

func TestTVMStorageLegacyProtection(t *testing.T) {
	for _, tc := range []struct {
		name             string
		storage, key     int64
		migrate, timeout bool
	}{
		{"99 migrates", 1, 0, true, false}, {"102 protects", 0, 1, false, true}, {"both protect", 1, 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, addr, newKey, oldKey := storageWorld(t, tc.storage, tc.key)
			value := [32]byte{31: 42}
			checkVMError(t, w.st.DB.Put(oldKey, value[:]))
			snap := w.Snapshot()
			if v, present, err := w.TVMStorage(addr, [32]byte{}); err != nil || !present || v != value {
				t.Fatal(v, present, err)
			}
			// Different high halves map to one legacy v0 physical row.
			alias := [32]byte{0: 1}
			if v, present, err := w.TVMStorage(addr, alias); errors.Is(err, tvm.ErrOutOfTime) != tc.timeout || present || v != [32]byte{} {
				t.Fatal(v, present, err)
			}
			w.RevertToSnapshot(snap)
			if v, present, err := w.TVMStorage(addr, alias); err != nil || !present || v != value {
				t.Fatal("alias owner survived revert", v, present, err)
			}
			w = voteWorld(w.st)
			if _, _, err := w.TVMStorage(addr, [32]byte{}); err != nil {
				t.Fatal(err)
			}
			checkVMError(t, w.Flush())
			if present, err := w.st.DB.Has(newKey); err != nil || present != tc.migrate {
				t.Fatal("new row", present, err)
			}
			if present, err := w.st.DB.Has(oldKey); err != nil || present == tc.migrate {
				t.Fatal("old row", present, err)
			}
			if writes, _ := w.storageDelta(); len(writes) != 0 {
				t.Fatal("read migration leaked into SSTORE receipt")
			}
		})
	}
}

func TestTVMStorageOptimizedCommitAndTombstone(t *testing.T) {
	for _, preexisting := range []bool{true, false} {
		w, addr, newKey, oldKey := storageWorld(t, 0, 1)
		legacy, newValue := [32]byte{31: 11}, [32]byte{31: 22}
		checkVMError(t, w.st.DB.Put(oldKey, legacy[:]))
		want := legacy
		if preexisting {
			checkVMError(t, w.st.DB.Put(newKey, newValue[:]))
			want = newValue
		}
		slot := [32]byte{}
		if v, ok, err := w.TVMStorage(addr, slot); err != nil || !ok || v != want {
			t.Fatal(v, ok, err)
		}
		w.SetStorage(addr, slot, [32]byte{})
		if v, ok, err := w.TVMStorage(addr, slot); err != nil || !ok || v != [32]byte{} {
			t.Fatal("local zero lost", v, ok, err)
		}
		checkVMError(t, w.Flush())
		if v, err := w.st.DB.Get(newKey); err != nil || len(v) != 32 || [32]byte(v) != [32]byte{} {
			t.Fatal("missing optimized tombstone", v, err)
		}
		if ok, err := w.st.DB.Has(oldKey); err != nil || ok != preexisting {
			t.Fatal("incorrect legacy deletion", ok, err)
		}
		if !preexisting {
			checkVMError(t, w.st.DB.Put(oldKey, legacy[:]))
		}
		next := voteWorld(w.st)
		next.provider = storageSource{one: legacy, empty: newValue}
		if v, ok, err := next.TVMStorage(addr, slot); err != nil || ok || v != [32]byte{} {
			t.Fatal("tombstone fell through", v, ok, err)
		}
		if v, ok, err := next.TVMStorage(addr, [32]byte{0: 1}); err != nil || !ok || v != legacy {
			t.Fatal("tombstone incorrectly claimed legacy row", v, ok, err)
		}
	}
}

func TestTVMStorageAliasOpcodeFault(t *testing.T) {
	w, addr, _, oldKey := storageWorld(t, 0, 1)
	value := [32]byte{31: 1}
	checkVMError(t, w.st.DB.Put(oldKey, value[:]))
	for _, op := range []tvm.OpCode{tvm.SLOAD, tvm.SSTORE} {
		code := append([]byte{0x60, 0, byte(tvm.SLOAD), 0x7f, 1}, make([]byte, 31)...)
		code = append(code, byte(op), 0)
		world := voteWorld(w.st)
		evm := tvm.NewEVM(world, tvm.BlockContext{}, tvm.LatestVMConfig())
		r := evm.Execute(&tvm.Contract{Self: addr, CodeAddr: addr, Code: code}, nil, 50000)
		if !errors.Is(r.Err, tvm.ErrOutOfTime) || r.EnergyUsed != 50000 {
			t.Fatalf("op %x: %+v", op, r)
		}
	}
}

func TestTVMStorageLegacyOnly(t *testing.T) {
	w, addr, newKey, oldKey := storageWorld(t, 0, 0)
	value := [32]byte{31: 1}
	checkVMError(t, w.st.DB.Put(oldKey, value[:]))
	checkVMError(t, w.st.DB.Put(newKey, make([]byte, 32)))
	if v, ok, err := w.TVMStorage(addr, [32]byte{}); err != nil || !ok || v != value {
		t.Fatal(v, ok, err)
	}
	checkVMError(t, w.Flush())
	if _, err := w.st.DB.Get(oldKey); err != nil {
		t.Fatal("legacy read migrated")
	}
}

// The first slot owns the v0 suffix through a successful NEW read. Its
// alias must not probe an unavailable legacy point under #99 alone.
func TestTVMStorageAliasReadSet(t *testing.T) {
	for _, protect := range []int64{0, 1} {
		w, addr, newKey, oldKey := storageWorld(t, 1, protect)
		value := [32]byte{31: 7}
		checkVMError(t, w.st.DB.Put(newKey, value[:]))
		checkVMError(t, w.st.DB.Put(oldKey, []byte{1})) // invalid width detects a read
		if v, ok, err := w.TVMStorage(addr, [32]byte{}); err != nil || !ok || v != value {
			t.Fatal(v, ok, err)
		}
		v, ok, err := w.TVMStorage(addr, [32]byte{0: 2})
		if ok || v != ([32]byte{}) || (err != nil) != (protect == 1) {
			t.Fatal(protect, v, ok, err)
		}
	}
}

func TestLegacyAliasForkOnAbsentSlots(t *testing.T) {
	for _, n := range []int{18, 19} {
		w, addr, _, _ := storageWorld(t, 0, 0)
		checkVMError(t, w.st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000))
		votes := make([]byte, 27)
		for i := 0; i < n; i++ {
			votes[i] = 1
		}
		checkVMError(t, w.st.DB.Put([]byte("p/FORK_VERSION_38"), votes))
		before := w.Snapshot()
		if _, ok, err := w.TVMStorage(addr, [32]byte{}); ok || err != nil {
			t.Fatal(ok, err)
		}
		alias := [32]byte{0: 1}
		if _, _, err := w.TVMStorage(addr, alias); errors.Is(err, tvm.ErrOutOfTime) != (n == 19) {
			t.Fatalf("votes=%d err=%v", n, err)
		}
		w.RevertToSnapshot(before)
		if _, _, err := w.TVMStorage(addr, alias); err != nil {
			t.Fatal("owner survived rollback", err)
		}
		// A write to the other key must also check ownership.
		code := []byte{0x60, 1, 0x60, 0, byte(tvm.SSTORE)}
		r := tvm.NewEVM(w, tvm.BlockContext{}, tvm.LatestVMConfig()).Execute(&tvm.Contract{Self: addr, Code: code}, nil, 50000)
		if errors.Is(r.Err, tvm.ErrOutOfTime) != (n == 19) || (n == 18 && r.Err != nil) {
			t.Fatal(n, r.Err)
		}
	}
}

func TestNestedStorageTimeout(t *testing.T) {
	for _, op := range []tvm.OpCode{tvm.CALL, tvm.CALLTOKEN, tvm.CREATE} {
		w, child, _, _ := storageWorld(t, 0, 0)
		root := addr21(44)
		checkVMError(t, w.st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000))
		checkVMError(t, w.st.DB.Put([]byte("p/FORK_VERSION_38"), []byte{1}))
		// SSTORE(0,1) then SLOAD(2^248) hits the same legacy row.
		body := append([]byte{0x60, 1, 0x60, 0, 0x55, 0x7f, 1}, make([]byte, 31)...)
		body = append(body, 0x54)
		var code []byte
		if op == tvm.CREATE {
			n := byte(len(body))
			code = append([]byte{0x60, n, 0x60, 15, 0x60, 0, 0x39, 0x60, n, 0x60, 0, 0x60, 0, 0xf0, 0}, body...)
		} else {
			checkVMError(t, w.st.Contracts.PutCode(child, body))
			code = []byte{0x60, 0, 0x60, 0, 0x60, 0, 0x60, 0}
			if op == tvm.CALLTOKEN {
				code = append(code, 0x62, 0x0f, 0x42, 0x41)
			}
			code = append(code, 0x60, 0, 0x73)
			code = append(code, child[1:]...)
			code = append(code, 0x62, 1, 0x86, 0xa0, byte(op), 0)
		}
		r := tvm.NewEVM(w, tvm.BlockContext{}, tvm.LatestVMConfig()).Execute(&tvm.Contract{Self: root, Code: code}, nil, 300000)
		if !errors.Is(r.Err, tvm.ErrOutOfTime) || r.EnergyUsed != 300000 {
			t.Fatalf("op=%x result=%+v", op, r)
		}
		if writes, _ := w.storageDelta(); len(writes) != 0 {
			t.Fatalf("op=%x leaked writes %v", op, writes)
		}
	}
}

func TestLegacyAliasUsesConstructorVersion(t *testing.T) {
	owner := addr21(70)
	st, _ := newState(t, owner, 1)
	checkVMError(t, st.Properties.SaveLatestBlockHeaderTimestamp(1_700_000_000_000))
	checkVMError(t, st.DB.Put([]byte("p/FORK_VERSION_38"), []byte{1}))
	checkVMError(t, st.Properties.PutInt64([]byte("ALLOW_TVM_COMPATIBLE_EVM"), 1))
	w := voteWorld(st)
	w.root = owner
	checkVMError(t, w.prepareDeployment(&core.SmartContract{}))
	// Version one hashes each slot before taking its suffix.
	for _, slot := range [][32]byte{{}, {0: 1}} {
		if _, _, err := w.TVMStorage(owner, slot); err != nil {
			t.Fatal(err)
		}
	}
}
