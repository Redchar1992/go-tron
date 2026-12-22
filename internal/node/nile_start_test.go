package node

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/config"
)

func TestNileProfileStopsBeforeStorage(t *testing.T) {
	for _, mode := range []Mode{ModeFullNode, ModeSolidity, ModeWitness} {
		t.Run(string(mode), func(t *testing.T) {
			cfg, err := config.Load("../../configs/nile.example.json")
			if err != nil {
				t.Fatal(err)
			}
			cfg.Storage.Dir = filepath.Join(t.TempDir(), "must-not-exist")
			n := New(cfg, Options{Mode: mode, P2PDisabled: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			err = n.Start(context.Background())
			if err == nil {
				_ = n.Stop()
				t.Fatal("identity-only Nile profile started a node")
			}
			if !strings.Contains(err.Error(), "preflight") {
				t.Fatalf("wrong startup failure: %v", err)
			}
			if _, err := os.Stat(cfg.Storage.Dir); !os.IsNotExist(err) {
				t.Fatalf("storage path should be untouched: %v", err)
			}
		})
	}
}
