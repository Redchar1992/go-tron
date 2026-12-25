package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	nileReadOnly75 = "Nile is read-only; transaction submission is disabled"
	badIdentity75  = "invalid chain identity configuration"
)

// No network, queue, wallet or state writer exists behind this spy.
type submissionSpy75 struct {
	genesis                         *core.Block
	submits, heads, heights, others int
}

func (b *submissionSpy75) PushTransaction(*core.Transaction) ([]byte, error) {
	b.submits++
	return nil, errors.New("unexpected submission in an offline rejection test")
}

func (b *submissionSpy75) HeadBlock() *core.Block {
	b.heads++
	return b.genesis
}

func (b *submissionSpy75) BlockByNumber(n int64) (*core.Block, error) {
	b.heights++
	if n != 0 {
		return nil, errors.New("unexpected height")
	}
	return b.genesis, nil
}

func (b *submissionSpy75) Account([]byte) (*core.Account, error) {
	b.others++
	return nil, errors.New("unexpected account query")
}

// This empty body records even an attempt to start application parsing.
type emptySubmissionBody75 struct{ reads int }

func (b *emptySubmissionBody75) Read([]byte) (int, error) {
	b.reads++
	return 0, errors.New("private empty body diagnostic")
}

func (*emptySubmissionBody75) Close() error { return nil }

func submitHTTP75(t *testing.T, s *Server, method string, want int, message string) {
	t.Helper()
	r := httptest.NewRequest(method, "/wallet/broadcasttransaction", nil)
	body := new(emptySubmissionBody75)
	r.Body = body
	w := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(w, r)
	var fields map[string]string
	t.Logf("HTTP=%d body=%s reads=%d", w.Code, w.Body.String(), body.reads)
	if w.Code != want || w.Header().Get("Content-Type") != "application/json" ||
		json.Unmarshal(w.Body.Bytes(), &fields) != nil || len(fields) != 1 ||
		fields["Error"] != message || body.reads != 0 {
		t.Fatalf("expected only HTTP %d %q without reading the body", want, message)
	}
}

func submissionDescriptor75(t *testing.T, s *Server, dec func(any) error, intercept grpc.UnaryServerInterceptor) (any, error) {
	t.Helper()
	return grpcDesc46(t, walletGRPCServiceDesc, "BroadcastTransaction").Handler(
		&walletGRPCServer{api: s}, t.Context(), dec, intercept)
}

func submitGRPC75(t *testing.T, s *Server, want codes.Code, message string, beforeNext func()) {
	t.Helper()
	decodes, intercepts := 0, 0
	got, err := submissionDescriptor75(t, s, func(in any) error {
		decodes++
		if _, ok := in.(*core.Transaction); !ok {
			t.Fatalf("wrong decoder type: %T", in)
		}
		return nil // Leave the transport's zero-value request empty.
	}, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		intercepts++
		if info.FullMethod != "/protocol.Wallet/BroadcastTransaction" || decodes != 1 {
			t.Fatalf("unexpected gRPC interceptor route or sequence: %s decodes=%d", info.FullMethod, decodes)
		}
		if beforeNext != nil {
			beforeNext()
		}
		return next(ctx, req)
	})
	t.Logf("gRPC=%s result=%t decodes=%d interceptors=%d message=%q", status.Code(err), got != nil,
		decodes, intercepts, status.Convert(err).Message())
	if got != nil || status.Code(err) != want || status.Convert(err).Message() != message ||
		decodes != 1 || intercepts != 1 {
		t.Fatalf("expected only gRPC %s %q, got %v / %v", want, message, got, err)
	}
}

func rejectSubmission75(t *testing.T, s *Server, validNile bool) {
	t.Helper()
	httpCode, rpcCode, grpcCode, message := 503, -32003, codes.FailedPrecondition, badIdentity75
	if validNile {
		httpCode, rpcCode, grpcCode, message = 403, -32017, codes.PermissionDenied, nileReadOnly75
	}
	submitHTTP75(t, s, http.MethodPost, httpCode, message)
	// Ensure neither missing business arguments nor an empty value changes
	// the policy, and that opaque request IDs survive the refusal.
	want44Err(t, rpc44(t, s, "9007199254740993", "eth_sendRawTransaction", "[]"), rpcCode, message)
	want44Err(t, rpc44(t, s, "\"read-only-75\"", "eth_sendRawTransaction", `[""]`), rpcCode, message)
	submitGRPC75(t, s, grpcCode, message, nil)
}

func TestNileSubmissionPolicyProfiles75(t *testing.T) {
	for _, c := range []struct {
		name      string
		validNile bool
		noBackend bool
		edit      func(*config.Config) *config.Config
	}{
		{name: "valid-nile", validNile: true},
		{name: "valid-nile-no-backend", validNile: true, noBackend: true},
		{name: "missing-config", edit: func(*config.Config) *config.Config { return nil }},
		{name: "missing-config-and-backend", noBackend: true, edit: func(*config.Config) *config.Config { return nil }},
		{name: "mixed-chain-id", edit: func(cfg *config.Config) *config.Config { cfg.ChainID = "private-config-value"; return cfg }},
		{name: "missing-nile-genesis", edit: func(cfg *config.Config) *config.Config { cfg.Genesis = nil; return cfg }},
		{name: "foreign-network-name", edit: func(cfg *config.Config) *config.Config { cfg.Network = "private-config-value"; return cfg }},
		{name: "unbound-with-nile-marker", edit: func(cfg *config.Config) *config.Config {
			cfg.Network, cfg.ChainID = "", "" // P2P marker still present.
			return cfg
		}},
		{name: "unbound-with-copied-genesis", edit: func(cfg *config.Config) *config.Config {
			cfg.Network, cfg.ChainID, cfg.Net.P2PVersion = "", "", 0
			return cfg
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, zero := nile44(t)
			if c.edit != nil {
				cfg = c.edit(cfg)
			}
			s := New(cfg, slog.Default())
			b := &submissionSpy75{genesis: zero}
			if !c.noBackend {
				s.SetBackend(b)
			}
			rejectSubmission75(t, s, c.validNile)
			t.Logf("backed=%t submits=%d head=%d heights=%d others=%d", !c.noBackend, b.submits, b.heads, b.heights, b.others)
			if b.submits+b.heads+b.heights+b.others != 0 {
				t.Fatal("configured refusal reached a backend")
			}
		})
	}
	t.Run("legacy-policy-only", func(t *testing.T) {
		legacy := New(config.Default(), slog.Default())
		if failure := legacy.transactionSubmissionError(); failure != nil {
			t.Fatalf("valid unbound legacy no longer reaches the unchanged branch: %v", failure)
		}
		t.Log("valid unbound configuration kept the old policy branch; no method called")
	})
}

func TestNileSubmissionTransportAndRecovery75(t *testing.T) {
	cfg, zero := nile44(t)
	s := New(cfg, slog.Default())
	old, next := &submissionSpy75{}, &submissionSpy75{genesis: zero}
	s.SetBackend(old)
	t.Run("http-and-rpc-envelope-before-policy", func(t *testing.T) {
		submitHTTP75(t, s, http.MethodGet, 405, "broadcasttransaction requires POST")
		w := httptest.NewRecorder()
		s.jsonRPCHandler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{")))
		var got rpc44Reply
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Error == nil ||
			got.Error.Code != -32600 || got.Error.Message != "invalid JSON-RPC request" || got.Result != nil {
			t.Fatalf("JSON-RPC envelope error changed: %s", w.Body.String())
		}
		t.Logf("JSON-RPC malformed envelope: %s", w.Body.String())
	})
	t.Run("grpc-decode-and-intercept-before-policy", func(t *testing.T) {
		got, err := submissionDescriptor75(t, s, func(any) error {
			return status.Error(codes.InvalidArgument, "transport decode refused")
		}, func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
			t.Fatal("interceptor called despite decode error")
			return nil, nil
		})
		if got != nil || status.Code(err) != codes.InvalidArgument || status.Convert(err).Message() != "transport decode refused" {
			t.Fatalf("decoder error masked: %v %v", got, err)
		}
		got, err = submissionDescriptor75(t, s, func(any) error { return nil },
			func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
				return nil, status.Error(codes.Aborted, "interceptor declined")
			})
		if got != nil || status.Code(err) != codes.Aborted || status.Convert(err).Message() != "interceptor declined" {
			t.Fatalf("interceptor error masked: %v %v", got, err)
		}
		t.Log("transport decode InvalidArgument and interceptor Aborted preserved")
	})
	t.Run("grpc-without-interceptor", func(t *testing.T) {
		got, err := submissionDescriptor75(t, s, func(any) error { return nil }, nil)
		if got != nil || status.Code(err) != codes.PermissionDenied || status.Convert(err).Message() != nileReadOnly75 {
			t.Fatalf("unexpected gRPC reply without interceptor: %v %v", got, err)
		}
		if old.submits+old.heads+old.heights+old.others != 0 {
			t.Fatal("policy reached backend without an interceptor")
		}
		t.Log("gRPC without interceptor: PermissionDenied, no result, zero backend calls")
	})
	t.Run("backend-swapped-in-interceptor", func(t *testing.T) {
		submitGRPC75(t, s, codes.PermissionDenied, nileReadOnly75, func() { s.SetBackend(next) })
		if old.submits+next.submits+old.heads+next.heads+old.heights+next.heights+old.others+next.others != 0 {
			t.Fatal("backend switch activated a submission path")
		}
		t.Logf("swapped backend: old submits=%d replacement submits=%d, no lookup", old.submits, next.submits)
	})
	t.Run("corrected-config-queries-work-submissions-still-off", func(t *testing.T) {
		cfg.ChainID = "private-wrong-chain"
		rejectSubmission75(t, s, false)
		cfg.ChainID = config.NileChainID
		want44String(t, rpc44(t, s, "75", "eth_chainId", "[]"), config.NileChainID)
		q := walletTargets59(t, zero)[2]
		nativeBody59(t, query47(t, s, q), 200, codes.OK, zero, "")
		rejectSubmission75(t, s, true)
		t.Logf("restored: head=%d genesis=%d submits=%d", next.heads, next.heights, next.submits)
		if next.heads != 3 || next.heights != 1 || next.others != 0 || old.submits+next.submits != 0 {
			t.Fatal("query recovery did not preserve the write denial")
		}
	})
}
