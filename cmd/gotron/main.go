// Command gotron is the TRON full-node entrypoint.
//
// M0: parses flags, resolves config, and runs the node lifecycle skeleton
// (subsystems are stubs). It blocks until SIGINT/SIGTERM, then shuts down cleanly.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/node"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/version"
)

func main() {
	var (
		showVersion        = flag.Bool("version", false, "print version and exit")
		configPath         = flag.String("c", "", "path to config file (JSON; defaults used if empty)")
		checkNetwork       = flag.Bool("check-network", false, "verify a named network profile from -c offline and exit")
		peerHello          string
		witness            = flag.Bool("witness", false, "run as a Super Representative (block producer)")
		solidity           = flag.Bool("solidity", false, "run as a solidity (confirmed-state) node")
		p2pDisable         = flag.Bool("p2p-disable", false, "disable P2P networking (isolated API/diagnostics)")
		liveSync           = flag.Bool("live-sync", false, "enable real TRON java-tron P2P sync for mainnet or nile (non-producing fullnode only)")
		liteBalanceURL     = flag.String("lite-balance-url", "", "optional balance-history node origin for read-only TRX spot checks of solid blocks")
		nileSync           = flag.Bool("nile-sync", false, "alias for --live-sync (backward compatible with Nile deployments)")
		warnVMMismatch     = flag.Bool("warn-vm-mismatch", false, "log VM result mismatches as warnings during live sync instead of halting")
		nileWarnVMMismatch = flag.Bool("nile-warn-vm-mismatch", false, "alias for --warn-vm-mismatch")
		importSnapshot     = flag.String("import-snapshot", "", "import a cold java-tron LevelDB database/ snapshot into a new Pebble directory and exit")
		importOut          = flag.String("import-out", "", "destination Pebble directory for --import-snapshot (defaults to config storage.dir)")
		pruneSourceTables  = flag.Bool("prune-source-tables", false, "with --import-snapshot, destructively delete each source LevelDB table right after importing it to cut peak disk usage")
		importRetainBlocks = flag.Int64("import-retain-blocks", 256, "with --import-snapshot, number of contiguous blocks below the tip to retain in Pebble")
		replayPath         = flag.String("replay", "", "differential-replay a captured-block fixture and exit (diagnostic)")
		contractPath       = flag.String("contract-replay", "", "replay a contract fixture offline and print a scoped JSON report, including skipped transactions and storage reads")
		describe           = flag.Bool("contract-describe-target", false, "derive a candidate target manifest from --contract-replay without opening state or executing")
		targetSHA          string
		checkpointDir      = flag.String("contract-checkpoint", "", "replay every transaction against a consolidated, immutable java-tron LevelDB database or content-addressed read set at the exact parent (offline)")
		preflight          = flag.Bool("contract-preflight", false, "probe both native checkpoint inputs without executing or exporting (offline)")
		readSetDir         = flag.String("contract-export-readset", "", "write content-addressed portable read sets to a separate output directory; requires --contract-checkpoint")
		postDir            = flag.String("contract-post-checkpoint", "", "compare the observed read/write set to a separate immutable database at the target; requires --contract-checkpoint")
		logLevel           = flag.String("log-level", "info", "log level: debug|info|warn|error")
	)
	flag.Func("peer-hello", "with --check-network, inspect a saved P2P_HELLO (type byte + protobuf)", func(value string) error {
		if value == "" || peerHello != "" {
			return fmt.Errorf("expected one nonempty P2P_HELLO file path")
		}
		peerHello = value
		return nil
	})
	flag.Func("contract-target-sha256", "trusted manifest SHA-256 for both checkpoint inputs", func(value string) error {
		if targetSHA != "" || len(value) != 64 {
			return fmt.Errorf("expected exactly one nonempty SHA-256 pin")
		}
		targetSHA = value
		return nil
	})
	flag.Parse()

	if *checkNetwork || peerHello != "" {
		if err := checkNetworkFlags(flag.CommandLine, *checkNetwork, *configPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if err := checkNetworkFile(*configPath, peerHello, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if *showVersion {
		fmt.Println("gotron", version.String())
		return
	}

	var balanceEndpoint string
	if *liteBalanceURL != "" {
		if !(*liveSync || *nileSync) || *witness || *solidity || *p2pDisable ||
			*importSnapshot != "" || *replayPath != "" || *contractPath != "" {
			fmt.Fprintln(os.Stderr, "--lite-balance-url requires a live non-producing sync node")
			os.Exit(2)
		}
		var err error
		balanceEndpoint, err = balanceHistoryEndpoint(*liteBalanceURL)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}

	if *importSnapshot != "" {
		cfg, err := config.Load(*configPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		targetDir := *importOut
		if targetDir == "" {
			targetDir = cfg.Storage.Dir
		}
		expectedGenesis := checkpoint.MainnetGenesis
		networkName := "mainnet"
		if id, err := cfg.NetworkIdentity(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		} else if id != nil {
			expectedGenesis = id.GenesisID
			networkName = id.Network
		}
		var fallbackGenesis *core.Block
		if cfg.Genesis != nil {
			fallbackGenesis, err = cfg.Genesis.Block()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
		importLog := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
		importLog.Info("importing native java-tron snapshot", "network", networkName, "source", *importSnapshot, "target", targetDir)
		report, err := checkpoint.ImportLevelDBToPebble(checkpoint.ImportOptions{
			SourceDir:         *importSnapshot,
			TargetDir:         targetDir,
			Network:           networkName,
			ExpectedGenesis:   expectedGenesis,
			GenesisBlock:      fallbackGenesis,
			RetainBlocks:      *importRetainBlocks,
			PruneSourceTables: *pruneSourceTables,
			Progress: func(table string, keys int64, done bool) {
				importLog.Info("import progress", "table", table, "keys", keys, "done", done)
			},
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if *describe {
		if *contractPath == "" || *preflight || *checkpointDir != "" || *postDir != "" || *readSetDir != "" ||
			targetSHA != "" || *replayPath != "" || *witness || *solidity {
			fmt.Fprintln(os.Stderr, "--contract-describe-target requires only --contract-replay")
			os.Exit(2)
		}
		raw, err := replay.DescribeCheckpointTarget(*contractPath)
		if err == nil {
			_, err = os.Stdout.Write(raw)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if (*preflight || targetSHA != "") && (*contractPath == "" || *checkpointDir == "" || *postDir == "") {
		fmt.Fprintln(os.Stderr, "preflight or target pin requires --contract-replay, --contract-checkpoint and --contract-post-checkpoint")
		os.Exit(2)
	}
	if (*checkpointDir != "" && *contractPath == "") || ((*postDir != "" || *readSetDir != "") && *checkpointDir == "") {
		fmt.Fprintln(os.Stderr, "--contract-checkpoint requires --contract-replay; --contract-post-checkpoint requires both")
		os.Exit(2)
	}
	if *contractPath != "" {
		if *replayPath != "" || *witness || *solidity {
			fmt.Fprintln(os.Stderr, "--contract-replay cannot be combined with --replay, --witness or --solidity")
			os.Exit(2)
		}
		if *checkpointDir != "" {
			if *preflight {
				printCheckpoint(node.CheckpointPreflightWithTarget(*contractPath, *checkpointDir, *postDir, *readSetDir, targetSHA))
			} else {
				printCheckpoint(node.CheckpointReplayWithTarget(*contractPath, *checkpointDir, *postDir, *readSetDir, targetSHA))
			}
			return // Receipt agreement, not a proof of the global state or DPoS.
		}
		report, err := node.SignoffContractBlockFile(*contractPath)
		if report != nil {
			if outErr := json.NewEncoder(os.Stdout).Encode(report); outErr != nil {
				fmt.Fprintln(os.Stderr, outErr)
				os.Exit(1)
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if report.Checked == 0 || report.Matched != report.Checked || len(report.Divergences) > 0 {
			os.Exit(1)
		}
		return // A success is for the explicitly scoped dimensions only.
	}

	log := newLogger(*logLevel)
	log.Info("gotron starting", "version", version.String())

	// Diagnostic mode: replay a fixture through the block pipeline and exit. Does not
	// start networking or the API — it verifies block id + txTrieRoot against the chain.
	if *replayPath != "" {
		n, err := node.ReplayFile(*replayPath, log)
		if err != nil {
			log.Error("replay failed", "err", err)
			os.Exit(1)
		}
		log.Info("replay finished", "blocks", n)
		return
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Error("config load failed", "err", err)
		os.Exit(1)
	}

	mode := node.ModeFullNode
	switch {
	case *witness && *solidity:
		log.Error("flags --witness and --solidity are mutually exclusive")
		os.Exit(2)
	case *witness:
		mode = node.ModeWitness
	case *solidity:
		mode = node.ModeSolidity
	}

	n := node.New(cfg, node.Options{
		Mode:               mode,
		P2PDisabled:        *p2pDisable,
		AllowLiveSync:      *liveSync || *nileSync,
		AllowNileSync:      *nileSync,
		NileWarnVMMismatch: *warnVMMismatch || *nileWarnVMMismatch,
	}, log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := n.Start(ctx); err != nil {
		log.Error("node start failed", "err", err)
		os.Exit(1)
	}

	if balanceEndpoint != "" {
		monitorSolidBalances(ctx, log, n.Manager(), balanceEndpoint)
	} else {
		<-ctx.Done()
	}
	log.Info("shutdown signal received")
	if err := n.Stop(); err != nil {
		log.Error("node stop failed", "err", err)
		os.Exit(1)
	}
}

func printCheckpoint[T any](report *T, err error) {
	if report != nil {
		if e := json.NewEncoder(os.Stdout).Encode(report); e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		lvl = slog.LevelInfo
	}
	h := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})
	return slog.New(h)
}
