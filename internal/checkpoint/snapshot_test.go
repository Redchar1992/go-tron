package checkpoint

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"

	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestSnapshotTVMProposalAbsence(t *testing.T) {
	for _, name := range []string{"ALLOW_TVM_OSAKA", "ALLOW_TVM_SELFDESTRUCT_RESTRICTION"} {
		t.Run(name, func(t *testing.T) {
			key := []byte(name)
			s := &Snapshot{portable: true, data: newReadSet(Anchor{})}
			s.data.Points[rawKey("properties", key)] = nil
			props := state.New(db.NewDatabase(s)).Properties
			if v, found, err := props.GetInt64(key); err != nil || found || v != 0 || s.Fault() != nil {
				t.Fatalf("known absence: value=%d found=%t err=%v fault=%v", v, found, err, s.Fault())
			}

			unknown := &Snapshot{portable: true, data: newReadSet(Anchor{})}
			props = state.New(db.NewDatabase(unknown)).Properties
			if _, _, err := props.GetInt64(key); err == nil || unknown.Fault() == nil {
				t.Fatalf("uncaptured point: err=%v fault=%v", err, unknown.Fault())
			}
		})
	}
}

func TestSnapshotFrozenTimeAndBooleanDomains(t *testing.T) {
	for _, value := range []int64{3, -1} {
		s := &Snapshot{portable: true, data: newReadSet(Anchor{})}
		s.data.Points[rawKey("properties", []byte("MIN_FROZEN_TIME"))] = be(value)[4:]
		if b, err := s.Get([]byte("p/MIN_FROZEN_TIME")); err != nil || !bytes.Equal(b, be(value)) {
			t.Fatal(value, b, err)
		}
	}
	for _, name := range []string{"ALLOW_OPTIMIZE_TVM_STORAGE", "ALLOW_OPTIMIZE_TVM_STORAGE_KEY", "ALLOW_TVM_VOTE_POWER_OPTIMIZATION"} {
		for _, invalid := range []int64{2, -1} {
			s := &Snapshot{portable: true, data: newReadSet(Anchor{})}
			s.data.Points[rawKey("properties", []byte(name))] = be(invalid)
			if _, err := s.Get([]byte("p/" + name)); err == nil || s.Fault() == nil {
				t.Fatal(name, invalid, "accepted")
			}
		}
	}
}

func TestSnapshotHistoryRowSelection(t *testing.T) {
	addr, _ := hex.DecodeString(block.HistoryAddress)
	slot := block.HistorySlot(6438)
	meta := &core.SmartContract{ContractAddress: addr}
	capsule, err := proto.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	hash, version, _ := state.ContractAddrHash(addr, meta)
	n, o := state.PhysicalStorageKeysFromHash(hash, version, slot)
	key := append(append([]byte("s/"), addr...), slot[:]...)
	old, newValue := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	for _, tc := range []struct {
		flag      int64
		row, want []byte
	}{
		{0, newValue, old}, {1, nil, old}, {1, newValue, newValue}, {1, make([]byte, 32), nil},
	} {
		s := &Snapshot{portable: true, data: newReadSet(Anchor{})}
		points := s.data.Points
		points[rawKey("contract", addr)] = capsule
		points[rawKey("properties", []byte("ALLOW_OPTIMIZE_TVM_STORAGE"))] = nil
		points[rawKey("properties", []byte("ALLOW_OPTIMIZE_TVM_STORAGE_KEY"))] = be(tc.flag)
		points[rawKey("storage-row", o[:])] = old
		points[rawKey("storage-row", n[:])] = tc.row
		got, err := s.Get(key)
		if !bytes.Equal(got, tc.want) || errors.Is(err, db.ErrNotFound) != (tc.want == nil) || s.Fault() != nil {
			t.Fatal(tc, got, err)
		}
	}
}
