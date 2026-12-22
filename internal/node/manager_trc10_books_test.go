package node

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const trcID = nativeTestAsset

type trcMap = map[string]int64
type trcBooks struct{ old, ids trcMap }

func trcTx(t *testing.T, byID bool, amount int64) *core.Transaction {
	t.Helper()
	key := "X"
	if byID {
		key = trcID
	}
	return activationContract(t, core.Transaction_Contract_TransferAssetContract, &core.TransferAssetContract{
		OwnerAddress: addrA, ToAddress: addrC, AssetName: []byte(key), Amount: amount,
	})
}

func trcManager(t *testing.T, byID bool, a, c trcBooks, create, issue bool) (*Manager, []byte) {
	t.Helper()
	m, _ := activationTestManager(t, 1, 1, 1000)
	parent := fixtureGenesisTime(t, m, 777)
	var mode int64
	if byID {
		mode = 1
	}
	putMemoTestProperty(t, m.state.Properties, "ALLOW_SAME_TOKEN_NAME", mode)
	if err := m.state.Accounts.Put(&core.Account{Address: addrA, Balance: 2_000_000, Asset: a.old, AssetV2: a.ids}); err != nil {
		t.Fatal(err)
	}
	if !create {
		if err := m.state.Accounts.Put(&core.Account{Address: addrC, Asset: c.old, AssetV2: c.ids}); err != nil {
			t.Fatal(err)
		}
	}
	if issue {
		if err := m.state.AssetIssues.Put(&core.AssetIssueContract{OwnerAddress: addrB, Name: []byte("X"), Id: trcID}, byID); err != nil {
			t.Fatal(err)
		}
	}
	return m, parent
}

// Only for the tiny synthetic MemKV, never a native snapshot.
func trcState(t *testing.T, m *Manager) []db.KVPair {
	t.Helper()
	pairs, err := m.db.Scan(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pairs
}

func trcRaw(t *testing.T, m *Manager, key string) string {
	t.Helper()
	b, err := m.db.Get([]byte(key))
	if errors.Is(err, db.ErrNotFound) {
		return "-"
	}
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", b)
}

func checkTrcBooks(t *testing.T, m *Manager, addr []byte, want trcBooks) {
	t.Helper()
	a, err := m.state.Accounts.Get(addr)
	if err != nil || !maps.Equal(a.Asset, want.old) || !maps.Equal(a.AssetV2, want.ids) {
		t.Fatalf("account %x: got %v (%v); want V1=%v V2=%v", addr, a, err, want.old, want.ids)
	}
}

func TestManagerTRC10HistoricalBooks(t *testing.T) {
	idA, idC := trcBooks{nil, trcMap{trcID: 100}}, trcBooks{nil, trcMap{trcID: 7}}
	oldA, oldC := trcBooks{trcMap{"X": 100}, idA.ids}, trcBooks{trcMap{"X": 7}, idC.ids}
	for _, tc := range []struct {
		name                string
		id, create, noIssue bool
		a, c, wantA, wantC  trcBooks
		reject              string
	}{
		{"id", true, false, false, idA, idC, trcBooks{nil, trcMap{trcID: 60}}, trcBooks{nil, trcMap{trcID: 47}}, ""},
		{"id_both", true, false, false,
			trcBooks{trcMap{trcID: 88}, idA.ids}, trcBooks{trcMap{trcID: 51}, idC.ids},
			trcBooks{trcMap{trcID: 88}, trcMap{trcID: 60}}, trcBooks{trcMap{trcID: 51}, trcMap{trcID: 47}}, ""},
		{"id_only_legacy_payer", true, false, false, trcBooks{trcMap{trcID: 100}, nil}, idC, trcBooks{}, trcBooks{}, "insufficient asset"},
		{"id_only_legacy_receiver", true, false, false, idA, trcBooks{trcMap{trcID: 51}, nil},
			trcBooks{nil, trcMap{trcID: 60}}, trcBooks{trcMap{trcID: 51}, trcMap{trcID: 40}}, ""},
		{"name", false, false, false, oldA, oldC,
			trcBooks{trcMap{"X": 60}, trcMap{trcID: 60}}, trcBooks{trcMap{"X": 47}, trcMap{trcID: 47}}, ""},
		{"name_alias", false, false, false,
			trcBooks{oldA.old, trcMap{trcID: 100, "X": 88}}, trcBooks{oldC.old, trcMap{trcID: 7, "X": 51}},
			trcBooks{trcMap{"X": 60}, trcMap{trcID: 60, "X": 88}}, trcBooks{trcMap{"X": 47}, trcMap{trcID: 47, "X": 51}}, ""},
		{"name_without_legacy", false, false, false, trcBooks{nil, trcMap{"X": 88, trcID: 100}}, oldC,
			trcBooks{}, trcBooks{}, "insufficient asset"},
		{"id_new_missing_issue", true, true, true, idA, trcBooks{}, trcBooks{}, trcBooks{}, "TRC10 issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent := trcManager(t, tc.id, tc.a, tc.c, tc.create, !tc.noIssue)
			tx := timedFixture(trcTx(t, tc.id, 40))
			wire, before := enc(t, tx), trcState(t, m)
			var fees []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, r []bandwidth.Receipt) { fees = append(fees, r...) })
			pre := m.preExecuteTransaction(tx, actuator.BlockContext{Number: 1, Timestamp: 1000})
			if !reflect.DeepEqual(trcState(t, m), before) || len(fees) != 0 || m.db.Depth() != 0 || !bytes.Equal(enc(t, tx), wire) {
				t.Fatal("pre-execution changed data")
			}
			push := m.PushBlock(mkBlock(t, 1, parent, 1000, tx))
			var total, free int64
			if len(fees) == 1 {
				total, free = fees[0].Fee, fees[0].FreeNetUsage
			}
			t.Logf("case=%s pre=%t push=%t head=%d receipts=%d total=%d free=%d stocks=%v A=%s C=%s V1issue=%s V2issue=%s preErr=%v pushErr=%v",
				tc.name, pre == nil, push == nil, m.Head().Num, len(fees), total, free, memoFeeStocks(t, m),
				trcRaw(t, m, "a/"+string(addrA)), trcRaw(t, m, "a/"+string(addrC)), trcRaw(t, m, "ai/X"), trcRaw(t, m, "ai2/"+trcID), pre, push)
			if tc.reject != "" {
				if pre == nil || push == nil || !strings.Contains(pre.Error(), tc.reject) || !strings.Contains(push.Error(), tc.reject) ||
					!reflect.DeepEqual(trcState(t, m), before) || len(fees) != 0 || !bytes.Equal(m.Head().ID, parent) || m.db.Depth() != 0 {
					t.Fatalf("expected %q without effects: %v / %v", tc.reject, pre, push)
				}
				return
			}
			if pre != nil || push != nil || !bytes.Equal(enc(t, tx), wire) || m.Head().Num != 1 || len(fees) != 1 ||
				total != 0 || free != int64(len(wire)+64) || memoFeeStocks(t, m) != [3]int64{20, 40, 60} ||
				activationView(t, m).public.Usage != free || bal(t, m, addrA) != 2_000_000 {
				t.Fatalf("unfunded or wrong lane: %v / %v; fees=%+v", pre, push, fees)
			}
			checkTrcBooks(t, m, addrA, tc.wantA)
			checkTrcBooks(t, m, addrC, tc.wantC)
		})
	}
}
