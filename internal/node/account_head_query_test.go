package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestManagerLocalAccountSameHead77(t *testing.T) {
	addr := append([]byte{0x41}, make([]byte, 20)...)
	addr[20] = 0x42
	key := "a/" + string(addr)
	const opaque = "opaque store error"
	for _, c := range []struct {
		name     string
		edit     func(*testing.T, *priceKV76, *Manager, *core.Account)
		failure  string
		reads    []string
		haveHead bool
	}{
		{"balance-123-without-price", nil, "", []string{clockRow76, localTxIndexTip, key}, true},
		{"explicit-stored-zero", func(_ *testing.T, _ *priceKV76, _ *Manager, a *core.Account) { a.Balance = 0 }, "", []string{clockRow76, localTxIndexTip, key}, true},
		{"ordinary-read-error", func(_ *testing.T, k *priceKV76, _ *Manager, _ *core.Account) { k.failRow = key }, opaque, []string{clockRow76, localTxIndexTip, key}, true},
		{"definite-absence", func(_ *testing.T, _ *priceKV76, _ *Manager, a *core.Account) { a.Address = nil }, "absent", []string{clockRow76, localTxIndexTip, key}, true},
		{"conflicting-stored-address", func(_ *testing.T, _ *priceKV76, _ *Manager, a *core.Account) { a.Address[20] ^= 1 }, "", []string{clockRow76, localTxIndexTip, key}, true},
		{"negative-stored-balance", func(_ *testing.T, _ *priceKV76, _ *Manager, a *core.Account) { a.Balance = -1 }, "", []string{clockRow76, localTxIndexTip, key}, true},
		{"clock-behind-absent-account", func(t *testing.T, _ *priceKV76, m *Manager, a *core.Account) {
			a.Address = nil
			if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(m.headUnsafe().Block.BlockHeader.RawData.Timestamp - 1); err != nil {
				t.Fatal(err)
			}
		}, "ledger clock does not match head", []string{clockRow76}, false},
		{"missing-clock", func(t *testing.T, k *priceKV76, _ *Manager, _ *core.Account) {
			if err := k.Delete([]byte(clockRow76)); err != nil {
				t.Fatal(err)
			}
		}, "", []string{clockRow76}, false},
		{"malformed-clock", func(t *testing.T, k *priceKV76, _ *Manager, _ *core.Account) {
			if err := k.Put([]byte(clockRow76), []byte{0}); err != nil {
				t.Fatal(err)
			}
		}, "cannot read ledger clock", []string{clockRow76}, false},
		{"head-height-conflict", func(_ *testing.T, _ *priceKV76, m *Manager, _ *core.Account) { m.headUnsafe().Num++ }, "invalid retained head", nil, false},
		{"same-height-retained-id-conflict", func(_ *testing.T, _ *priceKV76, m *Manager, _ *core.Account) { m.headUnsafe().ID[31] ^= 1 }, "", []string{clockRow76, localTxIndexTip, key}, true},
		{"same-genesis-suffix-different-full-id", func(_ *testing.T, _ *priceKV76, m *Manager, _ *core.Account) { m.vmGenesisID[11] ^= 1 }, "", []string{clockRow76, localTxIndexTip, key}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := &priceKV76{MemKV: db.NewMemKV(), t: t}
			m := NewManager(db.NewDatabase(base), 8)
			base.m = m
			raw := priceLocalHead76(t, m)
			original := proto.CloneOf(raw)
			headBefore := bytes.Clone(m.headUnsafe().ID)
			genesisBefore := m.vmGenesisID
			row := &core.Account{Address: bytes.Clone(addr), Balance: 123, AccountName: []byte("synthetic")}
			if c.edit != nil {
				c.edit(t, base, m, row)
			}
			if row.Address != nil {
				// Put under the original key, including the corrupt-row
				// fixtures. None of these bytes are used for execution.
				data, err := proto.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				if err := base.Put([]byte(key), data); err != nil {
					t.Fatal(err)
				}
			}
			m.db.BuildSession()
			writes, depth := base.writes, m.db.Depth()
			a, h, id, genesis, err := m.LocalAccountAtHead(addr)
			t.Logf("case=%s view=%t account=%t balance=%d clockRead=%t accountRead=%t reads=%d writes=%d depth=%d id=%x genesis=%x err=%v",
				c.name, h != nil, a != nil, a.GetBalance(), slices.Contains(base.reads, clockRow76),
				slices.Contains(base.reads, key), len(base.reads), base.writes-writes, depth, id, genesis, err)
			if !slices.Equal(base.reads, c.reads) || base.writes != writes || m.db.Depth() != depth {
				t.Fatalf("unexpected read protocol or mutation: reads=%q", base.reads)
			}
			if (c.failure == "") != (err == nil) || (c.failure == "absent") != errors.Is(err, db.ErrNotFound) ||
				(c.failure != "" && c.failure != "absent" && c.failure != opaque && err.Error() != c.failure) {
				t.Fatalf("unexpected account or view error: %v", err)
			}
			if c.haveHead {
				if !proto.Equal(h, original) || id != [block.HashLen]byte(m.headUnsafe().ID) || genesis != m.vmGenesisID {
					t.Fatal("snapshot did not preserve the exact local head evidence for API validation")
				}
				h.ParentHash[31] ^= 1
				if c.failure == "" {
					if !proto.Equal(a, row) {
						t.Fatal("wrong stored account")
					}
					a.Address[20] ^= 1
					a.Balance++
					a.AccountName[0] ^= 1
					again, _, _, _, err := m.LocalAccountAtHead(addr)
					if err != nil || !proto.Equal(again, row) {
						t.Fatal("returned account aliased stored state")
					}
				} else if a != nil {
					t.Fatal("account read error carried a data result")
				}
			} else if a != nil || h != nil || id != ([block.HashLen]byte{}) || genesis != ([block.HashLen]byte{}) {
				t.Fatal("bad ledger advertised a partial view")
			}
			if !proto.Equal(m.HeadBlock().GetBlockHeader().GetRawData(), original) {
				t.Fatal("returned header aliased the retained head")
			}
			// Repair the fixture in place, then explicitly reread it.
			m.headUnsafe().Num = raw.Number
			m.headUnsafe().ID = headBefore
			m.vmGenesisID = genesisBefore
			base.failRow = ""
			if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(raw.Timestamp); err != nil {
				t.Fatal(err)
			}
			want := &core.Account{Address: bytes.Clone(addr), Balance: 123}
			if err := m.state.Accounts.Put(want); err != nil {
				t.Fatal(err)
			}
			a, h, id, genesis, err = m.LocalAccountAtHead(addr)
			if err != nil || !proto.Equal(a, want) || !proto.Equal(h, original) ||
				id != [block.HashLen]byte(headBefore) || hex.EncodeToString(genesis[:]) != config.NileGenesisID ||
				m.db.Depth() != depth || base.writes != writes {
				t.Fatalf("could not recover detached read from same Manager: %v", err)
			}
			t.Logf("restored balance=%d height=%d ms=%d depth=%d", a.Balance, h.Number, h.Timestamp, m.db.Depth())
		})
	}
}

func TestManagerLocalAccountRejectsUnverifiedLedger77(t *testing.T) {
	for _, name := range []string{"unseeded", "start-at-1", "marked-native-overlay", "diagnostic-replay"} {
		t.Run(name, func(t *testing.T) {
			base := &priceKV76{MemKV: db.NewMemKV(), t: t}
			var kv db.KV = base
			if name == "marked-native-overlay" {
				kv = &priceOverlay76{base}
			}
			m := NewManager(db.NewDatabase(kv), 8)
			base.m = m
			switch name {
			case "unseeded":
			case "start-at-1":
				tip := mkBlock(t, 1, make([]byte, block.HashLen), 1572510117000)
				id, err := block.ID(tip)
				if err != nil {
					t.Fatal(err)
				}
				if err := m.StartAt(tip, id); err != nil {
					t.Fatal(err)
				}
			default:
				priceLocalHead76(t, m)
			}
			if name == "diagnostic-replay" {
				m.EnableReplayProvisioning()
			}
			addr := append([]byte{0x41}, make([]byte, 20)...)
			if err := m.state.Accounts.Put(&core.Account{Address: addr, Balance: 123}); err != nil {
				t.Fatal(err)
			}
			writes, depth := base.writes, m.db.Depth()
			a, h, _, _, err := m.LocalAccountAtHead(addr)
			t.Logf("untrusted=%s view=%t account=%t reads=%d writes=%d depth=%d", name, h != nil, a != nil, len(base.reads), base.writes-writes, depth)
			if a != nil || h != nil || err != nil || len(base.reads) != 0 || base.writes != writes || m.db.Depth() != depth {
				t.Fatal("unverified source was queried or allowed")
			}
		})
	}
}
