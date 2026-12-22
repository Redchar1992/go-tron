package node

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func resultContent(t *testing.T, n int) *core.Transaction_Result {
	t.Helper()
	// Field 14 has a one-byte tag. These test lengths fit a one-byte
	// length prefix, giving n-2 content bytes plus two field bytes.
	r := &core.Transaction_Result{AssetIssueID: strings.Repeat("7", n-2)}
	if got := proto.Size(r); got != n {
		t.Fatalf("hand-sized Result: got %d want %d", got, n)
	}
	return r
}

func TestManagerResultBudgetBoundary(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		vm                   int64
		size                 int
		wantPre, wantInBlock bool
	}{
		{"vm_on_no_ret", 1, 0, true, true},
		{"vm_on_62", 1, 62, true, true},
		{"vm_on_63", 1, 63, false, true},
		{"vm_on_64", 1, 64, false, true},
		{"vm_on_65", 1, 65, false, false},
		{"vm_off_64", 0, 64, false, true},
		{"vm_off_65", 0, 65, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := memoFeeControl(t, 117, 17)
			putMemoTestProperty(t, m.state.Properties, "ALLOW_CREATION_OF_CONTRACTS", tc.vm)
			tx := timedTransfer(t, addrA, addrB, 100)
			noResultWire := proto.Size(tx)
			if tc.size != 0 {
				tx.Ret = []*core.Transaction_Result{resultContent(t, tc.size)}
			}
			wire := enc(t, tx)
			before := memoView(t, m)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if memoView(t, m) != before || len(fees) != 0 || !bytes.Equal(enc(t, tx), wire) {
				t.Fatal("local pre-execution changed input, state or receipts")
			}
			err := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			a, b, stocks := bal(t, m, addrA), bal(t, m, addrB), memoFeeStocks(t, m)
			reserved := 0
			if tc.size != 0 {
				reserved = tc.size + 2
			}
			bill := 0
			if len(fees) == 1 {
				bill = fees[0].Size
			}
			t.Logf("vm=%d retContent=%d withReserve=%d wire=%d pre=%t block=%t head=%d A=%d B=%d stocks=%v receipts=%d billBytes=%d preErr=%v blockErr=%v",
				tc.vm, tc.size, reserved, len(wire), pre == nil, err == nil, m.Head().Num, a, b,
				stocks, len(fees), bill, pre, err)
			if (pre == nil) != tc.wantPre || (err == nil) != tc.wantInBlock {
				t.Fatalf("want pre-execution=%t and block=%t", tc.wantPre, tc.wantInBlock)
			}
			if !bytes.Equal(enc(t, tx), wire) {
				t.Fatal("block path changed the original transaction")
			}
			if tc.wantInBlock {
				wantBill := len(wire)
				if tc.vm == 1 {
					wantBill = noResultWire + 64
				}
				if m.Head().Num != 1 || a != 17 || b != 100 || stocks != [3]int64{20, 40, 60} ||
					len(fees) != 1 || fees[0].Fee != 0 || fees[0].Size != wantBill {
					t.Fatalf("accepted block changed billing or balances: %+v", fees)
				}
			} else if memoView(t, m) != before || len(fees) != 0 {
				t.Fatal("rejected block did not restore the parent")
			}
		})
	}
}

func TestManagerResultBudgetExplicitContractRet(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		plain                      int
		code                       core.Transaction_ResultContractResult
		codeBytes                  int
		wantPre, wantBlock         bool
		wantPreError, wantBlockErr string
	}{
		{"success enum replaces, not adds to, reserve", 62, core.Transaction_Result_SUCCESS, 2, true, true, "", ""},
		{"success enum leaves insufficient reserve", 63, core.Transaction_Result_SUCCESS, 2, false, false,
			"with contractRet reserve 65 bytes > 64", "content 65 bytes > 64"},
		// 128 is an inert open-enum value with two varint bytes. This is
		// a byte-budget test, not an assertion about executing that result.
		{"larger wire enum still needs actual-size check", 62, core.Transaction_ResultContractResult(128), 3, false, false,
			"content 65 bytes > 64", "content 65 bytes > 64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := memoFeeControl(t, 117, 17)
			putMemoTestProperty(t, m.state.Properties, "ALLOW_CREATION_OF_CONTRACTS", 1)
			putMemoTestProperty(t, m.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", 1)
			tx := timedTransfer(t, addrA, addrB, 100)
			r := resultContent(t, tc.plain)
			r.ContractRet = tc.code
			tx.Ret = []*core.Transaction_Result{r}
			content := proto.Size(r)
			if content != tc.plain+tc.codeBytes {
				t.Fatalf("want %d result field bytes + %d enum bytes, got %d", tc.plain, tc.codeBytes, content)
			}
			wire := enc(t, tx)
			before := memoView(t, m)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if memoView(t, m) != before || len(fees) != 0 {
				t.Fatal("pre-execution wrote state or receipts")
			}
			err := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			t.Logf("explicit contractRet=%d enumBytes=%d content=%d withReserve=%d preErr=%v blockErr=%v",
				tc.code, tc.codeBytes, content, tc.plain+2, pre, err)
			for _, got := range []struct {
				err   error
				ok    bool
				cause string
			}{{pre, tc.wantPre, tc.wantPreError}, {err, tc.wantBlock, tc.wantBlockErr}} {
				if (got.err == nil) != got.ok || got.err != nil &&
					(!errors.Is(got.err, bandwidth.ErrResultBudget) || !strings.Contains(got.err.Error(), got.cause)) {
					t.Fatalf("want accepted=%t reason=%q; got %v", got.ok, got.cause, got.err)
				}
			}
			if !bytes.Equal(enc(t, tx), wire) {
				t.Fatal("contractRet was edited in the transaction")
			}
			if tc.wantBlock && len(fees) != 1 || !tc.wantBlock && (memoView(t, m) != before || len(fees) != 0) {
				t.Fatalf("unexpected state/receipts: %+v", fees)
			}
		})
	}
}

func TestManagerResultBudgetRedundantResults(t *testing.T) {
	for _, tc := range []struct {
		name       string
		vm, opt    int64
		second     int
		blockError string
	}{
		{"legacy preserves multiple items with VM off", 0, 0, 32, ""},
		{"legacy preserves multiple items with VM on", 1, 0, 32, ""},
		{"legacy adds content across items", 0, 0, 33, "content 65 bytes > 64"},
		{"optimization rejects excess count even when content fits", 1, 1, 32, "transaction result count exceeds contract count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := memoFeeControl(t, 400, 17)
			putMemoTestProperty(t, m.state.Properties, "ALLOW_CREATION_OF_CONTRACTS", tc.vm)
			putMemoTestProperty(t, m.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", tc.opt)
			putMemoTestProperty(t, m.state.Properties, "FREE_NET_LIMIT", 0)
			putMemoTestProperty(t, m.state.Properties, "TRANSACTION_FEE", 1)
			tx := timedTransfer(t, addrA, addrB, 100)
			base := proto.Size(tx)
			tx.Ret = []*core.Transaction_Result{resultContent(t, 32), resultContent(t, tc.second)}
			wire := enc(t, tx)
			// Pending counts/bills only the first Result; a legacy block
			// retains both. Each embedded ret costs 1 byte tag + 1 byte length.
			pendingBill, blockBill := base+34, base+34+2+tc.second
			if tc.vm == 1 {
				pendingBill, blockBill = base+64, base+64
			}
			account, err := m.state.Accounts.Get(addrA)
			if err != nil {
				t.Fatal(err)
			}
			account.Balance = int64(100 + pendingBill)
			if err := m.state.Accounts.Put(account); err != nil {
				t.Fatal(err)
			}
			before := memoView(t, m)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = r })
			if err := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000}); err != nil ||
				memoView(t, m) != before || len(fees) != 0 || !bytes.Equal(enc(t, tx), wire) {
				t.Fatalf("pending with exactly the first-result bandwidth budget should pass without changes: %v", err)
			}
			// Plant a block payer funded for all results so price is not
			// confused with a content/count rejection.
			account.Balance = int64(100 + blockBill)
			if err := m.state.Accounts.Put(account); err != nil {
				t.Fatal(err)
			}
			before = memoView(t, m)
			blockErr := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			t.Logf("vm=%d optimized=%d retContent=[32 %d] pending accepted at A=%d; block A=%d error=%v",
				tc.vm, tc.opt, tc.second, pendingBill+100, blockBill+100, blockErr)
			if tc.blockError == "" {
				if blockErr != nil || len(fees) != 1 || fees[0].Size != blockBill ||
					fees[0].NetFee != int64(blockBill) || bal(t, m, addrA) != 0 || bal(t, m, addrB) != 100 {
					t.Fatalf("legal history billed incorrectly: %+v %v", fees, blockErr)
				}
			} else if blockErr == nil || !strings.Contains(blockErr.Error(), tc.blockError) ||
				memoView(t, m) != before || len(fees) != 0 {
				t.Fatalf("want %q and no commits: %v", tc.blockError, blockErr)
			}
			if !bytes.Equal(enc(t, tx), wire) {
				t.Fatal("execution edited original redundant results")
			}
		})
	}
}

func TestManagerResultBudgetRollbackAndRetry(t *testing.T) {
	for _, paid := range []bool{false, true} {
		name := "free bandwidth"
		if paid {
			name = "paid bandwidth"
		}
		t.Run(name, func(t *testing.T) {
			first, second := memoTransfer(t, 100), memoTransfer(t, 66)
			var net int64
			if paid {
				net = int64(proto.Size(first) + proto.Size(second) + 2*64)
			}
			first.Ret = []*core.Transaction_Result{resultContent(t, 64)}
			second.Ret = []*core.Transaction_Result{resultContent(t, 65)}
			start := int64(100+66+2*17) + net
			fresh := func() (*Manager, []byte) {
				m, parent := memoFeeControl(t, start, 17)
				putMemoTestProperty(t, m.state.Properties, "ALLOW_CREATION_OF_CONTRACTS", 1)
				putMemoTestProperty(t, m.state.Properties, "CONSENSUS_LOGIC_OPTIMIZATION", 1)
				if paid {
					putMemoTestProperty(t, m.state.Properties, "FREE_NET_LIMIT", 0)
					putMemoTestProperty(t, m.state.Properties, "TRANSACTION_FEE", 1)
				}
				return m, parent
			}
			m, parent := fresh()
			before := memoView(t, m)
			var fees []bandwidth.Receipt
			deliveries := 0
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees, deliveries = r, deliveries+1 })
			bad := mkBlock(t, 1, parent, 1000, first, second)
			wire := enc(t, bad)
			badID, err := block.ID(bad)
			if err != nil {
				t.Fatal(err)
			}
			err = m.PushBlock(bad)
			if !errors.Is(err, bandwidth.ErrResultBudget) || !strings.Contains(err.Error(), "block 1 tx 1") ||
				!strings.Contains(err.Error(), "content 65 bytes > 64") || memoView(t, m) != before ||
				deliveries != 0 || len(fees) != 0 || !bytes.Equal(enc(t, bad), wire) || m.khaos.Contains(badID) {
				t.Fatalf("second result must revoke the whole block before emitting any receipt: %v", err)
			}
			t.Logf("second rejected: A=%d B=0 stocks=%v head=%d receipts=%d, error=%v", start, memoFeeStocks(t, m), m.Head().Num, deliveries, err)
			// Construct a different unsigned control, not an edit to the
			// rejected block or any previously signed body.
			fixed := proto.CloneOf(second)
			fixed.Ret = []*core.Transaction_Result{resultContent(t, 64)}
			good := mkBlock(t, 1, parent, 1000, first, fixed)
			if err := m.PushBlock(good); err != nil {
				t.Fatal(err)
			}
			after := memoView(t, m)
			if err := m.PushBlock(good); err != nil || memoView(t, m) != after || deliveries != 1 {
				t.Fatalf("duplicate recovery charged again: %v", err)
			}
			clean, _ := fresh()
			if err := clean.PushBlock(good); err != nil || memoView(t, clean) != after {
				t.Fatalf("recovered and fresh execution differ: %v", err)
			}
			if after.stocks != [3]int64{54 + net, 40 + net, 60} ||
				bal(t, m, addrA) != 0 || bal(t, m, addrB) != 166 || len(fees) != 2 ||
				fees[0].MemoFee != 17 || fees[1].MemoFee != 17 ||
				fees[0].NetFee+fees[1].NetFee != net ||
				(paid && after.public != before.public) || (!paid && after.public.Usage <= before.public.Usage) {
				t.Fatalf("unexpected fees/state after recovery: %+v stocks=%v", fees, after.stocks)
			}
			t.Logf("corrected from same parent and once after duplicate: A=0 B=166 netSpent=%d memoSpent=34 stocks=%v head=%d receipts=%d",
				net, after.stocks, m.Head().Num, len(fees))
		})
	}
}

func TestManagerResultBudgetEnvelopeIsSeparate(t *testing.T) {
	// Actual wire and reserved wire are admission checks, not a substitute
	// for inspecting Result contents at the bandwidth stage.
	const wireLimit = 512_000
	makeBody := func(noRetSize int, r *core.Transaction_Result) *core.Transaction {
		tx := transfer(t, addrA, addrB, 100)
		tx.RawData.Expiration = 10_000
		tx.RawData.Data = make([]byte, noRetSize)
		overhead := proto.Size(tx) - noRetSize
		tx.RawData.Data = tx.RawData.Data[:noRetSize-overhead]
		if proto.Size(tx) != noRetSize {
			t.Fatalf("fixture's no-ret envelope should be %d bytes", noRetSize)
		}
		if r != nil {
			tx.Ret = []*core.Transaction_Result{r}
		}
		return tx
	}
	opt, old := block.InclusionPolicy{Optimized: true}, block.InclusionPolicy{}
	content65 := makeBody(wireLimit-128, resultContent(t, 65))
	if e := opt.CheckCommon(content65); e != nil {
		t.Fatalf("envelope at the +128 limit should pass Common: %v", e)
	}
	if _, e := bandwidth.ResultBudgetView(content65, bandwidth.ResultInBlock); !errors.Is(e, bandwidth.ErrResultBudget) {
		t.Fatalf("an allowed envelope must not excuse a 65-byte Result: %v", e)
	}
	reservedTooLarge := makeBody(wireLimit-127, resultContent(t, 64))
	if e := opt.CheckCommon(reservedTooLarge); e == nil || !strings.Contains(e.Error(), "reserved transaction size 512001") {
		t.Fatalf("optimized +128 limit changed: %v", e)
	}
	if e := old.CheckCommon(reservedTooLarge); e != nil {
		t.Fatalf("legacy envelope should not reserve +128: %v", e)
	}
	if _, e := bandwidth.ResultBudgetView(reservedTooLarge, bandwidth.ResultInBlock); e != nil {
		t.Fatalf("a 64-byte Result meets the separate content bound: %v", e)
	}
	wireTooLarge := makeBody(wireLimit+1, nil)
	if e := old.CheckCommon(wireTooLarge); e == nil || !strings.Contains(e.Error(), "transaction size 512001") {
		t.Fatalf("512000-byte wire limit changed on empty result: %v", e)
	}
	t.Log("512000 wire cap and optimized +128 stay separate from 64 bytes of Result contents")
}
