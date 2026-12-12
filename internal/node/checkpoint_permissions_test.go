package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Keys belong only to the controlled two-transaction block. Never re-sign
// the mainnet target, even for its negative-control replay.
func checkpointTestKey(t *testing.T, b byte) *crypto.BlockSigner {
	t.Helper()
	k, err := crypto.NewBlockSignerHex(strings.Repeat(fmt.Sprintf("%02x", b), 32))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func signCheckpointTx(t *testing.T, tx *core.Transaction, k byte) {
	t.Helper()
	sig, err := checkpointTestKey(t, k).Sign(actuator.TxID(tx))
	if err != nil {
		t.Fatal(err)
	}
	tx.Signature = [][]byte{sig}
}

func checkpointActiveKey(t *testing.T) []*core.Permission {
	t.Helper()
	mask := make([]byte, 32)
	mask[3] = 0x80 // TriggerSmartContract = 31
	return []*core.Permission{{Id: 2, Type: core.Permission_Active, Threshold: 2, Operations: mask,
		Keys: []*core.Key{{Address: checkpointTestKey(t, 12).Address(), Weight: 2}}}}
}

func checkNativePermissionInputs(t *testing.T, fixture string, good nativeStores, payer []byte) {
	t.Helper()
	for _, tc := range []struct {
		name string
		raw  []byte
		ok   bool
	}{
		{"missing", nil, false}, {"short", []byte{0, 0, 1}, false}, {"int", []byte{0, 0, 0, 1}, true},
		{"long", []byte{0, 0, 0, 0, 1}, false}, {"java long", n64(1), false},
		{"zero", []byte{0, 0, 0, 0}, false}, {"negative", bytes.Repeat([]byte{255}, 4), false},
	} {
		t.Run("signature limit "+tc.name, func(t *testing.T) {
			s := maps.Clone(good)
			s["properties"] = maps.Clone(good["properties"])
			if tc.raw == nil {
				delete(s["properties"], "TOTAL_SIGN_NUM")
			} else {
				s.add("properties", []byte("TOTAL_SIGN_NUM"), tc.raw)
			}
			path := t.TempDir()
			saveStores(t, path, s)
			r, e := CheckpointReplayFile(fixture, path, "")
			if tc.ok {
				if e != nil || r.AcceptedTransactions != 2 {
					t.Fatalf("valid native int: %v", e)
				}
				return
			}
			if e == nil || !strings.Contains(e.Error(), "TOTAL_SIGN_NUM") || r.AcceptedTransactions != 0 || r.BillsChecked != 0 {
				t.Fatalf("invalid native sign count admitted: %v", e)
			}
		})
	}
	// When the VM payer is known absent the block-wide check must use
	// ACTIVE_DEFAULT_OPERATIONS from the parent. A future transfer cannot
	// supply the explicit key from the successful control.
	for _, tc := range []struct {
		name, prop string
		value      []byte
		reason     string
		prefix     bool
	}{
		{"oversized fork votes", "FORK_VERSION_27", bytes.Repeat([]byte{1}, 1025), "FORK_VERSION_27", false},
		{"missing default operations", "ACTIVE_DEFAULT_OPERATIONS", nil, "ACTIVE_DEFAULT_OPERATIONS", false},
		{"short default operations", "ACTIVE_DEFAULT_OPERATIONS", make([]byte, 31), "ACTIVE_DEFAULT_OPERATIONS", false},
		{"long default operations", "ACTIVE_DEFAULT_OPERATIONS", make([]byte, 33), "ACTIVE_DEFAULT_OPERATIONS", false},
		{"operation disabled", "ACTIVE_DEFAULT_OPERATIONS", make([]byte, 32), "operations do not allow", true},
		{"operation permitted but not a member", "ACTIVE_DEFAULT_OPERATIONS", checkpointActiveKey(t)[0].Operations, "no positive key weight", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := maps.Clone(good)
			s["properties"] = maps.Clone(good["properties"])
			if tc.prop == "ACTIVE_DEFAULT_OPERATIONS" {
				s["account"] = maps.Clone(good["account"])
				delete(s["account"], string(payer))
			}
			if tc.value != nil {
				s.add("properties", []byte(tc.prop), tc.value)
			}
			path := t.TempDir()
			saveStores(t, path, s)
			r, e := CheckpointReplayExport(fixture, path, "", t.TempDir())
			if e == nil || !strings.Contains(e.Error(), tc.reason) || r == nil ||
				(r.ParentReadSet != "") != tc.prefix || r.AcceptedTransactions != 0 || r.BillsChecked != 0 {
				t.Fatalf("want %s (prefix %t), got %v", tc.reason, tc.prefix, e)
			}
		})
	}
	t.Run("last permission checked before first index or fee", func(t *testing.T) {
		s := maps.Clone(good)
		// Neither the trans store nor the charge for tx 0 should be reached.
		delete(s, "trans")
		s["account"] = maps.Clone(good["account"])
		bad := checkpointActiveKey(t)
		bad[0].Threshold++
		s.add("account", payer, enc(t, &core.Account{Address: payer, ActivePermission: bad}))
		path := t.TempDir()
		saveStores(t, path, s)
		r, e := CheckpointReplayExport(fixture, path, "", t.TempDir())
		if e == nil || !strings.Contains(e.Error(), "tx 1") || !strings.Contains(e.Error(), "threshold") || r.ParentReadSet == "" || r.Settlement != nil || r.AcceptedTransactions != 0 || r.BillsChecked != 0 {
			t.Fatalf("incorrect permission rejection order: %v", e)
		}
		again, err := CheckpointReplayFile(fixture, r.ParentReadSet, "")
		if err == nil || err.Error() != e.Error() || again.AcceptedTransactions != 0 {
			t.Fatalf("wrong prefix rejection: %v", err)
		}
	})
}

func checkPermissionReadSet(t *testing.T, fixture string, pack, points map[string]json.RawMessage, payer []byte) {
	t.Helper()
	for prop, key := range map[string]string{
		"TOTAL_SIGN_NUM":            "properties:" + hex.EncodeToString([]byte("TOTAL_SIGN_NUM")),
		"MAINTENANCE_TIME_INTERVAL": "properties:" + hex.EncodeToString([]byte("MAINTENANCE_TIME_INTERVAL")),
		"FORK_VERSION_27":           "properties:" + hex.EncodeToString([]byte("FORK_VERSION_27")),
		"active payer":              "account:" + hex.EncodeToString(payer),
	} {
		t.Run("omitted "+prop, func(t *testing.T) {
			if _, ok := points[key]; !ok {
				t.Fatal("missing observed input", prop)
			}
			changed := maps.Clone(points)
			delete(changed, key)
			clone := maps.Clone(pack)
			clone["points"], _ = json.Marshal(changed)
			r, e := CheckpointReplayExport(fixture, writeControlReadSet(t, clone), "", t.TempDir())
			if e == nil || !strings.Contains(e.Error(), "unknown checkpoint point "+key) || r.ParentReadSet != "" || r.AcceptedTransactions != 0 {
				t.Fatalf("missing %s silently defaulted or exported: %v", prop, e)
			}
		})
	}
}

func checkPermissionChild(t *testing.T, fixture, parent string, good nativeStores, payer []byte) {
	t.Helper()
	for _, row := range []struct{ store, key, logical string }{
		{"properties", "TOTAL_SIGN_NUM", "p/"},
		{"properties", "FORK_VERSION_27", "p/"},
		{"account", string(payer), "a/"},
	} {
		t.Run("changed child "+row.store+" "+hex.EncodeToString([]byte(row.key)), func(t *testing.T) {
			s := maps.Clone(good)
			s[row.store] = maps.Clone(good[row.store])
			value := bytes.Clone(s[row.store][row.key])
			if row.store == "account" {
				var a core.Account
				if err := proto.Unmarshal(value, &a); err != nil || len(a.ActivePermission) != 1 {
					t.Fatalf("invalid control account: %v", err)
				}
				a.ActivePermission[0].Threshold++
				value = enc(t, &a)
			} else {
				// Both changed property values still admit both transactions.
				// Execution alone cannot distinguish the two child snapshots.
				value[len(value)-1] ^= 1
			}
			s.add(row.store, []byte(row.key), value)
			dir := t.TempDir()
			saveStores(t, dir, s)
			r, err := CheckpointReplayFile(fixture, parent, dir)
			want := "postState:" + hex.EncodeToString([]byte(row.logical+row.key))
			if err == nil || r == nil || r.BillsMatched != 2 || r.ChildKeysMatched+1 != r.ChildKeysChecked ||
				len(r.Divergences) != 1 || r.Divergences[0].Field != want {
				t.Fatalf("wrong permission-state divergence, want only %s: %v", want, err)
			}
		})
	}
}
