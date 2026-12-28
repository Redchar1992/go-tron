package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Redchar1992/go-tron/internal/site"
)

func main() {
	var (
		addr       = flag.String("addr", "127.0.0.1:18180", "listen address for go-tron official website")
		httpURL    = flag.String("http", "http://127.0.0.1:8090", "go-tron TRON HTTP API base URL")
		rpcURL     = flag.String("rpc", "http://127.0.0.1:8545", "go-tron EVM JSON-RPC URL")
		grpcAddr   = flag.String("grpc", "127.0.0.1:50051", "go-tron gRPC endpoint host:port")
		remoteNile = flag.String("remote-nile", "https://nile.trongrid.io", "reference Nile HTTP endpoint for lag measurement (empty to disable)")
		procName   = flag.String("proc-name", "gotron", "local process name to sample live RSS/CPU telemetry")
		portalURL  = flag.String("portal-url", site.DefaultPortalURL, "ecosystem portal link")
		dexURL     = flag.String("dex-url", site.DefaultDEXURL, "TRON Perp DEX link")
		lendURL    = flag.String("lend-url", site.DefaultLendURL, "Lend-Solvent link")
		energyURL  = flag.String("energy-url", site.DefaultEnergyURL, "TRON Energy link")
	)
	flag.Parse()

	srv := site.NewServer(site.Config{
		HTTPURL:    *httpURL,
		RPCURL:     *rpcURL,
		GRPCAddr:   *grpcAddr,
		RemoteNile: *remoteNile,
		ProcName:   *procName,
		PortalURL:  *portalURL,
		DEXURL:     *dexURL,
		LendURL:    *lendURL,
		EnergyURL:  *energyURL,
	})

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("go-tron official site listening on http://%s (http=%s rpc=%s grpc=%s)", *addr, *httpURL, *rpcURL, *grpcAddr)
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server failed: %v", err)
	}
}
