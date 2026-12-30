package actuator

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/types/known/anypb"
)

func TestMainnetContractBlockRejectsIncompletePermissions(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if r, e := CheckBlockPermissions(st, nil); e != nil || r.Transactions != 0 {
		t.Fatal("empty block requires no permission state", e)
	}
	owner, err := crypto.NewBlockSignerHex(strings.Repeat("14", 32))
	if err != nil {
		t.Fatal(err)
	}
	p, err := anypb.New(&core.TransferContract{OwnerAddress: owner.Address()})
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TransferContract, Parameter: p}}}}
	sign := func() {
		sig, e := owner.Sign(TxID(tx))
		if e != nil {
			t.Fatal(e)
		}
		tx.Signature = [][]byte{sig}
	}
	sign()
	reject := func(msg string) {
		t.Helper()
		if r, e := CheckBlockPermissions(st, []*core.Transaction{tx}); e == nil || r != nil || !strings.Contains(e.Error(), msg) {
			t.Fatalf("expected %q rejection, got %v", msg, e)
		}
	}
	set := func(name string, v int64) {
		t.Helper()
		if e := st.Properties.PutInt64([]byte(name), v); e != nil {
			t.Fatal(e)
		}
	}
	reject("TOTAL_SIGN_NUM")
	for _, n := range []int64{-1, 0, math.MaxInt32 + 1} {
		set("TOTAL_SIGN_NUM", n)
		reject("TOTAL_SIGN_NUM")
	}
	set("TOTAL_SIGN_NUM", 5)
	reject("LATEST_BLOCK_HEADER_TIMESTAMP")
	set("LATEST_BLOCK_HEADER_TIMESTAMP", 1_796_000_000_000)
	reject("MAINTENANCE_TIME_INTERVAL")
	for _, n := range []int64{-1, 0} {
		set("MAINTENANCE_TIME_INTERVAL", n)
		reject("MAINTENANCE_TIME_INTERVAL")
	}
	set("MAINTENANCE_TIME_INTERVAL", 21_600_000)
	for _, n := range []int{1023, 1024, 1025} {
		if e := st.DB.Put([]byte("p/FORK_VERSION_27"), bytes.Repeat([]byte{1}, n)); e != nil {
			t.Fatal(e)
		}
		if n > 1024 {
			reject("FORK_VERSION_27")
		} else if r, e := CheckBlockPermissions(st, []*core.Transaction{tx}); e != nil || !r.DuplicateByAddress {
			t.Fatalf("stats size %d: %v", n, e)
		}
	}
	if e := st.DB.Put([]byte("p/FORK_VERSION_27"), bytes.Repeat([]byte{1}, 27)); e != nil {
		t.Fatal(e)
	}
	tx.RawData.Contract[0].PermissionId = 2
	sign()
	reject("ACTIVE_DEFAULT_OPERATIONS")
	for _, n := range []int{31, 32, 33} {
		if e := st.DB.Put([]byte("p/ACTIVE_DEFAULT_OPERATIONS"), bytes.Repeat([]byte{255}, n)); e != nil {
			t.Fatal(e)
		}
		if n != 32 {
			reject("operations")
		} else if r, e := CheckBlockPermissions(st, []*core.Transaction{tx}); e != nil || r.Active != 1 {
			t.Fatalf("operations length %d: %v", n, e)
		}
	}
	tx.RawData.Contract[0].PermissionId = 0
	sign()
	a := &core.Account{Address: owner.Address(), OwnerPermission: &core.Permission{Threshold: 1, Keys: []*core.Key{{Address: owner.Address()}}}}
	put := func() {
		t.Helper()
		if e := st.Accounts.Put(a); e != nil {
			t.Fatal(e)
		}
	}
	put()
	reject("weight")
	a.OwnerPermission.Keys[0].Weight = 1
	a.OwnerPermission.Threshold = 0
	put()
	reject("threshold")
	other, e := crypto.NewBlockSignerHex(strings.Repeat("15", 32))
	if e != nil {
		t.Fatal(e)
	}
	a.OwnerPermission.Threshold = math.MaxInt64
	a.OwnerPermission.Keys = append(a.OwnerPermission.Keys, &core.Key{Address: other.Address(), Weight: math.MaxInt64})
	sig, e := other.Sign(TxID(tx))
	if e != nil {
		t.Fatal(e)
	}
	tx.Signature = append(tx.Signature, sig)
	put()
	reject("overflow")
	if r, e := CheckBlockPermissions(st, []*core.Transaction{nil}); e == nil || r != nil {
		t.Fatal("nil transaction accepted")
	}
}

func TestStrictECDSAActivationAndRevoke(t *testing.T) {
	signer := testSigner(t, strings.Repeat("16", 32))
	st, d := newState(t, signer.Address(), 1_000_000)
	for k, v := range map[string]int64{"TOTAL_SIGN_NUM": 5, "LATEST_BLOCK_HEADER_TIMESTAMP": 1_796_000_000_000, "MAINTENANCE_TIME_INTERVAL": 21_600_000} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	tx := signedTransfer(t, signer.Address(), addr21(7), signer)
	tx.Signature[0][64] += 27
	wire := append(tx.Signature[0], 1, 2, 3, 4)
	check := func(n int, blockOK, admissionOK bool) {
		t.Helper()
		tx.Signature[0] = wire[:n]
		for _, validate := range []func(*state.State, []*core.Transaction) (*BlockPermissions, error){CheckBlockPermissions, CheckNileBlockPermissions} {
			if _, err := validate(st, []*core.Transaction{tx}); (err == nil) != blockOK {
				t.Fatalf("block length %d: %v", n, err)
			}
		}
		if err := ValidateTransactionSignatures(st, tx); (err == nil) != admissionOK {
			t.Fatalf("pool length %d: %v", n, err)
		}
	}
	check(64, false, false)
	check(68, true, true)
	check(69, true, false)
	d.BuildSession()
	if err := ApplyProposalParameters(st, &core.Proposal{Parameters: map[int64]int64{100: 1}}); err != nil {
		t.Fatal(err)
	}
	check(64, false, false)
	check(65, true, true)
	check(68, true, true)
	check(69, false, false)
	d.Revoke()
	check(69, true, false)
}
