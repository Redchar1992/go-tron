package vmoracle

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const permissionForkTime int64 = 1_596_780_000_000

type permissionVector struct {
	label   string
	tx      *core.Transaction
	account *core.Account
	options PermissionControl
	want    bool
	fork    bool
}

func permissionWire(t *testing.T, m proto.Message) string {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func permissionVotes(n int) string {
	return strings.Repeat("01", n) + strings.Repeat("00", 27-n)
}

// Every control below varies the signed wire or a parent input, never
// the reference decision. None of these keys are historical accounts.
func permissionVectors(t *testing.T) []permissionVector {
	t.Helper()
	key := func(s string) *crypto.BlockSigner {
		k, e := crypto.NewBlockSignerHex(strings.Repeat(s, 32))
		if e != nil {
			t.Fatal(e)
		}
		return k
	}
	owner, k1, k2, k3 := key("20"), key("21"), key("22"), key("23")
	p, err := anypb.New(&core.TriggerSmartContract{OwnerAddress: owner.Address(), ContractAddress: k3.Address()})
	if err != nil {
		t.Fatal(err)
	}
	signed := func(id int32, signers ...*crypto.BlockSigner) *core.Transaction {
		tx := &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{Type: core.Transaction_Contract_TriggerSmartContract, Parameter: p, PermissionId: id}}}}
		for _, s := range signers {
			sig, e := s.Sign(actuator.TxID(tx))
			if e != nil {
				t.Fatal(e)
			}
			tx.Signature = append(tx.Signature, sig)
		}
		return tx
	}
	account := &core.Account{Address: owner.Address()}
	weights := &core.Permission{Threshold: 3, Keys: []*core.Key{{Address: k1.Address(), Weight: 2}, {Address: k2.Address(), Weight: 1}, {Address: k3.Address(), Weight: 1}}}
	explicit := &core.Account{Address: owner.Address(), OwnerPermission: weights}
	base := PermissionControl{Limit: 2, ParentMS: permissionForkTime, Interval: 21_600_000, Stats: permissionVotes(22)}
	var vectors []permissionVector
	add := func(label string, tx *core.Transaction, a *core.Account, want bool) *permissionVector {
		vectors = append(vectors, permissionVector{label, tx, a, base, want, true})
		return &vectors[len(vectors)-1]
	}
	add("empty", signed(0), account, false)
	add("implicit owner", signed(0, owner), account, true)
	add("unrelated key", signed(0, k1), account, false)
	add("absent owner", signed(0, owner), nil, true)
	add("owner replaced", signed(0, owner), explicit, false)
	add("underweight", signed(0, k1), explicit, false)
	add("exact weight", signed(0, k1, k2), explicit, true)
	over := proto.CloneOf(explicit)
	over.OwnerPermission.Keys[1].Weight = 2
	add("above weight", signed(0, k1, k2), over, true)
	over = proto.CloneOf(over)
	over.OwnerPermission.Keys[0].Weight = 3
	add("nonmember after threshold", signed(0, k1, owner), over, false)
	for n := 1; n <= 3; n++ {
		a := proto.CloneOf(explicit)
		a.OwnerPermission.Threshold = 1
		tx := signed(0, k1, k2, k3)
		tx.Signature = tx.Signature[:n]
		add(fmt.Sprintf("limit vs %d", n), tx, a, n <= 2)
		a = proto.CloneOf(a)
		a.OwnerPermission.Keys = a.OwnerPermission.Keys[:2]
		add(fmt.Sprintf("key count vs %d", n), tx, a, n <= 2).options.Limit = 3
	}
	for _, n := range []int{64, 65, 66, 68} {
		tx := signed(0, owner)
		tx.Signature[0] = append(tx.Signature[0], 1, 2, 3)[:n]
		add(fmt.Sprintf("wire size %d", n), tx, account, n >= 65)
	}
	mask := func(n, bit int) []byte {
		b := make([]byte, n)
		b[bit/8] = 1 << uint(bit%8)
		return b
	}
	active := func(n, bit int) *core.Account {
		a := proto.CloneOf(account)
		a.ActivePermission = []*core.Permission{{Id: 3, Type: core.Permission_Active, Operations: mask(n, bit), Threshold: 1, Keys: []*core.Key{{Address: k1.Address(), Weight: 1}}}}
		return a
	}
	for _, n := range []int{31, 32, 33} {
		add(fmt.Sprintf("operations length %d", n), signed(3, k1), active(n, 31), n == 32)
	}
	for _, bit := range []int{30, 31, 32} {
		if bit != 31 {
			add(fmt.Sprintf("neighbor bit %d", bit), signed(3, k1), active(32, bit), false)
		}
		c := add(fmt.Sprintf("absent active bit %d", bit), signed(2, owner), nil, bit == 31)
		c.options.DefaultOps = hex.EncodeToString(mask(32, bit))
	}
	add("present without active", signed(2, owner), account, false).options.DefaultOps = hex.EncodeToString(mask(32, 31))
	add("absent with id 3", signed(3, owner), nil, false)
	add("wrong id", signed(2, k1), active(32, 31), false)
	wrong := active(32, 31)
	wrong.ActivePermission[0].Type = core.Permission_Owner
	add("owner as active", signed(3, k1), wrong, false)
	witness := proto.CloneOf(account)
	witness.WitnessPermission = &core.Permission{Id: 1, Type: core.Permission_Witness, Threshold: 1, Keys: []*core.Key{{Address: k1.Address(), Weight: 1}}}
	add("witness as active", signed(1, k1), witness, false)

	// The historical duplicate predicate changes at VERSION_4_7_1. Use two
	// compact encodings of one test key; only the address-based rule joins them.
	dup := signed(0, k1, k1)
	add("same signature", proto.CloneOf(dup), explicit, false)
	dup.Signature[1][64] += 27
	same := add("same normalized signature", proto.CloneOf(dup), explicit, false)
	same.options.Stats = permissionVotes(21)
	same.fork = false
	dup.Signature[1][64] += 4
	for _, n := range []int{21, 22, 23} {
		c := add(fmt.Sprintf("upgrade votes %d", n), dup, explicit, n < 22)
		c.options.Stats = permissionVotes(n)
		c.fork = n >= 22
	}
	c := add("explicitly absent votes", dup, explicit, true)
	c.options.Stats = ""
	c.fork = false
	for interval, cut := range []struct{ period, at int64 }{{21_600_000, permissionForkTime}, {7_000_000, 1_596_784_000_000}} {
		for _, delta := range []int64{-1, 0, 1} {
			c := add(fmt.Sprintf("clock %d delta %d", interval, delta), dup, explicit, delta < 0)
			c.options.Interval = cut.period
			c.options.ParentMS = cut.at + delta
			c.fork = delta >= 0
		}
	}
	return vectors
}

// historyOwnerVectors derives the owner rule without looking at the signing
// address. These are projections, never whole parent accounts for replay.
func historyOwnerVectors(t *testing.T, b *core.Block) []permissionVector {
	t.Helper()
	// The signed activation windows for 110 and 131 include all transactions
	// from creation through the target. Neither holder changed permissions.
	interval := verifiedApprovalInterval(t)
	f := interval.fixture
	// For 125 the evidence runs in the opposite direction. Require the closed
	// outgoing index through BOTH solid replies plus the same surviving Normal
	// account. HistoricalZeroBudget permits only transfer-asset and trigger
	// rows. Neither can replace this account's owner permission.
	bound, err := f.HistoricalZeroBudget()
	if err != nil || bound == nil || bound.Index != 125 || bound.SignedRows != 114 {
		t.Fatalf("missing signed history through both owner views: %v", err)
	}
	var projection struct {
		Views []struct {
			AccountSHA256   string
			OwnerPermission json.RawMessage
		}
	}
	readApprovalInput(t, filepath.Join(repoRoot(t), "test/differential/testdata/contract_block.principal.json.gz"), f.FaultPrincipalSHA256, &projection)
	if len(projection.Views) != 2 {
		t.Fatal("need both owner views")
	}
	// The two captured, bracketed replies have identical raw bytes. Compare
	// the entire canonical permission object, not just the first key.
	want := fmt.Sprintf(`{"keys":[{"address":"%s","weight":1}],"permission_name":"owner","threshold":1}`, bound.Owner)
	for _, view := range projection.Views {
		if view.AccountSHA256 != "2ee56626a09a0e020234ef3ac12851825fa940fce8a45c585e1b78fe9ba27e97" || string(view.OwnerPermission) != want {
			t.Fatal("unbound or changed owner projection")
		}
	}
	for i, tx := range b.Transactions {
		if tx.GetRawData().GetContract()[0].Type == core.Transaction_Contract_AccountPermissionUpdateContract {
			owner, err := actuator.TransactionOwner(tx)
			if err != nil || hex.EncodeToString(owner) == bound.Owner {
				t.Fatalf("update inside target at %d prevents parent inference", i)
			}
		}
	}
	var v []permissionVector
	for _, row := range []struct {
		index   int
		address string
	}{
		{interval.accounts[0].Index, interval.accounts[0].Owner},
		{bound.Index, bound.Owner},
		{interval.accounts[1].Index, interval.accounts[1].Owner},
	} {
		tx := b.Transactions[row.index]
		owner, err := actuator.TransactionOwner(tx)
		if err != nil || hex.EncodeToString(owner) != row.address || hex.EncodeToString(actuator.TxID(tx)) != f.Block.Transactions[row.index].TxID ||
			len(tx.Signature) != 1 || tx.RawData.Contract[0].PermissionId != 0 {
			t.Fatalf("not the single signed owner call at %d", row.index)
		}
		perm := &core.Permission{PermissionName: "owner", Threshold: 1, Keys: []*core.Key{{Address: owner, Weight: 1}}}
		a := &core.Account{Address: owner, OwnerPermission: perm}
		// One signature fits any positive limit and cannot be a duplicate.
		// Exercise both branches rather than inventing the historical votes.
		for _, branch := range []bool{false, true} {
			o := PermissionControl{Limit: 1, ParentMS: f.ParentHeader.Timestamp, Interval: 21_600_000}
			if branch {
				o.Stats = permissionVotes(22)
			}
			v = append(v, permissionVector{fmt.Sprintf("history owner %d address rule %t", row.index, branch), tx, a, o, true, branch})
		}
	}
	return v
}

func permissionTestState(t *testing.T, o PermissionControl) *state.State {
	t.Helper()
	st := state.New(db.NewDatabase(db.NewMemKV()))
	for k, v := range map[string]int64{"LATEST_BLOCK_HEADER_TIMESTAMP": o.ParentMS, "MAINTENANCE_TIME_INTERVAL": o.Interval, "TOTAL_SIGN_NUM": int64(o.Limit)} {
		if err := st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{"FORK_VERSION_27": o.Stats, "ACTIVE_DEFAULT_OPERATIONS": o.DefaultOps} {
		if v == "" {
			continue
		}
		raw, e := hex.DecodeString(v)
		if e != nil {
			t.Fatal(e)
		}
		if e = st.DB.Put([]byte("p/"+k), raw); e != nil {
			t.Fatal(e)
		}
	}
	return st
}

func TestMainnetContractBlockPermissions(t *testing.T) { checkPermissionAdmission(t, nil) }

func checkPermissionAdmission(t *testing.T, java *OracleClient) {
	t.Helper()
	f, _ := readContractHistory(t)
	b, err := f.SignedBlock()
	if err != nil || len(b.Transactions) != 556 {
		t.Fatal("unbound historical transactions", err)
	}
	in := PermissionInput{Block: permissionWire(t, b)}
	var labels []string
	var result, forks, defaults []bool
	controls := permissionVectors(t)
	history := historyOwnerVectors(t, b)
	for _, v := range slices.Concat(controls, history) {
		sc := v.options
		sc.Wire = permissionWire(t, v.tx)
		st := permissionTestState(t, sc)
		if v.account != nil {
			if err = st.Accounts.Put(v.account); err != nil {
				t.Fatal(err)
			}
			sc.Account = permissionWire(t, v.account)
		}
		report, e := actuator.CheckBlockPermissions(st, []*core.Transaction{v.tx})
		if (e == nil) != v.want || (report != nil) != v.want || permissionWire(t, v.tx) != sc.Wire {
			t.Errorf("%s: got %v, want admitted=%t or changed signed wire", v.label, e, v.want)
		}
		if report != nil && (report.Transactions != 1 || report.Signatures != len(v.tx.Signature) || report.DuplicateByAddress != v.fork) {
			t.Errorf("%s: wrong check counts or fork: %+v", v.label, report)
		}
		labels = append(labels, v.label)
		in.Controls = append(in.Controls, sc)
		result = append(result, v.want)
		forks = append(forks, v.fork)
	}
	// Use address-only accounts for the whole signed block as a negative
	// control. This cannot establish which of the real keys have authority.
	st := permissionTestState(t, PermissionControl{Limit: 5, ParentMS: f.ParentHeader.Timestamp, Interval: 21_600_000, Stats: permissionVotes(27)})
	var direct []*core.Transaction
	for i, tx := range b.Transactions {
		owner, e := actuator.TransactionOwner(tx)
		if e != nil || len(owner) != 21 {
			t.Fatalf("tx %d: %v", i, e)
		}
		if e = st.Accounts.Put(&core.Account{Address: owner}); e != nil {
			t.Fatal(e)
		}
		_, e = actuator.CheckBlockPermissions(st, []*core.Transaction{tx})
		want := tx.RawData.Contract[0].PermissionId == 0 && len(tx.Signature) == 1
		if (e == nil) != want {
			t.Fatalf("tx %d: default control %v, want %t", i, e, want)
		}
		defaults = append(defaults, want)
		if want {
			direct = append(direct, tx)
		}
	}
	if len(direct) != 436 || !defaults[162] || defaults[13] || defaults[55] {
		t.Fatal("unexpected mainnet permission partition")
	}
	if r, e := actuator.CheckBlockPermissions(st, b.Transactions); e == nil || r != nil || !strings.Contains(e.Error(), "tx 13") {
		t.Fatalf("default accounts admitted mixed block or credited prefix: %v", e)
	}
	if r, e := actuator.CheckBlockPermissions(st, direct); e != nil || r.Transactions != 436 || r.Signatures != 436 {
		t.Fatalf("default subset: %+v %v", r, e)
	}
	if permissionWire(t, b) != in.Block {
		t.Fatal("signed block changed")
	}
	t.Logf("default account controls only: 436/556 accepted, 113 active and 7 multisigned rejected; %d permission vectors; history owners 110, 125, 131 under both duplicate rules; native comparison=%t", len(controls), java != nil)
	if java == nil {
		return
	}
	var native struct {
		BlockID                   string
		Controls, Forks, Defaults []bool
	}
	if err := java.roundTrip(Request{Method: "permissions", Permissions: &in}, &native); err != nil {
		t.Fatal(err)
	}
	if native.BlockID != f.Block.BlockID || !slices.Equal(native.Defaults, defaults) || len(native.Controls) != len(labels) || len(native.Forks) != len(labels) {
		t.Fatalf("wrong block, permission outcomes or control coverage: %s %d/%d/%d", native.BlockID, len(native.Defaults), len(native.Controls), len(native.Forks))
	}
	for i, name := range labels {
		if native.Controls[i] != result[i] || native.Forks[i] != forks[i] {
			t.Errorf("%s: v37 admitted/fork %t/%t want %t/%t", name, native.Controls[i], native.Forks[i], result[i], forks[i])
		}
	}
	if path := os.Getenv("GOTRON_PERMISSIONS_REPORT"); path != "" && !t.Failed() {
		if err := writeMeteringReport(path, map[string]any{
			"blockID": native.BlockID, "referenceRevision": historicalV37Revision,
			"defaultAccountDecisions": native.Defaults, "controlLabels": labels,
			"admitted": native.Controls, "duplicateByAddress": native.Forks,
			"activationOwnerIndices": []int{110, 131}, "indexBackedOwnerIndices": []int{125},
			"historicalPermissionsVerified": false,
			"scope":                         "Default decisions use controlled accounts. Three separate owner projections under both duplicate rules, not native parent rows or a whole-block sign-off.",
		}); err != nil {
			t.Fatal(err)
		}
	}
}
