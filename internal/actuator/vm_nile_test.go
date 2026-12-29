package actuator

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

type nileVMCase struct {
	ID, Raw, Result           string
	Height, Timestamp, Energy int64
	Logs                      []struct {
		Address, Data string
		Topics        []string
	}
}

func nileBytes(t *testing.T, h string) []byte {
	t.Helper()
	b, err := hex.DecodeString(h)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (c nileVMCase) transaction(t *testing.T) *core.Transaction {
	t.Helper()
	tx := &core.Transaction{RawData: new(core.TransactionRaw)}
	if err := proto.Unmarshal(nileBytes(t, c.Raw), tx.RawData); err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(TxID(tx)) != c.ID {
		t.Fatalf("#%d wrong transaction ID", c.Height)
	}
	return tx
}

func (c nileVMCase) block() BlockContext {
	return BlockContext{Number: c.Height, Timestamp: c.Timestamp, Version: 41}
}

func (c nileVMCase) call(t *testing.T, st *state.State) ([]byte, bool, error) {
	t.Helper()
	var msg core.TriggerSmartContract
	if err := c.transaction(t).RawData.Contract[0].Parameter.UnmarshalTo(&msg); err != nil {
		t.Fatal(err)
	}
	return ConstantCall(st, c.block(), msg.OwnerAddress, msg.ContractAddress, msg.Data, msg.CallValue)
}

// Replay selected public Nile transactions from reconstructed starting
// slots. See testdata/nile/README.md for the fixture boundaries.
func nileVMState(t *testing.T, name string) (*state.State, []nileVMCase) {
	t.Helper()
	const dir = "testdata/nile/"
	var fixture struct {
		Code         map[string]string
		Storage      map[string]map[string]string
		Transactions []nileVMCase
	}
	data, err := os.ReadFile(dir + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	st := state.New(db.NewDatabase(db.NewMemKV()))
	for _, key := range []string{
		"ALLOW_TVM_CONSTANTINOPLE", "ALLOW_MULTI_SIGN", "ALLOW_TVM_TRANSFER_TRC10",
		"ALLOW_TVM_SOLIDITY_059", "ALLOW_TVM_ISTANBUL", "ALLOW_TVM_SHANGHAI",
		"ALLOW_TVM_CANCUN", "ALLOW_TVM_OSAKA", "ALLOW_SHIELDED_TRC20_TRANSACTION",
	} {
		if err := st.Properties.PutInt64([]byte(key), 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Properties.PutInt64([]byte("ALLOW_TVM_COMPATIBLE_EVM"), 0); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("ENERGY_FEE"), 100); err != nil {
		t.Fatal(err)
	}
	for address, file := range fixture.Code {
		a := nileBytes(t, address)
		b, err := os.ReadFile(dir + file)
		if err != nil {
			t.Fatal(err)
		}
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		code, err := io.ReadAll(z)
		z.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Accounts.Put(&core.Account{Address: a, Type: core.AccountType_Contract}); err != nil {
			t.Fatal(err)
		}
		if err := st.Contracts.PutCode(a, code); err != nil {
			t.Fatal(err)
		}
		if err := st.Contracts.PutMetadata(&core.SmartContract{ContractAddress: a, ConsumeUserResourcePercent: 100}); err != nil {
			t.Fatal(err)
		}
	}
	for address, slots := range fixture.Storage {
		for key, val := range slots {
			if err := st.Storage.Put(nileBytes(t, address), [32]byte(nileBytes(t, key)), [32]byte(nileBytes(t, val))); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range fixture.Transactions {
		owner, err := TransactionOwner(c.transaction(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Accounts.Put(&core.Account{Address: owner, Balance: 1_000_000_000}); err != nil {
			t.Fatal(err)
		}
	}
	return st, fixture.Transactions
}

func (c nileVMCase) apply(t *testing.T, st *state.State) {
	t.Helper()
	st.DB.BuildSession()
	result, err := Apply(st, c.transaction(t), c.block())
	if err != nil || len(result.Receipts) != 1 {
		t.Fatalf("#%d apply: %v (%d receipts)", c.Height, err, len(result.Receipts))
	}
	r := result.Receipts[0]
	if r.Result != "SUCCESS" || r.Reverted || hex.EncodeToString(r.Return) != c.Result {
		t.Fatalf("#%d %s pc=%d op=%x err=%s return=%x", c.Height, r.Result, r.FaultPC, r.FaultOp, r.VMError, r.Return)
	}
	if r.Energy.EnergyUsageTotal != c.Energy {
		t.Errorf("#%d energy=%d want %d", c.Height, r.Energy.EnergyUsageTotal, c.Energy)
	}
	if len(r.Logs) != len(c.Logs) {
		t.Fatalf("#%d logs=%d want %d", c.Height, len(r.Logs), len(c.Logs))
	}
	for i, want := range c.Logs {
		got := r.Logs[i]
		if hex.EncodeToString(got.Address) != "41"+want.Address || hex.EncodeToString(got.Data) != want.Data || len(got.Topics) != len(want.Topics) {
			t.Fatalf("#%d log %d differs", c.Height, i)
		}
		for j, v := range got.Topics {
			if hex.EncodeToString(v[:]) != want.Topics[j] {
				t.Fatalf("#%d log %d topic %d differs", c.Height, i, j)
			}
		}
	}
	if ok, err := st.DB.Commit(); !ok || err != nil {
		t.Fatalf("#%d commit: %v", c.Height, err)
	}
}

func TestNileShieldedHistory(t *testing.T) {
	st, cases := nileVMState(t, "shielded")
	if len(cases) != 14 {
		t.Fatal("expected seven mints and seven transfers")
	}
	// The transfer cannot spend a note until the preceding mint has
	// published its anchor. Constant calls must not publish any roots.
	if out, rev, err := cases[1].call(t, st); err != nil || !rev || !bytes.Contains(out, []byte("The anchor must exist!")) {
		t.Fatalf("unpublished anchor: %x reverted=%v err=%v", out, rev, err)
	}
	const key = "ALLOW_SHIELDED_TRC20_TRANSACTION"
	if err := st.Properties.PutInt64([]byte(key), 2); err != nil {
		t.Fatal(err)
	}
	// A bad ledger parameter must propagate to the caller even if the
	// contract catches a failed internal call.
	if _, _, err := cases[0].call(t, st); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("constant call ignored a malformed proposal: %v", err)
	}
	if _, err := Apply(st, cases[0].transaction(t), cases[0].block()); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("block execution ignored a malformed proposal: %v", err)
	}
	if err := st.Properties.PutInt64([]byte(key), 0); err != nil {
		t.Fatal(err)
	}
	// The mint contract executes INVALID at PC 1314 on empty return data.
	if _, rev, err := cases[0].call(t, st); !rev || !errors.Is(err, tvm.ErrInvalidOpcode) {
		t.Fatalf("disabled proposal: reverted=%v err=%v", rev, err)
	}
	if err := st.Properties.PutInt64([]byte(key), 1); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if out, rev, err := c.call(t, st); err != nil || rev || len(out) != 0 {
			t.Fatalf("#%d constant call: %x reverted=%v err=%v", c.Height, out, rev, err)
		}
		c.apply(t, st)
	}
	// The contract records the resulting root in its historical roots map.
	root := nileBytes(t, "a9269b716c7fdd89603c832c4e9a051d17fef549b46eb128264a6d41a4f5035b")
	contract := nileBytes(t, "41346cc7c4312cf7a47ee6c5796498ce76644e8a85")
	slot := [32]byte(nileBytes(t, "01b2b22539814a2fe8d65998303c299e4a39d5872952f943890b2f314bacc926"))
	if got, ok, err := st.Storage.Get(contract, slot); err != nil || !ok || !bytes.Equal(got[:], root) {
		t.Fatalf("mint root %x present=%v err=%v", got, ok, err)
	}
}

func TestNileProxyRefund(t *testing.T) {
	st, cases := nileVMState(t, "refund")
	if len(cases) != 3 {
		t.Fatal("expected deployment, funding and refund")
	}
	deploy, fund, refund := cases[0], cases[1], cases[2]
	deploy.apply(t, st)
	// The initialization DELEGATECALL consumes nonce 0. The receiver
	// implementation must be created at nonce 1, before the proxy builds
	// a CREATE2 clone whose init code includes the implementation address.
	checkCode := func(address, digest string) {
		t.Helper()
		code, err := st.Contracts.GetCode(nileBytes(t, address))
		h := sha256.Sum256(code)
		if err != nil || hex.EncodeToString(h[:]) != digest {
			t.Fatalf("runtime %s SHA-256=%x err=%v", address, h, err)
		}
	}
	checkCode("41523525cf3d36adbcd512fafc1f4ad772e38e9a91", "764bef1041c3df5676249d806e204193aad27f89c13e294ca666e3e489b2fdff")
	assertRevert := func(selector string, value byte) {
		t.Helper()
		want := append(nileBytes(t, selector), make([]byte, 32)...)
		want[35] = value
		out, rev, err := refund.call(t, st)
		if err != nil || !rev || !bytes.Equal(out, want) {
			t.Fatalf("refund: %x reverted=%v err=%v", out, rev, err)
		}
	}
	// Before funding the receiver, balanceOf is zero (InvalidAmount).
	assertRevert("3728b83d", 0)
	fund.apply(t, st)
	// A pre-fix deployment using nonce 0 persisted a different receiver
	// implementation. The refund then queries an unfunded CREATE2 address,
	// even though the real receiver has already been credited.
	st.DB.BuildSession()
	proxy := nileBytes(t, "415cb6968a133215eef50245912bc158cc7c4d02fd")
	var wrong [32]byte
	copy(wrong[12:], nileBytes(t, "8808e074a283fb98e7b6b66b29c084f40dd21ff4"))
	if err := st.Storage.Put(proxy, [32]byte{31: 30}, wrong); err != nil {
		t.Fatal(err)
	}
	assertRevert("3728b83d", 0)
	if !st.DB.Revoke() {
		t.Fatal("failed to restore correct deployment")
	}
	if out, rev, err := refund.call(t, st); err != nil || rev || len(out) != 0 {
		t.Fatalf("funded refund: %x reverted=%v err=%v", out, rev, err)
	}
	refund.apply(t, st)
	checkCode("4174b6ab33817561917ba12ce662f407fb238cca32", "ad92d4650da281a40f861c62b4ab8fcb971556342b956d224daa2c6994fce79b")
	// Repeating a settled refund reports UnexpectedSequence(1).
	assertRevert("843ca8e9", 1)
}
