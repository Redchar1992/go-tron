package node

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Valid 21-byte addresses include leading zero payload bytes. The malformed
// cases deliberately collide with the valid address if padded or truncated.
func addressControl(a []byte, variant string) ([]byte, string) {
	switch variant {
	case "empty":
		return nil, "want 21 bytes, got 0"
	case "short":
		return append([]byte{a[0]}, a[2:]...), "want 21 bytes, got 20"
	case "long":
		return append(bytes.Clone(a), 0), "want 21 bytes, got 22"
	case "prefix":
		return append([]byte{0x42}, a[1:]...), "want prefix 0x41, got 0x42"
	default:
		panic(variant)
	}
}

func addressTransfer(t *testing.T, mode string, owner, to []byte, amount int64) *core.Transaction {
	t.Helper()
	if mode == "trx" {
		return transfer(t, owner, to, amount)
	}
	key := "X"
	if mode == "id" {
		key = trcID
	}
	return activationContract(t, core.Transaction_Contract_TransferAssetContract, &core.TransferAssetContract{
		OwnerAddress: owner, ToAddress: to, AssetName: []byte(key), Amount: amount,
	})
}

func addressReason(tx *core.Transaction, role, reason string) string {
	return fmt.Sprintf("%v invalid %s address: %s", tx.RawData.Contract[0].Type, role, reason)
}

func addressBookRows(t *testing.T, m *Manager, from, to []byte) string {
	t.Helper()
	return "A=" + trcRaw(t, m, "a/"+string(from)) + " C=" + trcRaw(t, m, "a/"+string(to)) +
		" V1issue=" + trcRaw(t, m, "ai/X") + " V2issue=" + trcRaw(t, m, "ai2/"+trcID)
}

func TestManagerTransferAddressMatrix(t *testing.T) {
	for _, mode := range []string{"trx", "id", "name"} {
		for _, exists := range []bool{false, true} {
			run := func(role, variant string) {
				t.Run(fmt.Sprintf("%s/existing=%t/%s_%s", mode, exists, role, variant), func(t *testing.T) {
					owner := bytes.Clone(addrA)
					to := append(bytes.Repeat([]byte{0}, 20), 0x7f)
					to[0] = 0x41
					var reason string
					switch role {
					case "owner":
						owner, reason = addressControl(owner, variant)
					case "to":
						to, reason = addressControl(to, variant)
					}
					m, _ := activationTestManager(t, 1, 1, 1000)
					parent := fixtureGenesisTime(t, m, 777)
					putMemoTestProperty(t, m.state.Properties, "ALLOW_SAME_TOKEN_NAME", 0)
					if mode == "id" {
						putMemoTestProperty(t, m.state.Properties, "ALLOW_SAME_TOKEN_NAME", 1)
					}
					if mode != "trx" {
						if err := m.state.AssetIssues.Put(&core.AssetIssueContract{OwnerAddress: addrB, Id: trcID, Name: []byte("X")}, mode == "id"); err != nil {
							t.Fatal(err)
						}
					}
					// Include an exact-key synthetic row even for a malformed owner.
					seed := func(addr []byte, sun, units int64) {
						if err := m.state.Accounts.Put(&core.Account{Address: addr, Balance: sun, Asset: trcMap{"X": units}, AssetV2: trcMap{trcID: units}}); err != nil {
							t.Fatal(err)
						}
					}
					seed(owner, 3_000_000, 100)
					if exists {
						seed(to, 7, 7)
					}
					tx := timedFixture(addressTransfer(t, mode, owner, to, 40))
					before, wire := trcState(t, m), enc(t, tx)
					issues := trcRaw(t, m, "ai/X") + ":" + trcRaw(t, m, "ai2/"+trcID)
					var fees []bandwidth.Receipt
					m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...) })
					pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
					if !reflect.DeepEqual(before, trcState(t, m)) || len(fees) != 0 || m.db.Depth() != 0 || !bytes.Equal(enc(t, tx), wire) {
						t.Fatal("pre-execution changed state or transaction")
					}
					push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
					var fee, free int64
					if len(fees) == 1 {
						fee, free = fees[0].Fee, fees[0].FreeNetUsage
					}
					same := reflect.DeepEqual(before, trcState(t, m))
					pool, err := m.state.Properties.PublicBandwidth()
					if err != nil {
						t.Fatal(err)
					}
					t.Logf("matrix=%s/%t/%s/%s owner=%x to=%x pre=%t push=%t same=%t head=%d receipts=%d fee=%d free=%d pool=%d stocks=%v %s preErr=%v pushErr=%v", mode, exists, role, variant, owner, to, pre == nil, push == nil, same, m.Head().Num, len(fees), fee, free, pool.Usage, memoFeeStocks(t, m), addressBookRows(t, m, owner, to), pre, push)
					if !bytes.Equal(enc(t, tx), wire) || issues != trcRaw(t, m, "ai/X")+":"+trcRaw(t, m, "ai2/"+trcID) {
						t.Fatal("mutated wire or unsponsored issuance")
					}
					if reason != "" {
						want := addressReason(tx, role, reason)
						if pre == nil || push == nil || !strings.Contains(pre.Error(), want) || !strings.Contains(push.Error(), want) ||
							!strings.Contains(push.Error(), "block 1 tx 0") || !same || m.db.Depth() != 0 || !bytes.Equal(m.Head().ID, parent) || len(fees) != 0 {
							t.Fatalf("want %q and no effects: %v / %v", want, pre, push)
						}
						return
					}
					wantFee, net, used, initial := int64(1_100_000), int64(100_000), int64(0), int64(0)
					if exists {
						wantFee, net, used, initial = 0, 0, int64(len(wire)+64), 7
					}
					var sun, units int64
					if mode == "trx" {
						sun = 40
					} else {
						units = 40
					}
					if pre != nil || push != nil || m.Head().Num != 1 || len(fees) != 1 || fee != wantFee || fees[0].NetFee != net || free != used || pool.Usage != used ||
						bal(t, m, owner) != 3_000_000-wantFee-sun || bal(t, m, to) != initial+sun || memoFeeStocks(t, m) != [3]int64{20 + wantFee, 40, 60 + net} {
						t.Fatalf("valid transfer: %v / %v fees=%+v", pre, push, fees)
					}
					a, c := trcBalance(false, 100), trcBalance(false, initial)
					if !exists {
						c = trcBooks{}
					}
					if mode == "name" {
						a, c = trcBalance(false, 60), trcBalance(false, initial+units)
					}
					if mode == "id" {
						a.ids, c.ids = trcMap{trcID: 60}, trcMap{trcID: initial + units}
					}
					checkTrcBooks(t, m, owner, a)
					checkTrcBooks(t, m, to, c)
				})
			}
			run("valid", "leading_zero")
			for _, v := range []string{"short", "long", "prefix", "empty"} {
				run("to", v)
				run("owner", v)
			}
		}
	}
}
