package node

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/consensus"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestMainnetContractBlockCheckpointWitnessPermission(t *testing.T) {
	s, e := crypto.NewBlockSignerHex(strings.Repeat("03", 32))
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		name                                             string
		flag                                             int
		hasAccount, declared, explicit, keyMatches, want bool
	}{
		{"missing flag", -1, true, true, false, false, false},
		{"no multi-sign", 0, false, true, false, false, true},
		{"missing witness account", 1, false, true, false, false, false},
		{"account address fallback", 1, true, true, false, false, true},
		{"fallback not the signer", 1, true, false, false, false, false},
		{"different witness key", 1, true, false, true, true, true},
		{"wrong permission even when declared signed", 1, true, true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
			if tc.flag >= 0 {
				if e := m.state.Properties.PutInt64([]byte("ALLOW_MULTI_SIGN"), int64(tc.flag)); e != nil {
					t.Fatal(e)
				}
			}
			other := bytes.Clone(s.Address())
			other[20] ^= 1
			declared := other
			if tc.declared {
				declared = s.Address()
			}
			if tc.hasAccount {
				a := &core.Account{Address: declared}
				if tc.explicit {
					key := other
					if tc.keyMatches {
						key = s.Address()
					}
					a.WitnessPermission = &core.Permission{Keys: []*core.Key{{Address: key}, {Address: s.Address()}}} // first key, not any matching key
				}
				if e := m.state.Accounts.Put(a); e != nil {
					t.Fatal(e)
				}
			}
			h := &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: 65536, Timestamp: 27000, WitnessAddress: declared}}
			d, e := block.HeaderRawHash(h.RawData)
			if e != nil {
				t.Fatal(e)
			}
			h.WitnessSignature, e = s.Sign(d)
			if e != nil {
				t.Fatal(e)
			}
			b := &core.Block{BlockHeader: h}
			if e = m.checkCheckpointAdmission(b); (e == nil) != tc.want {
				t.Fatalf("accept=%v, want %t: %v", e == nil, tc.want, e)
			}
			if tc.want {
				// BlockCapsule accepts compact headers and historical padding.
				// TIP-935 imposes an inclusive 68-byte upper bound.
				h.WitnessSignature[64] += 27
				if e = m.checkCheckpointAdmission(b); e != nil {
					t.Fatal(e)
				}
				signed := append(bytes.Clone(h.WitnessSignature), 0, 1, 2, 3)
				for _, strict := range []int64{0, 1, 2} {
					if e := m.state.Properties.PutInt64([]byte("ALLOW_STRICT_ECDSA_VALIDATION"), strict); e != nil {
						t.Fatal(e)
					}
					for _, n := range []int{64, 65, 66, 67, 68, 69} {
						h.WitnessSignature = signed[:n]
						e = m.checkCheckpointAdmission(b)
						want := n >= 65 && (strict != 1 || n <= 68)
						if want && e != nil || !want && !errors.Is(e, consensus.ErrSignatureInvalid) {
							t.Fatalf("strict=%d length=%d: %v", strict, n, e)
						}
					}
				}
				h.WitnessSignature = nil
				if e = m.checkCheckpointAdmission(b); !errors.Is(e, consensus.ErrSignatureMissing) {
					t.Fatal(e)
				}
			}
		})
	}
}

func TestMainnetContractBlockTAPOSRing(t *testing.T) {
	m := NewManager(db.NewDatabase(db.NewMemKV()), 0)
	id := func(n uint64) []byte {
		v := make([]byte, 32)
		binary.BigEndian.PutUint64(v, n)
		binary.BigEndian.PutUint64(v[8:], n+303)
		return v
	}
	raw := func(n uint64) *core.TransactionRaw {
		v := id(n)
		return &core.TransactionRaw{RefBlockBytes: v[6:8], RefBlockHash: v[8:16], RefBlockNum: 999999}
	} // unused by Java
	check := func(r *core.TransactionRaw, want bool) {
		t.Helper()
		if e := block.CheckTAPOS(r, m.state.RecentBlock); (e == nil) != want {
			t.Fatalf("TAPOS(%x/%x) expected %v: %v", r.GetRefBlockBytes(), r.GetRefBlockHash(), want, e)
		}
	}
	for _, n := range []uint64{0, 1, 65534, 65535} {
		if e := m.state.SaveRecentBlock(id(n)); e != nil {
			t.Fatal(e)
		}
		check(raw(n), true)
	}
	check(raw(65536), false)
	check(raw(65537), false)
	m.db.BuildSession()
	for _, n := range []uint64{65536, 65537} {
		if e := m.state.SaveRecentBlock(id(n)); e != nil {
			t.Fatal(e)
		}
		check(raw(n), true)
		check(raw(n-65536), false)
	}
	if !m.db.Revoke() {
		t.Fatal("failed to revoke child rows")
	}
	check(raw(0), true)
	check(raw(1), true)
	check(raw(65536), false)
	for _, delta := range []int{-1, 1} {
		r := raw(1)
		r.RefBlockBytes = make([]byte, 2+delta)
		check(r, false)
		r = raw(1)
		r.RefBlockHash = make([]byte, 8+delta)
		check(r, false)
	}
	check(nil, false)
}
