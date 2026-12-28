package state

import (
	"encoding/hex"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
)

func TestPropertyGetInt64LegacyMainnetJavaSerializedLong(t *testing.T) {
	store := New(db.NewDatabase(db.NewMemKV()))
	// Exact 82-byte value persisted on live TRON Mainnet since 2018 genesis.
	raw, err := hex.DecodeString("aced00057372000e6a6176612e6c616e672e4c6f6e673b8be490cc8f23df0200014a000576616c7565787200106a6176612e6c616e672e4e756d62657286ac951d0b94e08b02000078700000000001499700")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Put([]byte("p/MAINTENANCE_TIME_INTERVAL"), raw); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.Properties.GetInt64([]byte("MAINTENANCE_TIME_INTERVAL"))
	if err != nil || !ok || got != 21_600_000 {
		t.Fatalf("GetInt64(MAINTENANCE_TIME_INTERVAL) = (%d, %v, %v), want (21600000, true, nil)", got, ok, err)
	}
	iv, err := store.Properties.MaintenanceTimeInterval()
	if err != nil || iv != 21_600_000 {
		t.Fatalf("MaintenanceTimeInterval() = (%d, %v), want (21600000, nil)", iv, err)
	}

	// Corrupted 82-byte payload with wrong header must still fail closed.
	corrupt := append([]byte(nil), raw...)
	corrupt[0] ^= 0xff
	if err := store.DB.Put([]byte("p/MAINTENANCE_TIME_INTERVAL"), corrupt); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Properties.GetInt64([]byte("MAINTENANCE_TIME_INTERVAL")); err == nil {
		t.Fatal("expected corrupted 82-byte property to fail")
	}
}
