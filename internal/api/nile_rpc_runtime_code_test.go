package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const getCode94 = "eth_getCode"

type rpcCodeSource94 struct {
	raw               *core.BlockHeaderRaw
	headID, genesisID [block.HashLen]byte
	rows              map[address.Address][]byte
	reads             []address.Address
	onRead            func([]byte)
	fail              error
	replaceAddress    *address.Address
	other             int
}

func (b *rpcCodeSource94) HeadBlock() *core.Block {
	b.other++
	return nil
}

func (b *rpcCodeSource94) Account([]byte) (*core.Account, error) {
	b.other++
	return nil, nil
}

func (b *rpcCodeSource94) LocalContractCodeAtHead(input []byte) ([]byte, address.Address, *core.BlockHeaderRaw, [block.HashLen]byte, [block.HashLen]byte, error) {
	target, _ := address.FromBytes(input)
	b.reads = append(b.reads, target)
	if b.onRead != nil {
		b.onRead(input)
	}
	code, ok := b.rows[target]
	if !ok {
		return nil, address.Address{}, nil, [block.HashLen]byte{}, [block.HashLen]byte{}, fmt.Errorf("private fixture: missing code for %x", input)
	}
	if b.replaceAddress != nil {
		target = *b.replaceAddress
	}
	return code, target, b.raw, b.headID, b.genesisID, b.fail
}

func codeReads94(t *testing.T, b *rpcCodeSource94, want ...address.Address) {
	t.Helper()
	t.Logf("same-view code reads=%x other=%d", b.reads, b.other)
	if !slices.Equal(b.reads, want) || b.other != 0 {
		t.Errorf("want target reads=%x and no other backend read", want)
	}
	b.reads, b.other = nil, 0
}

func codeFixture94(t *testing.T) (*Server, *rpcCodeSource94, address.Address, address.Address, address.Address) {
	t.Helper()
	cfg, zero := nile44(t)
	one := firstHistoricalHead63(t)
	id0, id1 := archiveAnchors88(t, zero, one)
	a := address.Address{0x41, 0x94, 0x01}
	empty, normal := a, a
	empty[2], normal[2] = 2, 3
	b := &rpcCodeSource94{
		raw:       one.BlockHeader.RawData,
		headID:    [block.HashLen]byte(nile45Bytes(t, id1[2:])),
		genesisID: [block.HashLen]byte(nile45Bytes(t, id0[2:])),
		rows:      map[address.Address][]byte{a: nile45Bytes(t, "006003fea1ff00"), empty: nil, normal: nil},
	}
	s := New(cfg, slog.Default())
	s.SetBackend(b)
	return s, b, a, empty, normal
}

func TestNileRPCRuntimeCodeOriginal94(t *testing.T) {
	s, b, a, empty, normal := codeFixture94(t)
	for _, c := range []struct {
		name, selector string
		addr           address.Address
		want           string
	}{
		{"contract-20", fmt.Sprintf("0x%x", a.Hash()), a, "0x006003fea1ff00"},
		{"contract-21", "0x" + a.Hex(), a, "0x006003fea1ff00"},
		{"empty-runtime-row", empty.Hex(), empty, "0x"},
		{"normal-account", normal.Hex(), normal, "0x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reply := rpc44(t, s, "9007199254740993", getCode94, fmt.Sprintf("[%q,\"latest\"]", c.selector))
			want44String(t, reply, c.want)
			codeReads94(t, b, c.addr)
		})
	}
}

func callCode94(t *testing.T, s *Server, value, tag string) rpc44Reply {
	t.Helper()
	params, err := json.Marshal([]string{value, tag})
	if err != nil {
		t.Fatal(err)
	}
	return rpc44(t, s, "9007199254740993", getCode94, string(params))
}

func TestNileRPCRuntimeCodeParameters94(t *testing.T) {
	s, b, a, _, _ := codeFixture94(t)
	for _, c := range []struct{ spelling, tag string }{
		{a.Hex(), "LATEST"},
		{"0X" + strings.ToUpper(a.Hex()), "LaTeSt"},
		{fmt.Sprintf("%x", a.Hash()), "latest"},
		{fmt.Sprintf("0X%X", a.Hash()), "latest"},
	} {
		want44String(t, callCode94(t, s, c.spelling, c.tag), "0x006003fea1ff00")
		codeReads94(t, b, a)
	}
	for _, params := range []string{"[]", "null", "[null,null]", fmt.Sprintf("[%q]", a.Hex()),
		fmt.Sprintf("[%q,true]", a.Hex()), "[123,\"latest\"]", "[{},\"latest\"]", "[null,\"latest\"]",
		fmt.Sprintf("[%q,\"latest\",null]", a.Hex()), fmt.Sprintf("[%q,\"latest\",%q]", a.Hex(), a.Hex())} {
		want44Err(t, rpc44(t, s, "9007199254740993", getCode94, params), -32602, "invalid params: expected one address and latest")
		codeReads94(t, b)
	}
	for _, spelling := range []string{
		"", "0x", "0x0X" + a.Hex(), "0X0x" + a.Hex(), " 0x" + a.Hex(), a.Hex() + " ",
		a.Hex()[:5] + "\t" + a.Hex()[6:], "42" + a.Hex()[2:], a.Base58(), a.Hex()[1:], a.Hex() + "00",
		a.Hex()[:len(a.Hex())-1] + "g", a.Hex()[:len(a.Hex())-1] + "０",
	} {
		want44Err(t, callCode94(t, s, spelling, "latest"), -32602, "invalid params: expected a 20-byte or canonical Nile hex address")
		codeReads94(t, b)
	}
	for _, tag := range []string{"", "0x0", "0x1", "0x5b", "earliest", "pending", "safe", "finalized", " latest", "latest ", "lateſt"} {
		want44Err(t, callCode94(t, s, a.Hex(), tag), -32602, "invalid params: runtime code is only available at latest")
		codeReads94(t, b)
	}
	want44Err(t, rpc44(t, s, "9007199254740993", getCode94, "{}"), -32600, "invalid JSON-RPC request")
	codeReads94(t, b)
	want44String(t, callCode94(t, s, a.Hex(), "latest"), "0x006003fea1ff00")
	codeReads94(t, b, a)
}

type noSameViewCode94 struct{ other int }

func (b *noSameViewCode94) HeadBlock() *core.Block                { b.other++; return nil }
func (b *noSameViewCode94) Account([]byte) (*core.Account, error) { b.other++; return nil, nil }

func TestNileRPCRuntimeCodeProfilesAndEvidence94(t *testing.T) {
	s, b, a, _, emptyNormal := codeFixture94(t)
	good := s.cfg
	wrong := *good
	wrong.ChainID = "wrong"
	for _, c := range []*config.Config{&wrong, {Network: "unknown"}} {
		s.cfg = c
		want44Err(t, callCode94(t, s, a.Hex(), "latest"), -32003, "invalid chain identity configuration")
		codeReads94(t, b)
	}
	s.cfg = &config.Config{}
	want44Err(t, callCode94(t, s, a.Hex(), "latest"), -32601, "method not found: eth_getCode")
	codeReads94(t, b)
	s.cfg = good
	unbound := &noSameViewCode94{}
	s.SetBackend(unbound)
	want44Err(t, callCode94(t, s, a.Hex(), "latest"), -32001, "local runtime code view is unavailable")
	if unbound.other != 0 {
		t.Fatal("unsupported backend received an independent head or account lookup")
	}
	s.SetBackend(b)
	original := *b
	for _, c := range []struct {
		name, message string
		code          int
		edit          func()
	}{
		{"unavailable-header", "local runtime code view is unavailable", -32001, func() { b.raw = nil }},
		{"unavailable-genesis", "local runtime code view is unavailable", -32001, func() { b.genesisID = [block.HashLen]byte{} }},
		{"foreign-genesis", "local block does not match the Nile genesis identity", -32002, func() { b.genesisID[9] ^= 1 }},
		{"retained-id-differs-from-header", "invalid local block header", -32005, func() { b.headID[31] ^= 1 }},
		{"bad-header-encoding", "invalid local block header", -32005, func() {
			b.raw = proto.CloneOf(b.raw)
			b.raw.ProtoReflect().SetUnknown([]byte{0x80})
		}},
		{"bad-head-one-anchor", "local block does not match the Nile genesis identity", -32002, func() {
			b.raw = proto.CloneOf(b.raw)
			b.raw.ParentHash[31] ^= 1
			digest := blockID53(t, b.raw)
			b.headID = [block.HashLen]byte(nile45Bytes(t, digest[2:]))
		}},
		{"wrong-account-address", "local runtime code does not match requested address", -32011, func() { b.replaceAddress = &emptyNormal }},
		{"evidence-and-read-error", "could not verify local runtime code", -32603, func() {
			b.fail = errors.New("synthetic private storage detail")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			*b = original
			c.edit()
			want44Err(t, callCode94(t, s, a.Hex(), "latest"), c.code, c.message)
			codeReads94(t, b, a)
		})
	}
	*b = original
	missing := a
	missing[20] ^= 1
	want44Err(t, callCode94(t, s, missing.Hex(), "latest"), -32603, "could not verify local runtime code")
	codeReads94(t, b, missing)
	other := &noSameViewCode94{}
	b.onRead = func([]byte) { s.SetBackend(other); s.SetBackend(b) }
	want44Err(t, callCode94(t, s, a.Hex(), "latest"), -32001, "node state source changed; retry")
	codeReads94(t, b, a)
	if other.other != 0 {
		t.Fatal("rebound request must not query new source")
	}
	b.onRead = func(lookup []byte) { lookup[20] ^= 1 }
	want44String(t, callCode94(t, s, a.Hex(), "latest"), "0x006003fea1ff00")
	codeReads94(t, b, a)
	b.onRead = nil
	want44String(t, callCode94(t, s, emptyNormal.Hex(), "latest"), "0x")
	codeReads94(t, b, emptyNormal)
}
