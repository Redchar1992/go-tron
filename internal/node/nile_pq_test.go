package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Public gRPC GetBlockById preserves field 6, which is missing from the
// legacy JSON projection. The first transfer uses only FN_DSA_512.
func TestNilePQPermission(t *testing.T) {
	data, err := os.ReadFile("testdata/nile-pq-73878204.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ ID, TxID, Wire string }
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(f.Wire)
	if err != nil {
		t.Fatal(err)
	}
	b := new(core.Block)
	if err := proto.Unmarshal(raw, b); err != nil {
		t.Fatal(err)
	}
	if validateBlock(b) != nil || hex.EncodeToString(localBlockID(t, b)) != f.ID || f.ID != "0000000004674abce39070a7920c4a5f2dcf411fd5415ec5bec87c7f7f90ad49" || len(b.Transactions) != 8 {
		t.Fatal("wrong PQ block")
	}
	tx := b.Transactions[0]
	if hex.EncodeToString(actuator.TxID(tx)) != f.TxID || len(tx.Signature) != 0 {
		t.Fatal("wrong auth channel")
	}
	owner, err := actuator.TransactionOwner(tx)
	if err != nil {
		t.Fatal(err)
	}
	st := state.New(db.NewDatabase(db.NewMemKV()))
	for k, v := range map[string]int64{"TOTAL_SIGN_NUM": 5, "LATEST_BLOCK_HEADER_TIMESTAMP": b.BlockHeader.RawData.Timestamp - 3000, "MAINTENANCE_TIME_INTERVAL": 21600000, "ALLOW_FN_DSA_512": 1} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	// Use a controlled parent with the observed owner as the only permission key.
	if err := st.Accounts.Put(&core.Account{Address: owner, OwnerPermission: &core.Permission{Threshold: 1, Keys: []*core.Key{{Address: owner, Weight: 1}}}}); err != nil {
		t.Fatal(err)
	}
	check := func(x *core.Transaction) error {
		p, err := actuator.CheckNileBlockPermissions(st, []*core.Transaction{x})
		if err == nil && (p.Signatures != 1 || p.Transactions != 1) {
			t.Fatal("wrong signature count")
		}
		return err
	}
	if err := check(tx); err != nil {
		t.Fatal(err)
	}
	if validateBlock(b) != nil {
		t.Fatal("authorization changed the original message")
	}
	if _, err := actuator.CheckBlockPermissions(st, []*core.Transaction{tx}); err == nil {
		t.Fatal("legacy path changed")
	}
	changed := proto.CloneOf(tx)
	changed.RawData.Timestamp++
	if check(changed) == nil {
		t.Fatal("wrong message accepted")
	}
	missing := proto.CloneOf(tx)
	missing.ProtoReflect().SetUnknown(nil)
	if !bytes.Equal(actuator.TxID(missing), actuator.TxID(tx)) || check(missing) == nil {
		t.Fatal("txID alone authorized a transfer")
	}
	if bandwidth.ActivationTransactionSizeDiscountingPQ(tx) != bandwidth.ActivationTransactionSize(missing) {
		t.Fatal("wrong PQ activation size")
	}
	withOther := proto.CloneOf(tx)
	unknown := bytes.Clone(withOther.ProtoReflect().GetUnknown())
	withOther.ProtoReflect().SetUnknown(append(unknown, 0x3a, 0x01, 0x01))
	if bandwidth.ActivationTransactionSizeDiscountingPQ(withOther) != bandwidth.ActivationTransactionSize(missing)+3 {
		t.Fatal("unexpected discount for a different field")
	}
	// A malformed tail disables all discounts, including a valid field 6.
	malformed := proto.CloneOf(tx)
	malformed.ProtoReflect().SetUnknown(append(bytes.Clone(unknown), 0x32, 0x01))
	if check(malformed) == nil || bandwidth.ActivationTransactionSizeDiscountingPQ(malformed) != bandwidth.ActivationTransactionSize(malformed) {
		t.Fatal("malformed wire suffix accepted")
	}
	if err := st.Properties.PutInt64([]byte("ALLOW_FN_DSA_512"), 0); err != nil {
		t.Fatal(err)
	}
	if check(tx) == nil {
		t.Fatal("signature accepted before activation")
	}
}

// The public #73860209 header uses a delegated witness key. The fixture
// contains a signed header only. Supply the parent permission independently.
func TestNilePQWitness(t *testing.T) {
	raw, err := os.ReadFile("testdata/nile-header-73860209.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ ID, Permission, Header string }
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	wire, err := hex.DecodeString(f.Header)
	if err != nil {
		t.Fatal(err)
	}
	h := new(core.BlockHeader)
	if err = proto.Unmarshal(wire, h); err != nil {
		t.Fatal(err)
	}
	b := &core.Block{BlockHeader: h}
	if f.ID != "000000000467047150faf3d1387a9c6e0096e037b30dac5af865b4496604ea3e" || hex.EncodeToString(localBlockID(t, b)) != f.ID || len(h.GetWitnessSignature()) != 0 {
		t.Fatal("wrong signed header")
	}
	key, err := hex.DecodeString(f.Permission)
	if err != nil {
		t.Fatal(err)
	}
	witness := h.GetRawData().GetWitnessAddress()
	if bytes.Equal(witness, key) {
		t.Fatal("expected delegated key")
	}
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	m.nileLedger = true
	enable := func(flag string, v int64) {
		t.Helper()
		if err := m.state.Properties.PutInt64([]byte(flag), v); err != nil {
			t.Fatal(err)
		}
	}
	enable("ALLOW_MULTI_SIGN", 1)
	enable("ALLOW_FN_DSA_512", 1)
	give := func(k []byte) {
		t.Helper()
		if err := m.state.Accounts.Put(&core.Account{Address: witness, WitnessPermission: &core.Permission{Threshold: 1, Keys: []*core.Key{{Address: k, Weight: 1}}}}); err != nil {
			t.Fatal(err)
		}
	}
	give(key)
	if err := m.checkCheckpointAdmission(b); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wrong header", "mixed channels", "duplicate", "missing", "bad signature", "inactive", "wrong permission"} {
		t.Run(name, func(t *testing.T) {
			x := proto.CloneOf(b)
			h := x.BlockHeader
			fields := bytes.Clone(h.ProtoReflect().GetUnknown())
			switch name {
			case "wrong header":
				h.RawData.Timestamp++
			case "mixed channels":
				h.WitnessSignature = make([]byte, 65)
			case "duplicate":
				h.ProtoReflect().SetUnknown(append(fields, fields...))
			case "missing":
				h.ProtoReflect().SetUnknown(nil)
			case "bad signature":
				fields[len(fields)-8] ^= 1
				h.ProtoReflect().SetUnknown(fields)
			case "inactive":
				enable("ALLOW_FN_DSA_512", 0)
				defer enable("ALLOW_FN_DSA_512", 1)
			case "wrong permission":
				give(witness)
				defer give(key)
			}
			if err := m.checkCheckpointAdmission(x); err == nil {
				t.Fatal("invalid header accepted")
			}
		})
	}
}
