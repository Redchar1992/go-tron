package api

import (
	"bytes"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	balance49ABI    = "0x0000000000000000000000000000000000000042"
	balance49Native = "410000000000000000000000000000000000000042"
)

type balance49Backend struct {
	read       func([]byte) (*core.Account, error)
	lookupIDs  []string
	otherCalls int
}

func (b *balance49Backend) HeadBlock() *core.Block {
	b.otherCalls++
	return nil
}

func (b *balance49Backend) Account(addr []byte) (*core.Account, error) {
	b.lookupIDs = append(b.lookupIDs, hex.EncodeToString(addr))
	return b.read(addr)
}

func TestNileRPCBalanceOriginal(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := new(balance49Backend)
	s.SetBackend(b)
	for _, c := range []struct {
		name, tag, want string
		wantCalls       int
	}{
		{"ok", "latest", "0x7b", 1},
		{"zero", "latest", "0x0", 1},
		{"unavailable", "latest", "", 1},
		{"missing", "latest", "", 1},
		{"negative", "latest", "", 1},
		{"other", "latest", "", 1},
		{"historical", "0x1", "", 0},
		{"finalized", "finalized", "", 0},
		{"restored", "latest", "0x7b", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.read = func(addr []byte) (*core.Account, error) {
				a := &core.Account{Address: bytes.Clone(addr), Balance: 123}
				switch c.name {
				case "unavailable":
					return nil, errors.New("private fixture diagnostic")
				case "missing":
					return nil, nil
				case "negative":
					a.Balance = -1
				case "other":
					a.Address[20] ^= 1
				case "zero":
					a.Balance = 0
				}
				return a, nil
			}
			n := len(b.lookupIDs)
			rep := rpc44(t, s, "1", "eth_getBalance", "[\""+balance49ABI+"\",\""+c.tag+"\"]")
			ids := b.lookupIDs[n:]
			t.Logf("original case=%s tag=%s method=eth_getBalance reader=Account calls=%d other=%d", c.name, c.tag, len(ids), b.otherCalls)
			if len(ids) != c.wantCalls || (len(ids) == 1 && ids[0] != balance49Native) || b.otherCalls != 0 {
				t.Errorf("wrong Account lookup: %v other=%d, want %d Account calls", ids, b.otherCalls, c.wantCalls)
			}
			if c.want == "" {
				if rep.Error == nil || rep.Result != nil {
					t.Errorf("unproven balance returned as a result: %s", rep.Result)
				}
			} else {
				want44String(t, rep, c.want)
			}
		})
	}
}

func read49(t *testing.T, s *Server, b *balance49Backend, label, params string, count int) rpc44Reply {
	t.Helper()
	n := len(b.lookupIDs)
	rep := rpc44(t, s, "\"balance\"", "eth_getBalance", params)
	ids := b.lookupIDs[n:]
	t.Logf("matrix case=%s method=eth_getBalance reader=Account calls=%d other=%d", label, len(ids), b.otherCalls)
	if len(ids) != count || (count == 1 && ids[0] != balance49Native) || b.otherCalls != 0 {
		t.Fatalf("wrong Account lookup: ids=%v other=%d want %d matching Account calls", ids, b.otherCalls, count)
	}
	return rep
}

func balance49Account(value int64) func([]byte) (*core.Account, error) {
	return func(a []byte) (*core.Account, error) {
		return &core.Account{Address: bytes.Clone(a), Balance: value}, nil
	}
}

func TestNileRPCBalanceAddressFormats(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	addr, err := address.FromBytes(nile45Bytes(t, balance49Native))
	if err != nil {
		t.Fatal(err)
	}
	b := &balance49Backend{read: balance49Account(123)}
	s.SetBackend(b)
	for _, c := range []struct{ name, in string }{
		{"abi-hex", balance49ABI},
		{"native-hex", balance49Native},
		{"prefixed-native-hex", "0X" + balance49Native},
		{"base58-check", addr.Base58()},
		{"trimmed-abi", " " + balance49ABI + " "},
	} {
		t.Run(c.name, func(t *testing.T) {
			want44String(t, read49(t, s, b, c.name, "["+strconv.Quote(c.in)+"]", 1), "0x7b")
		})
	}
	b.read = balance49Account(0)
	want44String(t, read49(t, s, b, "zero-capsule", "[\""+balance49Native+"\",\"latest\"]", 1), "0x0")
}

func TestNileRPCBalanceRejectsSelectorsBeforeState(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := &balance49Backend{read: balance49Account(123)}
	s.SetBackend(b)
	addr := strconv.Quote(balance49ABI)
	unsupported := "balance state is only available at latest"
	for _, tag := range []string{"0x0", "0x1", "0xABC", "earliest", "safe", "finalized", "pending"} {
		t.Run(tag, func(t *testing.T) {
			want44Err(t, read49(t, s, b, tag, "["+addr+","+strconv.Quote(tag)+"]", 0), -32010, unsupported)
		})
	}
	for _, c := range []struct{ label, params, why string }{
		{"unknown-tag", "[" + addr + ",\"future\"]", "invalid params: invalid block selector"},
		{"leading-zero-height", "[" + addr + ",\"0x01\"]", "invalid params: invalid block selector"},
		{"empty-height", "[" + addr + ",\"0x\"]", "invalid params: invalid block selector"},
		{"non-hex-height", "[" + addr + ",\"0xg\"]", "invalid params: invalid block selector"},
		{"decimal-number", "[" + addr + ",1]", "invalid params: block selector must be a string"},
		{"null-tag", "[" + addr + ",null]", "invalid params: block selector must be a string"},
		{"object-selector", "[" + addr + ",{\"blockNumber\":\"0x1\"}]", "invalid params: block selector must be a string"},
		{"extra-arg", "[" + addr + ",\"latest\",false]", "invalid params: expected address and optional block selector"},
		{"no-address", "[]", "invalid params: missing address"},
		{"non-string-address", "[1]", "invalid params: address must be a string"},
		{"empty-address", "[\"\"]", "invalid params: address is required"},
	} {
		t.Run(c.label, func(t *testing.T) {
			want44Err(t, read49(t, s, b, c.label, c.params, 0), -32602, c.why)
		})
	}
}

func TestNileRPCBalanceRejectsUnprovedAccounts(t *testing.T) {
	cfg, _ := nile44(t)
	for _, c := range []struct {
		name    string
		read    func([]byte) (*core.Account, error)
		code    int
		message string
	}{
		{"unavailable", func(a []byte) (*core.Account, error) {
			return &core.Account{Address: bytes.Clone(a), Balance: 0}, errors.New("private account storage detail")
		}, -32603, "could not read selected local account"},
		{"missing", func([]byte) (*core.Account, error) { return nil, nil }, -32001, "selected local account state is unavailable"},
		{"no-returned-address", func([]byte) (*core.Account, error) { return &core.Account{}, nil }, -32011, "local account does not match requested address"},
		{"abi-form-in-state", func(a []byte) (*core.Account, error) { return &core.Account{Address: a[1:], Balance: 123}, nil }, -32011, "local account does not match requested address"},
		{"wrong-prefix", func(a []byte) (*core.Account, error) {
			a[0] = 0x42
			return &core.Account{Address: a, Balance: 123}, nil
		}, -32011, "local account does not match requested address"},
		{"modified-buffer", func(a []byte) (*core.Account, error) { a[20] ^= 1; return &core.Account{Address: a, Balance: 123}, nil }, -32011, "local account does not match requested address"},
		{"negative", balance49Account(-1), -32012, "invalid local account balance"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := &balance49Backend{read: c.read}
			s.SetBackend(b)
			want44Err(t, read49(t, s, b, c.name, "[\""+balance49ABI+"\"]", 1), c.code, c.message)
		})
	}
}

func TestNileRPCBalanceBindingAndRecovery(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	good := &balance49Backend{read: balance49Account(123)}
	other := &balance49Backend{read: func(a []byte) (*core.Account, error) {
		a[20] ^= 1
		return &core.Account{Address: a, Balance: 55}, nil
	}}
	params := "[\"" + balance49ABI + "\",\"latest\"]"
	want44Err(t, read49(t, s, good, "no-backend", params, 0), -32001, "selected local account state is unavailable")
	s.SetBackend(good)
	want44String(t, read49(t, s, good, "original-binding", params, 1), "0x7b")
	stale := &balance49Backend{read: func(a []byte) (*core.Account, error) {
		s.SetBackend(other)
		return &core.Account{Address: bytes.Clone(a), Balance: 0}, nil
	}}
	s.SetBackend(stale)
	want44Err(t, read49(t, s, stale, "rebound-during-read", params, 1), -32001, "node state source changed during balance lookup")
	want44Err(t, read49(t, s, other, "new-backend-wrong-address", params, 1), -32011, "local account does not match requested address")
	s.SetBackend(good)
	want44String(t, read49(t, s, good, "recovered-current-account", params, 1), "0x7b")
}

func TestNileRPCBalanceConfigAndLegacy(t *testing.T) {
	good := &balance49Backend{read: balance49Account(123)}
	params := "[\"" + balance49ABI + "\",\"finalized\"]"
	for _, c := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"mixed-profile", func(c *config.Config) { c.ChainID = "0x2b6653dc" }},
		{"nile-version-without-profile", func(c *config.Config) { c.Network = ""; c.ChainID = ""; c.Genesis = nil }},
		{"nile-genesis-without-profile", func(c *config.Config) {
			c.Network = ""
			c.ChainID = ""
			c.Net.P2PVersion = config.Default().Net.P2PVersion
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, _ := nile44(t)
			c.edit(cfg)
			s := New(cfg, slog.Default())
			s.SetBackend(good)
			want44Err(t, read49(t, s, good, c.name, params, 0), -32003, "invalid chain identity configuration")
		})
	}
	legacy := New(config.Default(), slog.Default())
	legacy.SetBackend(good)
	want44String(t, read49(t, legacy, good, "legacy-selector-contract", params, 1), "0x7b")
	good.read = func([]byte) (*core.Account, error) { return nil, errors.New("legacy opaque control") }
	want44String(t, read49(t, legacy, good, "legacy-read-error-contract", params, 1), "0x0")
}

func TestNileRPCBalanceRejectsMalformedAddress(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := &balance49Backend{read: balance49Account(123)}
	s.SetBackend(b)
	param := "[\"42" + balance49Native[2:] + "\"]"
	rep := read49(t, s, b, "invalid-native-address-prefix", param, 0)
	if rep.Error == nil || rep.Result != nil || rep.Error.Code != -32602 ||
		!strings.HasPrefix(rep.Error.Message, "invalid params: address: want prefix") {
		t.Fatalf("malformed address not rejected: %s %+v", rep.Result, rep.Error)
	}
}
