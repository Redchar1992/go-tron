package api

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"

	"github.com/Redchar1992/go-tron/internal/config"
)

func TestEndpointBindHostLoopback(t *testing.T) {
	cfg := config.Default()
	cfg.HTTP = config.Endpoint{Enable: true, Host: "127.0.0.1", Port: 0}
	cfg.JSONRPC = config.Endpoint{Enable: true, Host: "127.0.0.1", Port: 0}
	cfg.GRPC = config.Endpoint{Enable: true, Host: "127.0.0.1", Port: 0}

	srv := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	for name, addr := range map[string]string{
		"http":    srv.HTTPAddr(),
		"jsonrpc": srv.JSONRPCAddr(),
		"grpc":    srv.GRPCAddr(),
	} {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatalf("%s SplitHostPort(%q): %v", name, addr, err)
		}
		if host != "127.0.0.1" || port == "0" || port == "" {
			t.Fatalf("%s expected 127.0.0.1:<port>, got %q", name, addr)
		}
	}
}
