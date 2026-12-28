package state

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func newState() *State { return New(db.NewDatabase(db.NewMemKV())) }

func addr(b byte) []byte {
	a := make([]byte, 21)
	a[0] = 0x41
	a[20] = b
	return a
}

func TestAccountRoundTrip(t *testing.T) {
	s := newState()
	a := &core.Account{Address: addr(7), Balance: 12345}
	if err := s.Accounts.Put(a); err != nil {
		t.Fatal(err)
	}
	got, err := s.Accounts.Get(addr(7))
	if err != nil {
		t.Fatal(err)
	}
	if got.GetBalance() != 12345 || !bytes.Equal(got.GetAddress(), addr(7)) {
		t.Fatalf("got %+v", got)
	}
	if has, _ := s.Accounts.Has(addr(7)); !has {
		t.Fatal("Has = false, want true")
	}
}

func TestAccountMissing(t *testing.T) {
	s := newState()
	if _, err := s.Accounts.Get(addr(9)); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if has, _ := s.Accounts.Has(addr(9)); has {
		t.Fatal("Has = true, want false")
	}
}

func TestAccountAndWitnessNamespacesDoNotCollide(t *testing.T) {
	s := newState()
	if err := s.Accounts.Put(&core.Account{Address: addr(1), Balance: 100}); err != nil {
		t.Fatal(err)
	}
	if err := s.Witnesses.Put(&core.Witness{Address: addr(1), VoteCount: 5}); err != nil {
		t.Fatal(err)
	}
	// same address byte, different stores — must not clobber each other
	a, err := s.Accounts.Get(addr(1))
	if err != nil || a.GetBalance() != 100 {
		t.Fatalf("account = %+v, err %v", a, err)
	}
	w, err := s.Witnesses.Get(addr(1))
	if err != nil || w.GetVoteCount() != 5 {
		t.Fatalf("witness = %+v, err %v", w, err)
	}
}

func TestContractMetadataRoundTrip(t *testing.T) {
	s := newState()
	meta := &core.SmartContract{
		OriginAddress:              addr(1),
		ContractAddress:            addr(2),
		ConsumeUserResourcePercent: 35,
		OriginEnergyLimit:          12345,
	}
	if err := s.Contracts.PutMetadata(meta); err != nil {
		t.Fatal(err)
	}
	got, err := s.Contracts.GetMetadata(addr(2))
	if err != nil {
		t.Fatal(err)
	}
	if got.GetConsumeUserResourcePercent() != 35 || got.GetOriginEnergyLimit() != 12345 ||
		!bytes.Equal(got.GetOriginAddress(), addr(1)) {
		t.Fatalf("metadata = %+v", got)
	}
}

func TestRevokeRollsBackStateWrites(t *testing.T) {
	s := newState()
	_ = s.Accounts.Put(&core.Account{Address: addr(2), Balance: 1})
	s.DB.BuildSession()
	_ = s.Accounts.Put(&core.Account{Address: addr(2), Balance: 999})
	s.DB.Revoke()
	got, _ := s.Accounts.Get(addr(2))
	if got.GetBalance() != 1 {
		t.Fatalf("balance after revoke = %d, want 1", got.GetBalance())
	}
}

func TestStorageStoreOptimized48ByteKeyAndTombstone(t *testing.T) {
	s := newState()
	// Exact Nile USDT contract & balances[41bb6724...] vector (java-tron PR #7007).
	usdt, _ := hex.DecodeString("41eca9bc828a3005b9a3b909f2cc5c2a54794de05f")
	if err := s.Contracts.PutMetadata(&core.SmartContract{
		ContractAddress: usdt,
		Version:         0,
	}); err != nil {
		t.Fatal(err)
	}
	var slot [32]byte
	slotRaw, _ := hex.DecodeString("703620b9bdd7830db819b4d6a9cac23e38f85895b6756b345964516a12124117")
	copy(slot[:], slotRaw)

	newKey, oldKey, ok := s.Storage.physicalKeys(usdt, slot)
	if !ok {
		t.Fatal("physicalKeys failed")
	}
	wantNewKey := "e5ae81f06c9c17dc72c8bb1b0a1016947741695b0795a21e955c18f3bc94682a96642939f5aa7e89efb64d353d03a280"
	if got := hex.EncodeToString(newKey[:]); got != wantNewKey {
		t.Fatalf("48-byte key = %s, want %s", got, wantNewKey)
	}

	var legacyVal, newVal, zeroVal [32]byte
	legacyVal[31] = 0x11
	newVal[31] = 0x22

	// 1. Legacy 32-byte fallback when 48-byte key is absent.
	if err := s.DB.Put(nsKey(rawStoragePrefix, oldKey[:]), legacyVal[:]); err != nil {
		t.Fatal(err)
	}
	if got, present, err := s.Storage.Get(usdt, slot); err != nil || !present || got != legacyVal {
		t.Fatalf("legacy fallback = (%x, %v, %v), want (%x, true, nil)", got, present, err, legacyVal)
	}

	// 2. 48-byte optimized key supersedes legacy 32-byte key.
	if err := s.DB.Put(nsKey(rawStoragePrefix, newKey[:]), newVal[:]); err != nil {
		t.Fatal(err)
	}
	if got, present, err := s.Storage.Get(usdt, slot); err != nil || !present || got != newVal {
		t.Fatalf("48-byte read = (%x, %v, %v), want (%x, true, nil)", got, present, err, newVal)
	}

	// 3. Explicit all-zero tombstone under 48-byte key suppresses legacy fallback.
	if err := s.DB.Put(nsKey(rawStoragePrefix, newKey[:]), zeroVal[:]); err != nil {
		t.Fatal(err)
	}
	if got, present, err := s.Storage.Get(usdt, slot); err != nil || present || got != zeroVal {
		t.Fatalf("48-byte tombstone = (%x, %v, %v), want (zero, false, nil)", got, present, err)
	}

	// 4. Delete clears s/, 48-byte sr/, and 32-byte sr/ so legacy value cannot resurrect.
	if err := s.DB.Put(nsKey(rawStoragePrefix, newKey[:]), newVal[:]); err != nil {
		t.Fatal(err)
	}
	if err := s.Storage.Delete(usdt, slot); err != nil {
		t.Fatal(err)
	}
	if got, present, err := s.Storage.Get(usdt, slot); err != nil || present || got != zeroVal {
		t.Fatalf("after Delete = (%x, %v, %v), want (zero, false, nil)", got, present, err)
	}
}

func TestStoragePhysicalKeysCacheInvalidation(t *testing.T) {
	s := New(db.NewDatabase(db.NewMemKV()))
	addr := make([]byte, 21)
	addr[0] = 0x41
	addr[20] = 0x77
	meta := &core.SmartContract{ContractAddress: addr, Version: 1}
	if err := s.Contracts.PutMetadata(meta); err != nil {
		t.Fatal(err)
	}
	var slot, val [32]byte
	slot[31] = 3
	val[31] = 0xab
	newKey, _, ok := s.Storage.physicalKeys(addr, slot)
	if !ok {
		t.Fatal("physicalKeys returned ok=false")
	}
	if err := s.DB.Put(nsKey(rawStoragePrefix, newKey[:]), val[:]); err != nil {
		t.Fatal(err)
	}
	// First committed read populates physCache; second hits cache.
	for i := 0; i < 2; i++ {
		if got, present, err := s.Storage.Get(addr, slot); err != nil || !present || got != val {
			t.Fatalf("read %d = (%x, %v, %v), want (%x, true, nil)", i, got, present, err, val)
		}
	}
	// Overlay DeleteMetadata inside a session must immediately hide sr/ fallback,
	// and Revoke must restore visibility.
	s.DB.BuildSession()
	if err := s.Contracts.DeleteMetadata(addr); err != nil {
		t.Fatal(err)
	}
	if _, present, err := s.Storage.Get(addr, slot); err != nil || present {
		t.Fatalf("after overlay DeleteMetadata: present=%v err=%v, want false/nil", present, err)
	}
	s.DB.Revoke()
	if got, present, err := s.Storage.Get(addr, slot); err != nil || !present || got != val {
		t.Fatalf("after Revoke: (%x, %v, %v), want (%x, true, nil)", got, present, err, val)
	}
	// Committed DeleteMetadata must permanently invalidate cached physical keys.
	if err := s.Contracts.DeleteMetadata(addr); err != nil {
		t.Fatal(err)
	}
	if _, present, err := s.Storage.Get(addr, slot); err != nil || present {
		t.Fatalf("after committed DeleteMetadata: present=%v err=%v, want false/nil", present, err)
	}
}
