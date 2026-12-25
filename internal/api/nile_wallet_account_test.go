package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type nativeAccountReply50 struct {
	httpCode    int
	body        string
	json, grpc  *core.Account
	grpcCode    codes.Code
	grpcMessage string
}

func queryAccount50(t *testing.T, s *Server, text string, addr []byte, before ...func()) nativeAccountReply50 {
	t.Helper()
	if len(before) != 0 {
		before[0]()
	}
	r := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/wallet/getaccount?address="+url.QueryEscape(text), nil))
	out := nativeAccountReply50{httpCode: r.Code, body: r.Body.String()}
	if r.Code == http.StatusOK {
		out.json = new(core.Account)
		if err := protojson.Unmarshal(r.Body.Bytes(), out.json); err != nil {
			t.Fatalf("bad native body: %v", err)
		}
	}
	if len(before) != 0 {
		before[0]()
	}
	res, err := grpcDesc46(t, walletGRPCServiceDesc, "GetAccount").Handler(&walletGRPCServer{api: s}, t.Context(), func(dst any) error {
		dst.(*core.Account).Address = bytes.Clone(addr)
		return nil
	}, nil)
	out.grpc, _ = res.(*core.Account)
	out.grpcCode = status.Code(err)
	out.grpcMessage = status.Convert(err).Message()
	return out
}

func accountSummary50(a *core.Account) string {
	if a == nil {
		return "none"
	}
	return fmt.Sprintf("%x:%d", a.GetAddress(), a.GetBalance())
}

func TestNileWalletAccountOriginal(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := new(balance49Backend)
	s.SetBackend(b)
	owner := nile45Bytes(t, balance49Native)
	for _, c := range []struct {
		name     string
		httpCode int
		code     codes.Code
	}{
		{"ok", 200, codes.OK},
		{"zero", 200, codes.OK},
		{"other", 502, codes.DataLoss},
		{"negative", 502, codes.DataLoss},
		{"missing", 503, codes.Unavailable},
		{"unavailable", 500, codes.Internal},
		{"absent", 404, codes.NotFound},
		{"restored", 200, codes.OK},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.read = func(a []byte) (*core.Account, error) {
				out := &core.Account{Address: bytes.Clone(a), Balance: 123}
				switch c.name {
				case "zero":
					out.Balance = 0
				case "other":
					out.Address[20] ^= 1
				case "negative":
					out.Balance = -1
				case "missing":
					return nil, nil
				case "unavailable":
					return nil, errors.New("private local storage diagnostic")
				case "absent":
					return nil, db.ErrNotFound
				}
				return out, nil
			}
			n := len(b.lookupIDs)
			got := queryAccount50(t, s, balance49Native, owner)
			ids := b.lookupIDs[n:]
			t.Logf("original case=%s http=%d json=%s grpc=%s protobuf=%s calls=%d other=%d body=%s",
				c.name, got.httpCode, accountSummary50(got.json), got.grpcCode, accountSummary50(got.grpc), len(ids), b.otherCalls, got.body)
			if got.httpCode != c.httpCode || got.grpcCode != c.code {
				t.Errorf("want HTTP %d gRPC %s", c.httpCode, c.code)
			}
			if len(ids) != 2 || ids[0] != balance49Native || ids[1] != balance49Native || b.otherCalls != 0 {
				t.Errorf("wrong calls %v other=%d", ids, b.otherCalls)
			}
			if c.code == codes.OK {
				n := int64(123)
				if c.name == "zero" {
					n = 0
				}
				want := &core.Account{Address: owner, Balance: n}
				if !proto.Equal(got.json, want) || !proto.Equal(got.grpc, want) {
					t.Errorf("native account response changed")
				}
			} else if got.json != nil || got.grpc != nil {
				t.Errorf("failed lookup returned an account")
			}
		})
	}
}

type accountWant50 struct {
	httpCode int
	code     codes.Code
	why      string
	want     *core.Account
	calls    int
}

func checkAccount50(t *testing.T, s *Server, b *balance49Backend, label, text string, native []byte, want accountWant50, before ...func()) {
	t.Helper()
	n := len(b.lookupIDs)
	out := queryAccount50(t, s, text, native, before...)
	read := b.lookupIDs[n:]
	t.Logf("matrix case=%s http=%d json=%s grpc=%s protobuf=%s calls=%d other=%d message=%q body=%s",
		label, out.httpCode, accountSummary50(out.json), out.grpcCode, accountSummary50(out.grpc), len(read), b.otherCalls, out.grpcMessage, out.body)
	if out.httpCode != want.httpCode || out.grpcCode != want.code || len(read) != want.calls || b.otherCalls != 0 {
		t.Fatalf("unexpected statuses or calls: HTTP %d %s, gRPC %s %s, Account %v, other %d", out.httpCode, out.body, out.grpcCode, out.grpcMessage, read, b.otherCalls)
	}
	for _, id := range read {
		if id != balance49Native {
			t.Fatalf("wrong lookup target %s", id)
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out.body), &fields); err != nil {
		t.Fatal(err)
	}
	if want.code == codes.OK {
		if want.want == nil || !proto.Equal(out.json, want.want) || !proto.Equal(out.grpc, want.want) {
			t.Fatal("native account contents changed")
		}
		if _, present := fields["balance"]; present != (want.want.GetBalance() != 0) {
			t.Fatalf("changed protojson zero behavior: %s", out.body)
		}
		return
	}
	var message string
	if out.json != nil || out.grpc != nil || out.grpcMessage != want.why ||
		len(fields) != 1 || json.Unmarshal(fields["Error"], &message) != nil || message != want.why {
		t.Fatalf("response is not the expected sanitized error: HTTP %s; gRPC %s", out.body, out.grpcMessage)
	}
}

func TestNileWalletAccountResultsAndErrorKinds(t *testing.T) {
	cfg, _ := nile44(t)
	owner := nile45Bytes(t, balance49Native)
	for _, c := range []struct {
		name     string
		read     func([]byte) (*core.Account, error)
		httpCode int
		code     codes.Code
		why      string
	}{
		{"wrapped-absent", func([]byte) (*core.Account, error) {
			return nil, fmt.Errorf("account path: %w", db.ErrNotFound)
		}, 404, codes.NotFound, "account not found"},
		{"lookalike-error-text", func([]byte) (*core.Account, error) {
			return nil, errors.New(db.ErrNotFound.Error())
		}, 500, codes.Internal, "could not read selected local account"},
		{"joined-opaque-error", func([]byte) (*core.Account, error) {
			return nil, fmt.Errorf("wrapped: %w", errors.Join(db.ErrNotFound, io.ErrUnexpectedEOF))
		}, 500, codes.Internal, "could not read selected local account"},
		{"joined-definite-absence", func([]byte) (*core.Account, error) {
			return nil, errors.Join(db.ErrNotFound, fmt.Errorf("another absent key witness: %w", db.ErrNotFound))
		}, 404, codes.NotFound, "account not found"},
		{"closed-store", func([]byte) (*core.Account, error) {
			return nil, fmt.Errorf("private store path: %w", db.ErrClosed)
		}, 503, codes.Unavailable, "selected local account state is unavailable"},
		{"absent-with-capsule", func(a []byte) (*core.Account, error) {
			return &core.Account{Address: a, Balance: 123}, db.ErrNotFound
		}, 502, codes.DataLoss, "conflicting local account read result"},
		{"read-error-with-capsule", func(a []byte) (*core.Account, error) {
			return &core.Account{Address: a, Balance: 123}, errors.New("private local storage diagnostic")
		}, 500, codes.Internal, "could not read selected local account"},
		{"missing-returned-address", func([]byte) (*core.Account, error) {
			return &core.Account{Balance: 123}, nil
		}, 502, codes.DataLoss, "local account does not match requested address"},
		{"mutated-buffer", func(a []byte) (*core.Account, error) {
			a[20] ^= 1
			return &core.Account{Address: a, Balance: 123}, nil
		}, 502, codes.DataLoss, "local account does not match requested address"},
		{"wrong-prefix", func(a []byte) (*core.Account, error) {
			a[0] = 0x42
			return &core.Account{Address: a, Balance: 123}, nil
		}, 502, codes.DataLoss, "local account does not match requested address"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := &balance49Backend{read: c.read}
			s.SetBackend(b)
			checkAccount50(t, s, b, c.name, balance49Native, owner, accountWant50{c.httpCode, c.code, c.why, nil, 2})
			if !bytes.Equal(owner, nile45Bytes(t, balance49Native)) {
				t.Fatal("mutated original request")
			}
		})
	}
}

func TestNileWalletAccountAddressForms(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	owner := nile45Bytes(t, balance49Native)
	addr, err := address.FromBytes(owner)
	if err != nil {
		t.Fatal(err)
	}
	persisted := &core.Account{Address: bytes.Clone(owner), Balance: 123, AccountName: []byte("synthetic-account")}
	b := &balance49Backend{read: func(_ []byte) (*core.Account, error) { return persisted, nil }}
	s.SetBackend(b)
	for _, c := range []struct{ name, text string }{
		{"native-hex", balance49Native},
		{"20-byte-abi-http", balance49ABI},
		{"base58-check", addr.Base58()},
	} {
		checkAccount50(t, s, b, c.name, c.text, owner, accountWant50{200, codes.OK, "", persisted, 2})
	}
	for _, c := range []struct {
		name, text string
		id         []byte
	}{
		{"missing-request-address", "", nil},
		{"invalid-request-prefix", "42" + balance49Native[2:], append([]byte{0x42}, owner[1:]...)},
		{"short-request-address", "0x41", []byte{0x41}},
	} {
		checkAccount50(t, s, b, c.name, c.text, c.id, accountWant50{400, codes.InvalidArgument, "invalid account address", nil, 0})
	}
	w := &walletGRPCServer{api: s}
	n := len(b.lookupIDs)
	out, err := grpcDesc46(t, walletGRPCServiceDesc, "GetAccount").Handler(w, t.Context(), func(dst any) error {
		dst.(*core.Account).Address = bytes.Clone(owner[1:])
		return nil
	}, nil)
	a, _ := out.(*core.Account)
	t.Logf("native-abi-grpc grpc=%s hasAccount=%t calls=%d", status.Code(err), a != nil, len(b.lookupIDs)-n)
	if a != nil || status.Code(err) != codes.InvalidArgument || len(b.lookupIDs) != n {
		t.Fatal("gRPC did not require a native 21-byte address")
	}
}

func TestNileWalletAccountConfigurationAndLegacy(t *testing.T) {
	owner := nile45Bytes(t, balance49Native)
	b := &balance49Backend{read: balance49Account(123)}
	for _, c := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"invalid-nile-chain", func(c *config.Config) { c.ChainID = "0x2b6653dc" }},
		{"unbound-nile-genesis", func(c *config.Config) {
			c.Network = ""
			c.ChainID = ""
			c.Net.P2PVersion = config.Default().Net.P2PVersion
		}},
		{"unbound-nile-version", func(c *config.Config) { c.Network = ""; c.ChainID = ""; c.Genesis = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, _ := nile44(t)
			c.edit(cfg)
			s := New(cfg, slog.Default())
			s.SetBackend(b)
			checkAccount50(t, s, b, c.name, balance49Native, owner, accountWant50{503, codes.Unavailable, "invalid chain identity configuration", nil, 0})
		})
	}
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	checkAccount50(t, s, b, "no-backend", balance49Native, owner, accountWant50{503, codes.Unavailable, "node state is not ready", nil, 0})

	legacy := New(config.Default(), slog.Default())
	legacy.SetBackend(b)
	checkAccount50(t, legacy, b, "legacy-account", balance49Native, owner, accountWant50{200, codes.OK, "", &core.Account{Address: owner, Balance: 123}, 2})
	b.read = func([]byte) (*core.Account, error) { return nil, errors.New("legacy opaque backend error") }
	checkAccount50(t, legacy, b, "legacy-opaque", balance49Native, owner, accountWant50{404, codes.NotFound, "account not found", nil, 2})
}

func TestNileWalletAccountRebindAndRecover(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	owner := nile45Bytes(t, balance49Native)
	current := &balance49Backend{read: balance49Account(87)}
	for _, mode := range []string{"old-success", "old-absence"} {
		t.Run(mode, func(t *testing.T) {
			stale := &balance49Backend{read: func(a []byte) (*core.Account, error) {
				s.SetBackend(current)
				if mode == "old-absence" {
					return nil, db.ErrNotFound
				}
				return &core.Account{Address: a, Balance: 0}, nil
			}}
			currentReads := len(current.lookupIDs)
			checkAccount50(t, s, stale, mode, balance49Native, owner,
				accountWant50{503, codes.Unavailable, "node state source changed during account lookup", nil, 2},
				func() { s.SetBackend(stale) })
			if len(current.lookupIDs) != currentReads {
				t.Fatal("read was repeated against new source")
			}
			checkAccount50(t, s, current, "recovered-same-instance", balance49Native, owner,
				accountWant50{200, codes.OK, "", &core.Account{Address: owner, Balance: 87}, 2})
		})
	}
}

func TestNileWalletAccountSolidityGuardUnchanged(t *testing.T) {
	cfg, _ := nile44(t)
	s := New(cfg, slog.Default())
	b := &balance49Backend{read: balance49Account(123)}
	s.SetBackend(b)
	owner := nile45Bytes(t, balance49Native)
	w := &walletGRPCServer{api: s}
	path := ""
	out, err := grpcDesc46(t, walletSolidityGRPCServiceDesc, "GetAccount").Handler(w, t.Context(), func(dst any) error {
		dst.(*core.Account).Address = bytes.Clone(owner)
		return nil
	}, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		path = info.FullMethod
		return h(ctx, req)
	})
	t.Logf("solidity %s grpc=%s hasResult=%t AccountCalls=%d other=%d", path, status.Code(err), out != nil, len(b.lookupIDs), b.otherCalls)
	if status.Code(err) != codes.Unavailable || out != nil || len(b.lookupIDs) != 0 || b.otherCalls != 0 ||
		path != "/protocol.WalletSolidity/GetAccount" || !strings.Contains(err.Error(), "independent solid state") {
		t.Fatalf("Solidity guard did not intercept account lookup: %v %v", out, err)
	}
}
