package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func activationTestManager(t *testing.T, vm, opt, limit int64) (*Manager, []byte) {
	t.Helper()
	m, parent := feeManager(t, 2_000_000)
	for key, value := range map[string]int64{
		"MEMO_FEE": 0, "CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT": 1_000_000, "CREATE_ACCOUNT_FEE": 100_000,
		"ALLOW_TRANSACTION_FEE_POOL": 0, "ALLOW_BLACKHOLE_OPTIMIZATION": 1,
		burnStock: 20, ordinaryNetStock: 40, createNetStock: 60,
		"ALLOW_CREATION_OF_CONTRACTS": vm, "CONSENSUS_LOGIC_OPTIMIZATION": opt, "MAX_CREATE_ACCOUNT_TX_SIZE": limit,
	} {
		putMemoTestProperty(t, m.state.Properties, key, value)
	}
	return m, parent
}

func setActivationControlSize(t *testing.T, tx *core.Transaction, n int, result bool) {
	t.Helper()
	tx.RawData.Data = bytes.Repeat([]byte{'1'}, n)
	overhead := proto.Size(tx) - n
	tx.RawData.Data = tx.RawData.Data[:n-overhead]
	if size := proto.Size(tx); size != n {
		t.Fatalf("unsigned no-ret wire: got %d; want %d", size, n)
	}
	if result {
		// tag 14 + one length byte + "123" = 5 content bytes;
		// ret's tag 5 and length add two more to the full wire.
		tx.Ret = []*core.Transaction_Result{{AssetIssueID: "123"}}
		if size := proto.Size(tx); size != n+7 {
			t.Fatalf("full wire with ret: got %d; want %d", size, n+7)
		}
	}
}

type activationStateView struct {
	head, payer, recipient string
	depth                  int
	stocks                 [3]int64
	public                 bandwidth.PublicPool
}

func activationView(t *testing.T, m *Manager) activationStateView {
	t.Helper()
	a, err := m.db.Get(append([]byte("a/"), addrA...))
	if err != nil {
		t.Fatal(err)
	}
	c, err := m.state.Accounts.Has(addrC)
	if err != nil {
		t.Fatal(err)
	}
	var receiver []byte
	if c {
		receiver, err = m.db.Get(append([]byte("a/"), addrC...))
		if err != nil {
			t.Fatal(err)
		}
	}
	pool, err := m.state.Properties.PublicBandwidth()
	if err != nil {
		t.Fatal(err)
	}
	return activationStateView{string(m.Head().ID), string(a), string(receiver), m.db.Depth(), memoFeeStocks(t, m), pool}
}

func TestManagerActivationTxSizeBoundary(t *testing.T) {
	for _, tc := range []struct {
		name           string
		vm, opt, limit int64
		body           int
		result, exists bool
		pre, block     bool
	}{
		{"999 below limit", 1, 1, 1000, 999, false, false, true, true},
		{"1000 at limit with result", 1, 1, 1000, 1000, true, false, true, true},
		{"1001 VM on", 1, 1, 1000, 1001, false, false, false, false},
		{"1001 VM off", 0, 1, 1000, 1001, false, false, false, false},
		{"1001 legacy block", 1, 0, 1000, 1001, false, false, false, true},
		{"1001 existing recipient", 1, 1, 1000, 1001, false, true, true, true},
		{"700 lower limit VM off with result", 0, 1, 700, 700, true, false, true, true},
		{"701 above lower limit", 1, 1, 700, 701, false, false, false, false},
		{"1001 below higher limit", 1, 1, 1500, 1001, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := activationTestManager(t, tc.vm, tc.opt, tc.limit)
			if tc.exists {
				if err := m.state.Accounts.Put(&core.Account{Address: addrC}); err != nil {
					t.Fatal(err)
				}
			}
			before := activationView(t, m)
			tx := timedTransfer(t, addrA, addrC, 100)
			setActivationControlSize(t, tx, tc.body, tc.result)
			wire := enc(t, tx)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })

			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if activationView(t, m) != before || len(fees) != 0 || !bytes.Equal(enc(t, tx), wire) {
				t.Fatal("pre-execution changed input, state or receipts")
			}
			push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			a, c, stocks := bal(t, m, addrA), bal(t, m, addrC), memoFeeStocks(t, m)
			var net, total int64
			bill := 0
			if len(fees) == 1 {
				net, total, bill = fees[0].NetFee, fees[0].Fee, fees[0].Size
			}
			t.Logf("vm=%d opt=%d limit=%d body=%d wire=%d exists=%t pre=%t block=%t head=%d A=%d C=%d stocks=%v receipts=%d net=%d total=%d billBytes=%d preErr=%v blockErr=%v",
				tc.vm, tc.opt, tc.limit, tc.body, len(wire), tc.exists, pre == nil, push == nil, m.Head().Num,
				a, c, stocks, len(fees), net, total, bill, pre, push)
			if (pre == nil) != tc.pre || (push == nil) != tc.block || !bytes.Equal(enc(t, tx), wire) {
				t.Fatalf("want pre=%t block=%t and unchanged input, got %v / %v", tc.pre, tc.block, pre, push)
			}
			if !tc.block {
				if activationView(t, m) != before || len(fees) != 0 {
					t.Fatal("activation rejection changed the parent or emitted receipts")
				}
				return
			}
			wantNet, wantTotal := int64(100_000), int64(1_100_000)
			wantStocks := [3]int64{1_100_020, 40, 100_060}
			if tc.exists {
				wantNet, wantTotal, wantStocks = 0, 0, [3]int64{20, 40, 60}
			}
			wantBill := len(wire)
			if tc.vm == 1 {
				wantBill = tc.body + 64
			}
			if a != 2_000_000-100-wantTotal || c != 100 || m.Head().Num != 1 || len(fees) != 1 ||
				net != wantNet || total != wantTotal || bill != wantBill || stocks != wantStocks {
				t.Fatalf("activation policy changed fee or balances: A=%d C=%d %v %+v", a, c, stocks, fees)
			}
		})
	}
}

func activationContract(t *testing.T, kind core.Transaction_Contract_ContractType, value proto.Message) *core.Transaction {
	t.Helper()
	p, err := anypb.New(value)
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{Type: kind, Parameter: p}}}}
}

func TestManagerActivationTxSizeDirectAndAsset(t *testing.T) {
	for _, asset := range []bool{false, true} {
		name := "AccountCreateContract"
		if asset {
			name = "TransferAssetContract"
		}
		t.Run(name, func(t *testing.T) {
			m, parent := activationTestManager(t, 1, 1, 1000)
			kind := core.Transaction_Contract_AccountCreateContract
			var value proto.Message = &core.AccountCreateContract{OwnerAddress: addrA, AccountAddress: addrC}
			if asset {
				kind = core.Transaction_Contract_TransferAssetContract
				value = &core.TransferAssetContract{OwnerAddress: addrA, ToAddress: addrC, AssetName: []byte("1002000"), Amount: 40}
				if err := m.state.Accounts.Put(&core.Account{
					Address: addrA, Balance: 2_000_000, AssetV2: map[string]int64{"1002000": 100},
				}); err != nil {
					t.Fatal(err)
				}
				putMemoTestProperty(t, m.state.Properties, "ALLOW_SAME_TOKEN_NAME", 1)
			}
			bad := timedFixture(activationContract(t, kind, value))
			setActivationControlSize(t, bad, 1001, false)
			before := activationView(t, m)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
			pre := m.preExecuteTransaction(bad, actuator.BlockContext{Number: 1, Timestamp: 1000})
			err := m.PushBlock(mkBlock(t, 1, parent, 1000, bad))
			for _, reason := range []error{pre, err} {
				if reason == nil || !strings.Contains(reason.Error(), "size 1001 exceeds MAX_CREATE_ACCOUNT_TX_SIZE 1000") {
					t.Fatalf("%s did not take the activation gate: %v", name, reason)
				}
			}
			if activationView(t, m) != before || len(fees) != 0 {
				t.Fatal("new-account rejection retained state or receipts")
			}
			t.Logf("%s 1001: pre=%v block=%v; no target, balances and stocks unchanged", name, pre, err)

			good := timedFixture(activationContract(t, kind, value))
			setActivationControlSize(t, good, 1000, true)
			if asset {
				requireMissingTRC10Issue(t, m, parent, good)
				if err := m.state.AssetIssues.Put(&core.AssetIssueContract{Id: "1002000", Name: []byte("X"), OwnerAddress: addrB}, true); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.preExecuteTransaction(good, actuator.BlockContext{Number: 1, Timestamp: 1000}); err != nil ||
				activationView(t, m) != before || len(fees) != 0 {
				t.Fatalf("at-limit pre-execution: %v", err)
			}
			if err := m.PushBlock(mkBlock(t, 1, parent, 1000, good)); err != nil {
				t.Fatal(err)
			}
			payer, ea := m.state.Accounts.Get(addrA)
			target, ec := m.state.Accounts.Get(addrC)
			if ea != nil || ec != nil || payer.GetBalance() != 900_000 || target.GetBalance() != 0 ||
				len(fees) != 1 || fees[0].NetFee != 100_000 || fees[0].AccountCreationFee != 1_000_000 ||
				fees[0].Fee != 1_100_000 || fees[0].Size != 1064 ||
				memoFeeStocks(t, m) != [3]int64{1_100_020, 40, 100_060} {
				t.Fatalf("at-limit activation accounting: payer=%v target=%v fees=%+v (%v,%v)", payer, target, fees, ea, ec)
			}
			if asset && (payer.GetAssetV2()["1002000"] != 60 || target.GetAssetV2()["1002000"] != 40) {
				t.Fatalf("TRC10 did not move 40 tokens: payer=%v recipient=%v", payer.AssetV2, target.AssetV2)
			}
			t.Logf("%s 1000: A=%d C=%d netFee=100000 total=1100000 billBytes=1064; asset A/C=%d/%d",
				name, payer.GetBalance(), target.GetBalance(), payer.GetAssetV2()["1002000"], target.GetAssetV2()["1002000"])
		})
	}
}

func TestManagerActivationTxSizeUsesCurrentRecipient(t *testing.T) {
	m, parent := activationTestManager(t, 1, 1, 1000)
	first := timedTransfer(t, addrA, addrC, 100)
	setActivationControlSize(t, first, 1000, false)
	second := timedTransfer(t, addrA, addrC, 200)
	setActivationControlSize(t, second, 1001, false)
	before := activationView(t, m)
	var fees []bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
	if err := m.preExecuteTransaction(first, actuator.BlockContext{Number: 1, Timestamp: 1000}); err != nil ||
		activationView(t, m) != before || len(fees) != 0 {
		t.Fatalf("first simulation should not create the recipient: %v", err)
	}
	if err := m.preExecuteTransaction(second, actuator.BlockContext{Number: 1, Timestamp: 1000}); err == nil ||
		!strings.Contains(err.Error(), "MAX_CREATE_ACCOUNT_TX_SIZE") || activationView(t, m) != before {
		t.Fatalf("in the original parent the second transfer would activate: %v", err)
	}
	if err := m.PushBlock(mkBlock(t, 1, parent, 1000, first, second)); err != nil {
		t.Fatal(err)
	}
	if len(fees) != 2 || fees[0].AccountCreationFee != 1_000_000 || fees[0].NetFee != 100_000 ||
		fees[1].Fee != 0 || fees[1].AccountCreationFee != 0 || fees[1].FreeNetUsage != 1065 ||
		bal(t, m, addrA) != 899_700 || bal(t, m, addrC) != 300 ||
		memoFeeStocks(t, m) != [3]int64{1_100_020, 40, 100_060} || activationView(t, m).public.Usage <= before.public.Usage {
		t.Fatalf("second transfer did not see the account created by the first: %+v", fees)
	}
	t.Log("same block: 1000 creates C, 1001 uses ordinary free bandwidth to existing C; A=899700 C=300 stocks=[1100020 40 100060]")
}

func TestManagerActivationTxSizeRollbackAndRetry(t *testing.T) {
	fresh := func() (*Manager, []byte) {
		m, parent := activationTestManager(t, 1, 1, 1000)
		if err := m.state.Accounts.Put(&core.Account{
			Address: addrA, Balance: 3_000_000, Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}},
		}); err != nil {
			t.Fatal(err)
		}
		putMemoTestProperty(t, m.state.Properties, "TOTAL_NET_WEIGHT", 1)
		putMemoTestProperty(t, m.state.Properties, "TOTAL_NET_LIMIT", 1063) // exactly covers first, not second
		return m, parent
	}
	m, parent := fresh()
	first := timedTransfer(t, addrA, addrC, 100)
	setActivationControlSize(t, first, 999, false)
	second := timedTransfer(t, addrA, addrB, 200)
	setActivationControlSize(t, second, 1001, false)
	before := activationView(t, m)
	deliveries := 0
	var fees []bandwidth.Receipt
	m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees, deliveries = r, deliveries+1 })
	bad := mkBlock(t, 1, parent, 1000, first, second)
	wire := enc(t, bad)
	badID, err := block.ID(bad)
	if err != nil {
		t.Fatal(err)
	}
	err = m.PushBlock(bad)
	if err == nil || !strings.Contains(err.Error(), "block 1 tx 1") ||
		!strings.Contains(err.Error(), "size 1001 exceeds MAX_CREATE_ACCOUNT_TX_SIZE 1000") ||
		activationView(t, m) != before || bal(t, m, addrB) != -1 || deliveries != 0 ||
		len(fees) != 0 || m.khaos.Contains(badID) || !bytes.Equal(enc(t, bad), wire) {
		t.Fatalf("second activation must revoke the first account, stake use and charges: %v", err)
	}
	t.Logf("second rejected: A=3000000 B=absent C=absent netUsage=0 stocks=%v head=0 receipts=0: %v", before.stocks, err)

	fixed := timedTransfer(t, addrA, addrB, 200)
	setActivationControlSize(t, fixed, 1000, false)
	good := mkBlock(t, 1, parent, 1000, first, fixed)
	if err := m.PushBlock(good); err != nil {
		t.Fatal(err)
	}
	after := activationView(t, m)
	if err := m.PushBlock(good); err != nil || activationView(t, m) != after || deliveries != 1 {
		t.Fatalf("duplicate application changed charges: %v", err)
	}
	clean, _ := fresh()
	if err := clean.PushBlock(good); err != nil || activationView(t, clean) != after ||
		bal(t, clean, addrB) != bal(t, m, addrB) {
		t.Fatalf("application from reverted and fresh parent differ: %v", err)
	}
	owner, err := m.state.Accounts.Get(addrA)
	if err != nil || owner.GetNetUsage() != 1063 || owner.GetBalance() != 899_700 ||
		bal(t, m, addrB) != 200 || bal(t, m, addrC) != 100 || after.stocks != [3]int64{2_100_020, 40, 100_060} ||
		len(fees) != 2 || fees[0].NetUsage != 1063 || fees[0].Fee != 1_000_000 ||
		fees[1].NetFee != 100_000 || fees[1].Fee != 1_100_000 || after.public != before.public {
		t.Fatalf("corrected activation accounting: owner=%+v fees=%+v stocks=%v err=%v", owner, fees, after.stocks, err)
	}
	t.Log("corrected from same parent once: A=899700 B=200 C=100 stake=1063 stocks=[2100020 40 100060] head=1 receipts=2")
}

func TestManagerActivationTxSizeCheckOrder(t *testing.T) {
	m, parent := activationTestManager(t, 1, 1, 1000)
	tx := timedTransfer(t, addrA, addrC, 100)
	setActivationControlSize(t, tx, 1001, false)
	tx.Ret = []*core.Transaction_Result{resultContent(t, 65)}
	putMemoTestProperty(t, m.state.Properties, "MEMO_FEE", -1)
	before := activationView(t, m)
	if err := m.PushBlock(mkBlock(t, 1, parent, 1000, tx)); !errors.Is(err, bandwidth.ErrResultBudget) ||
		activationView(t, m) != before {
		t.Fatalf("G09 result error should precede activation and G08 Memo errors: %v", err)
	}
	withoutResult := proto.CloneOf(tx)
	withoutResult.Ret = nil
	if err := m.PushBlock(mkBlock(t, 1, parent, 1000, withoutResult)); err == nil ||
		!strings.Contains(err.Error(), "MAX_CREATE_ACCOUNT_TX_SIZE") || activationView(t, m) != before {
		t.Fatalf("activation error should precede Memo: %v", err)
	}
}

func TestManagerActivationTxSizeUnconfiguredDefault(t *testing.T) {
	for _, n := range []int{1000, 1001} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			m, parent := activationTestManager(t, 1, 1, 700)
			if err := m.db.Delete([]byte("p/MAX_CREATE_ACCOUNT_TX_SIZE")); err != nil {
				t.Fatal(err)
			}
			tx := timedTransfer(t, addrA, addrC, 100)
			setActivationControlSize(t, tx, n, false)
			before := activationView(t, m)
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if activationView(t, m) != before {
				t.Fatal("unconfigured local pre-execution changed parent state")
			}
			err := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			if n == 1000 {
				if pre != nil || err != nil || bal(t, m, addrC) != 100 {
					t.Fatalf("the local default admits 1000 bytes: %v / %v", pre, err)
				}
			} else if pre == nil || err == nil ||
				!strings.Contains(pre.Error(), "size 1001 exceeds MAX_CREATE_ACCOUNT_TX_SIZE 1000") ||
				!strings.Contains(err.Error(), "size 1001 exceeds MAX_CREATE_ACCOUNT_TX_SIZE 1000") || activationView(t, m) != before {
				t.Fatalf("the local default rejects 1001 bytes: %v / %v", pre, err)
			}
			t.Logf("missing local property, body=%d default=1000 pre=%v block=%v", n, pre, err)
		})
	}
}

func TestActivationTxSizeExistingSignedWire(t *testing.T) {
	const pin = "26f53cd4b49d3def960040d73a93b50bbcc5bad035b6bbde7397a6c77e9a2815"
	raw, err := os.ReadFile("../../test/differential/testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != pin {
		t.Fatal("archived input digest changed")
	}
	var data struct{ Block replay.BlockFixture }
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if data.Block.Number != 86495208 || len(data.Block.Transactions) != 556 {
		t.Fatal("wrong archived control input")
	}
	// Read-only observations; no signature creation, trimming or validation
	// bypass. The signed transactions need not all be activations to verify
	// the serialized byte arithmetic in isolation.
	for _, tc := range []struct {
		index, rawBytes, want int
		sigBytes              []int
	}{
		{47, 134, 139, []int{65}},
		{55, 211, 218, []int{65, 65}},
		{162, 134, 142, []int{68}},
	} {
		t.Run(fmt.Sprint(tc.index), func(t *testing.T) {
			row := data.Block.Transactions[tc.index]
			tx, err := row.BuildTx()
			if err != nil {
				t.Fatal(err)
			}
			wire := enc(t, tx)
			if len(row.RawDataHex) != 2*tc.rawBytes || len(tx.Ret) != 1 || proto.Size(tx.Ret[0]) >= 128 {
				t.Fatal("raw and result wire sizes differ from chosen control")
			}
			sigSizes := make([]int, 0, len(tx.Signature))
			signatureFieldBytes := 0
			for _, sig := range tx.Signature {
				sigSizes = append(sigSizes, len(sig))
				signatureFieldBytes += 2 + len(sig)
			}
			// Here the raw_data field has a 1-byte tag + 2-byte length;
			// each signature field has a 1-byte tag + 1-byte length.
			noResultWire := 3 + tc.rawBytes + signatureFieldBytes
			if !slices.Equal(sigSizes, tc.sigBytes) || len(wire) != noResultWire+2+proto.Size(tx.Ret[0]) ||
				noResultWire-65*len(sigSizes) != tc.want {
				t.Fatalf("independent size arithmetic differs: signatures=%v no-ret=%d", sigSizes, noResultWire)
			}
			if got := bandwidth.ActivationTransactionSize(tx); got != int64(tc.want) || !bytes.Equal(enc(t, tx), wire) {
				t.Fatalf("activation size %d, want %d and same original wire bytes", got, tc.want)
			}
			t.Logf("existing #%d tx %d: raw=%d signatures=%v noRet=%d minus=%d checked=%d",
				data.Block.Number, tc.index, tc.rawBytes, sigSizes, noResultWire, 65*len(sigSizes), tc.want)
		})
	}
}

func TestManagerActivationTxSizePostQuantumDiscount(t *testing.T) {
	// A post-quantum FN-DSA-512 signature (~1560 B) arrives in a newer protobuf
	// field preserved in unknown fields. When ALLOW_FN_DSA_512 is off, the
	// 1000-byte cap rejects it; when ALLOW_FN_DSA_512 is on, the PQ signature
	// field is discounted while bloated raw_data is still rejected.
	makePQTx := func(memoLen int) *core.Transaction {
		tx := timedTransfer(t, addrA, addrC, 100)
		if memoLen > 0 {
			tx.RawData.Data = bytes.Repeat([]byte{'m'}, memoLen)
		}
		// Protobuf field 6 (wire type 2 = length-delimited) carrying 1560 bytes.
		var unk []byte
		unk = append(unk, (6<<3)|2)
		unk = append(unk, 0x98, 0x0c) // varint 1560
		unk = append(unk, make([]byte, 1560)...)
		tx.ProtoReflect().SetUnknown(unk)
		return tx
	}

	mOff, parentOff := activationTestManager(t, 1, 1, 1000)
	if err := mOff.PushBlock(mkBlock(t, 1, parentOff, 1000, makePQTx(0))); err == nil ||
		!strings.Contains(err.Error(), "exceeds MAX_CREATE_ACCOUNT_TX_SIZE 1000") {
		t.Fatalf("with ALLOW_FN_DSA_512=0 expected size rejection, got %v", err)
	}

	mOn, parentOn := activationTestManager(t, 1, 1, 1000)
	putMemoTestProperty(t, mOn.state.Properties, "ALLOW_FN_DSA_512", 1)
	if err := mOn.PushBlock(mkBlock(t, 1, parentOn, 1000, makePQTx(950))); err == nil ||
		!strings.Contains(err.Error(), "exceeds MAX_CREATE_ACCOUNT_TX_SIZE 1000") {
		t.Fatalf("bloated raw_data must still be rejected with ALLOW_FN_DSA_512=1, got %v", err)
	}
	if err := mOn.PushBlock(mkBlock(t, 1, parentOn, 1000, makePQTx(0))); err != nil {
		t.Fatalf("valid PQ activation tx rejected with ALLOW_FN_DSA_512=1: %v", err)
	}
	if got := bal(t, mOn, addrC); got != 100 {
		t.Fatalf("recipient balance = %d, want 100", got)
	}
}
