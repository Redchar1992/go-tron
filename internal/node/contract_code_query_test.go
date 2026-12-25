package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/sha3"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type codePoint94 struct {
	value []byte
	err   error
}

type codeKV94 struct {
	*ledgerKV93
	override map[string]codePoint94
}

func (k *codeKV94) Get(key []byte) ([]byte, error) {
	if t := k.check; t != nil && strings.HasPrefix(string(key), "abi/") {
		t.Error("runtime code read touched the ABI side table")
	}
	value, err := k.ledgerKV93.Get(key)
	if alternate, ok := k.override[string(key)]; ok {
		return alternate.value, alternate.err
	}
	return value, err
}

type nativeCodeKV94 struct{ *codeKV94 }

func (*nativeCodeKV94) CheckpointView() {}

type managerCodeFixture94 struct {
	ledgerFixture93
	backend *codeKV94
}

func newManagerCodeFixture94(t *testing.T, native bool) managerCodeFixture94 {
	t.Helper()
	archive := historyArchive84(t)
	branch, _ := historySyntheticBranch84(t, archive)
	head, genesis, alt := historicalID84(t, archive[1]), historicalID84(t, archive[0]), historicalID84(t, branch[1])
	ledger := &ledgerKV93{MemKV: db.NewMemKV()}
	k := &codeKV94{ledgerKV93: ledger, override: make(map[string]codePoint94)}
	var base db.KV = k
	if native {
		base = &nativeCodeKV94{k}
	}
	m := NewManager(db.NewDatabase(base), 8)
	k.m = m
	if err := m.Start(archive[0]); err != nil {
		t.Fatal(err)
	}
	if err := m.khaos.Start(archive[1]); err != nil {
		t.Fatal(err)
	}
	if err := m.state.Properties.SaveLatestBlockHeaderTimestamp(archive[1].GetBlockHeader().GetRawData().GetTimestamp()); err != nil {
		t.Fatal(err)
	}
	if err := m.db.Put([]byte(localTxIndexTip), head[:]); err != nil {
		t.Fatal(err)
	}
	m.historicalBlock = func([]byte) (*core.Block, error) {
		t.Error("runtime code query tried to fetch history")
		return nil, errors.New("unexpected historical lookup")
	}
	addr := address.Address{0x41, 0x94, 0x01}
	return managerCodeFixture94{ledgerFixture93{m: m, k: ledger, addr: addr.Bytes(), head: head, genesis: genesis, alt: alt, native: native}, k}
}

func inputRuntime94(t *testing.T) []byte {
	t.Helper()
	raw, err := hex.DecodeString("006003fea1ff00")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func keccakOracle94(data []byte) []byte {
	h := sha3.NewLegacyKeccak256()
	_, _ = h.Write(data)
	return h.Sum(nil)
}

func (f managerCodeFixture94) contract(t *testing.T, runtime, hash []byte) {
	t.Helper()
	account := &core.Account{Address: f.addr, Type: core.AccountType_Contract, Code: []byte{0xab, 0xcd}}
	if err := f.m.state.Accounts.Put(account); err != nil {
		t.Fatal(err)
	}
	if err := f.m.state.Contracts.PutMetadata(&core.SmartContract{
		ContractAddress: f.addr,
		Bytecode:        []byte{0xce, 1}, // Deliberately not the stored runtime bytes.
		CodeHash:        hash,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.m.state.Contracts.PutCode(f.addr, runtime); err != nil {
		t.Fatal(err)
	}
}

func (f managerCodeFixture94) put(t *testing.T, key string, value []byte) {
	t.Helper()
	if err := f.m.db.Put([]byte(key), value); err != nil {
		t.Fatal(err)
	}
}

func (f managerCodeFixture94) remove(t *testing.T, key string) {
	t.Helper()
	if err := f.m.db.Delete([]byte(key)); err != nil {
		t.Fatal(err)
	}
}

func (f managerCodeFixture94) metadataKey() string { return "m/" + string(f.addr) }
func (f managerCodeFixture94) runtimeKey() string  { return "c/" + string(f.addr) }

func (f managerCodeFixture94) fullReadOrder() []string {
	return []string{clockRow76, localTxIndexTip, f.key(), f.metadataKey(), f.runtimeKey()}
}

func (f managerCodeFixture94) want(t *testing.T, expected []byte, view bool, wantError string, reads ...string) {
	t.Helper()
	head := f.m.HeadBlock().GetBlockHeader().GetRawData()
	f.query(t, "runtime code", reads, func() {
		code, resolved, raw, id, genesis, err := f.m.LocalContractCodeAtHead(f.addr)
		t.Logf("runtime=%x view=%t resolved=%x head=%x genesis=%x error=%v", code, raw != nil, resolved[:], id, genesis, err)
		if view {
			canonical, _ := address.FromBytes(f.addr)
			if err != nil || resolved != canonical || !proto.Equal(raw, head) || raw == nil ||
				id != f.head || genesis != f.genesis || !bytes.Equal(code, expected) {
				t.Error("expected verified, original runtime bytes and their local evidence")
			}
			if len(code) > 0 {
				code[0] ^= 1
			}
			if raw != nil {
				raw.Timestamp++
				raw.ParentHash[31] ^= 1
			}
			return
		}
		if code != nil || resolved != (address.Address{}) || raw != nil ||
			id != ([block.HashLen]byte{}) || genesis != ([block.HashLen]byte{}) ||
			errors.Is(err, db.ErrNotFound) || (wantError == "" && err != nil) ||
			(wantError != "" && (err == nil || err.Error() != wantError)) {
			t.Error("invalid view returned partial code evidence, a false absence or the wrong error")
		}
	})
}

func TestManagerLocalContractCodeProjection94(t *testing.T) {
	f := newManagerCodeFixture94(t, false)
	code := inputRuntime94(t)
	t.Run("raw-runtime-not-init-or-account", func(t *testing.T) {
		f.contract(t, code, nil)
		f.want(t, code, true, "", f.fullReadOrder()...)
	})
	t.Run("runtime-hash-and-detached-return", func(t *testing.T) {
		f.contract(t, code, keccakOracle94(code))
		alias := bytes.Clone(code)
		f.backend.override[f.runtimeKey()] = codePoint94{value: alias}
		f.want(t, code, true, "", f.fullReadOrder()...)
		if !bytes.Equal(alias, code) {
			t.Fatal("reply aliased the code reader's buffer")
		}
		delete(f.backend.override, f.runtimeKey())
		f.want(t, code, true, "", f.fullReadOrder()...)
	})
	t.Run("present-empty-with-or-without-hash", func(t *testing.T) {
		for _, hash := range [][]byte{nil, keccakOracle94(nil)} {
			f.contract(t, nil, hash)
			f.want(t, nil, true, "", f.fullReadOrder()...)
		}
	})
	t.Run("normal-with-proven-absence", func(t *testing.T) {
		f.seedAccount(t, 123)
		f.remove(t, f.metadataKey())
		f.remove(t, f.runtimeKey())
		f.want(t, nil, true, "", f.fullReadOrder()...)
	})
}

func TestManagerLocalContractCodeInvalidRows94(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*testing.T, managerCodeFixture94)
		err  error
		n    int
	}{
		{"missing-account", func(t *testing.T, f managerCodeFixture94) {
			f.remove(t, f.key())
		}, errLocalCodeAccount, 3},
		{"account-address-mismatch", func(t *testing.T, f managerCodeFixture94) {
			wrong := bytes.Clone(f.addr)
			wrong[20] ^= 1
			row, err := proto.Marshal(&core.Account{Address: wrong, Type: core.AccountType_Contract})
			if err != nil {
				t.Fatal(err)
			}
			f.put(t, f.key(), row)
		}, errLocalCodeAccount, 3},
		{"account-read-failure", func(_ *testing.T, f managerCodeFixture94) {
			f.backend.override[f.key()] = codePoint94{err: errors.New("private account failure")}
		}, errLocalCodeAccount, 3},
		{"missing-metadata", func(t *testing.T, f managerCodeFixture94) {
			f.remove(t, f.metadataKey())
		}, errLocalCodeMetadata, 4},
		{"invalid-metadata-wire", func(t *testing.T, f managerCodeFixture94) {
			f.put(t, f.metadataKey(), []byte{0x80})
		}, errLocalCodeMetadata, 4},
		{"metadata-address-mismatch", func(t *testing.T, f managerCodeFixture94) {
			wrong := bytes.Clone(f.addr)
			wrong[3] ^= 1
			row, err := proto.Marshal(&core.SmartContract{ContractAddress: wrong})
			if err != nil {
				t.Fatal(err)
			}
			f.put(t, f.metadataKey(), row)
		}, errLocalCodeMetadata, 4},
		{"empty-metadata-row", func(t *testing.T, f managerCodeFixture94) {
			f.put(t, f.metadataKey(), nil)
		}, errLocalCodeMetadata, 4},
		{"missing-runtime-does-not-use-creation-or-account", func(t *testing.T, f managerCodeFixture94) {
			f.remove(t, f.runtimeKey())
		}, errLocalCodeRows, 5},
		{"bad-code-hash", func(t *testing.T, f managerCodeFixture94) {
			digest := keccakOracle94(inputRuntime94(t))
			digest[31] ^= 1
			f.contract(t, inputRuntime94(t), digest)
		}, errLocalCodeRows, 5},
		{"short-code-hash", func(t *testing.T, f managerCodeFixture94) {
			f.contract(t, inputRuntime94(t), keccakOracle94(inputRuntime94(t))[:31])
		}, errLocalCodeRows, 5},
		{"present-empty-with-mismatched-hash", func(t *testing.T, f managerCodeFixture94) {
			f.contract(t, nil, keccakOracle94(inputRuntime94(t)))
		}, errLocalCodeRows, 5},
		{"runtime-io-error-with-bytes", func(t *testing.T, f managerCodeFixture94) {
			f.backend.override[f.runtimeKey()] = codePoint94{value: inputRuntime94(t), err: errors.New("private runtime I/O")}
		}, errLocalCodeRows, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newManagerCodeFixture94(t, false)
			code := inputRuntime94(t)
			f.contract(t, code, keccakOracle94(code))
			c.edit(t, f)
			f.want(t, nil, false, c.err.Error(), f.fullReadOrder()[:c.n]...)
			clear(f.backend.override)
			f.contract(t, code, keccakOracle94(code))
			f.want(t, code, true, "", f.fullReadOrder()...)
		})
	}
}

func TestManagerLocalContractCodeDefiniteNormal94(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*testing.T, managerCodeFixture94)
		err  error
		n    int
	}{
		{"account-code-marker", func(t *testing.T, f managerCodeFixture94) {
			if err := f.m.state.Accounts.Put(&core.Account{Address: f.addr, Code: []byte{0}}); err != nil {
				t.Fatal(err)
			}
		}, errLocalCodeAccount, 3},
		{"account-code-hash-marker", func(t *testing.T, f managerCodeFixture94) {
			if err := f.m.state.Accounts.Put(&core.Account{Address: f.addr, CodeHash: keccakOracle94(nil)}); err != nil {
				t.Fatal(err)
			}
		}, errLocalCodeAccount, 3},
		{"metadata-is-present-even-when-empty", func(t *testing.T, f managerCodeFixture94) {
			f.put(t, f.metadataKey(), nil)
		}, errLocalCodeMetadata, 4},
		{"metadata-error-mixed-with-absence", func(_ *testing.T, f managerCodeFixture94) {
			f.backend.override[f.metadataKey()] = codePoint94{err: errors.Join(db.ErrNotFound, errors.New("private I/O"))}
		}, errLocalCodeMetadata, 4},
		{"metadata-bytes-with-absence", func(_ *testing.T, f managerCodeFixture94) {
			f.backend.override[f.metadataKey()] = codePoint94{value: []byte{0x01}, err: db.ErrNotFound}
		}, errLocalCodeMetadata, 4},
		{"runtime-row-empty-not-absent", func(t *testing.T, f managerCodeFixture94) {
			f.put(t, f.runtimeKey(), nil)
		}, errLocalCodeRows, 5},
		{"runtime-error-mixed-with-absence", func(_ *testing.T, f managerCodeFixture94) {
			f.backend.override[f.runtimeKey()] = codePoint94{err: errors.Join(db.ErrNotFound, errors.New("private I/O"))}
		}, errLocalCodeRows, 5},
		{"runtime-zero-bytes-with-absence", func(_ *testing.T, f managerCodeFixture94) {
			f.backend.override[f.runtimeKey()] = codePoint94{value: []byte{}, err: db.ErrNotFound}
		}, errLocalCodeRows, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newManagerCodeFixture94(t, false)
			f.seedAccount(t, 123)
			c.edit(t, f)
			f.want(t, nil, false, c.err.Error(), f.fullReadOrder()[:c.n]...)
			clear(f.backend.override)
			f.seedAccount(t, 123)
			f.remove(t, f.metadataKey())
			f.remove(t, f.runtimeKey())
			f.want(t, nil, true, "", f.fullReadOrder()...)
		})
	}
}

func TestManagerLocalContractCodeLedger94(t *testing.T) {
	f := newManagerCodeFixture94(t, false)
	code := inputRuntime94(t)
	f.contract(t, code, keccakOracle94(code))
	ms := f.m.HeadBlock().GetBlockHeader().GetRawData().GetTimestamp()
	if err := f.m.state.Properties.SaveLatestBlockHeaderTimestamp(ms - 1); err != nil {
		t.Fatal(err)
	}
	f.want(t, nil, false, "ledger clock does not match head", clockRow76)
	if err := f.m.state.Properties.SaveLatestBlockHeaderTimestamp(ms); err != nil {
		t.Fatal(err)
	}
	f.put(t, localTxIndexTip, f.alt[:])
	f.want(t, nil, false, ledgerTipConflict93, clockRow76, localTxIndexTip)
	f.put(t, localTxIndexTip, f.head[:])
	f.want(t, code, true, "", f.fullReadOrder()...)

	f.m.db.BuildSession()
	overlay := []byte{0, 0xef, 0}
	f.contract(t, overlay, keccakOracle94(overlay))
	// These three data reads are satisfied by the current session.
	f.want(t, overlay, true, "", clockRow76, localTxIndexTip)
	if !f.m.db.Revoke() {
		t.Fatal("missing fixture session")
	}
	f.want(t, code, true, "", f.fullReadOrder()...)
}

func TestManagerLocalContractCodeUntrustedView94(t *testing.T) {
	for _, name := range []string{"diagnostic", "native-overlay", "snapshot"} {
		t.Run(name, func(t *testing.T) {
			f := newManagerCodeFixture94(t, name == "native-overlay")
			switch name {
			case "diagnostic":
				f.m.EnableReplayProvisioning()
			case "snapshot":
				f.m.vmSnapshotID = f.head
			}
			f.want(t, nil, false, "")
		})
	}
}
