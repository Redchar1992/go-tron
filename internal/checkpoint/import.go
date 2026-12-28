package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/util"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

const (
	defaultImportRetainBlocks  = 256
	defaultImportBatchSize     = 16384
	defaultImportProgressEvery = 250_000
)

// ImportOptions configures a cold, streaming import from an immutable native
// java-tron LevelDB directory into a new go-tron Pebble database directory.
type ImportOptions struct {
	SourceDir       string
	TargetDir       string
	Network         string
	ExpectedGenesis string
	// GenesisBlock supplies the canonical block-0 capsule if the source Lite
	// snapshot pruned block 0's body from the block store. When supplied, its
	// computed ID is still strictly checked against ExpectedGenesis.
	GenesisBlock *core.Block
	RetainBlocks int64
	BatchSize    int
	// PruneSourceTables destructively deletes each source LevelDB table
	// directory immediately after its keys are imported and its handles are
	// closed, reducing peak disk usage from ~2x to ~1.2x for multi-GB imports.
	PruneSourceTables bool
	// Progress is an optional callback invoked periodically per table and on
	// table completion (done=true) so operators can monitor multi-GB imports.
	Progress func(table string, keys int64, done bool)
}

// ImportedLevelDBTables returns the exact java-tron LevelDB store directories
// consumed by ImportLevelDBToPebble (excluding consolidation metadata such as
// tmp and checkpoint, which are inspected read-only before import).
func ImportedLevelDBTables() []string {
	return []string{
		"properties",
		"account",
		"account-asset",
		"witness",
		"contract",
		"abi",
		"code",
		"contract-state",
		"storage-row",
		"asset-issue",
		"asset-issue-v2",
		"proposal",
		"exchange-v2",
		"market_order",
		"market_account",
		"market_pair_to_price",
		"market_pair_price_to_order",
		"DelegatedResource",
		"DelegatedResourceAccountIndex",
		"votes",
		"recent-block",
		"recent-transaction",
		"witness_schedule",
		"reward-vi",
		"delegation",
		"trans",
		"block",
		"block-index",
	}
}

// ExcludableLevelDBTables returns known java-tron LevelDB directories that
// ImportLevelDBToPebble never reads and that streaming archive extractors may
// safely skip via tar --exclude to save disk space.
func ExcludableLevelDBTables() []string {
	return []string{
		"pbft-sign-data",
		"section-bloom",
		"tree-block-index",
		"trans-cache",
		"transactionRetStore",
		"transactionHistoryStore",
		"account-index",
		"accountid-index",
		"account-trace",
		"account-asset-issue",
		"accountTrie",
		"balance-trace",
		"block_KDB",
		"common",
		"common-database",
		"exchange",
		"IncrementalMerkleTree",
		"IncrementalMerkleVoucher",
		"nullifier",
		"zkProof",
		"peers",
	}
}

func isExcludableLevelDBTable(name string) bool {
	for _, ex := range ExcludableLevelDBTables() {
		if ex == name {
			return true
		}
	}
	return false
}

func pruneSourceTable(sourceDir, store string) error {
	if sourceDir == "" || store == "" || store == "." || store == ".." ||
		strings.ContainsAny(store, `/\`) || filepath.Base(store) != store {
		return fmt.Errorf("invalid source table name %q", store)
	}
	target := filepath.Join(sourceDir, store)
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return os.RemoveAll(target)
}

// ImportReport records the verifiable summary persisted alongside an imported
// Pebble snapshot.
type ImportReport struct {
	Network        string           `json:"network"`
	GenesisID      string           `json:"genesisID"`
	Tip            NativeTip        `json:"tip"`
	TargetDir      string           `json:"targetDir"`
	ImportedTables map[string]int64 `json:"importedTables"`
	RetainedBlocks int64            `json:"retainedBlocks"`
	HasTxIndex     bool             `json:"hasTxIndex"`
	ManifestSHA256 string           `json:"manifestSHA256"`
}

type importBatcher struct {
	kv    *db.PebbleKV
	batch []db.Mutation
	limit int
}

func (b *importBatcher) put(key, value []byte) error {
	b.batch = append(b.batch, db.Mutation{
		Key:   bytes.Clone(key),
		Value: bytes.Clone(value),
	})
	if len(b.batch) >= b.limit {
		return b.flush()
	}
	return nil
}

func (b *importBatcher) flush() error {
	if len(b.batch) == 0 {
		return nil
	}
	if err := b.kv.ApplyNoSync(b.batch); err != nil {
		return err
	}
	b.batch = b.batch[:0]
	return nil
}

// ImportLevelDBToPebble validates a cold, consolidated java-tron LevelDB
// snapshot (verifying network genesis, persisted tip S, and v1 flush status),
// streams its state tables into a staging Pebble directory, and atomically
// renames staging to opts.TargetDir only after every table succeeds.
func ImportLevelDBToPebble(opts ImportOptions) (*ImportReport, error) {
	if opts.SourceDir == "" || opts.TargetDir == "" {
		return nil, errors.New("checkpoint import: source and target directories are required")
	}
	if opts.ExpectedGenesis == "" {
		return nil, errors.New("checkpoint import: expected genesis ID is required")
	}
	if opts.RetainBlocks <= 0 {
		opts.RetainBlocks = defaultImportRetainBlocks
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = defaultImportBatchSize
	}
	if _, err := os.Stat(opts.TargetDir); err == nil {
		return nil, fmt.Errorf("checkpoint import: target directory %q already exists", opts.TargetDir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	tip, err := inspectLevelDBForImport(opts.SourceDir, opts.ExpectedGenesis)
	if err != nil {
		return nil, fmt.Errorf("checkpoint import: verify source tip: %w", err)
	}

	root, err := os.OpenRoot(opts.SourceDir)
	if err != nil {
		return nil, err
	}
	src := &tables{root: root, db: make(map[string]table)}
	defer src.close()

	staging := filepath.Clean(opts.TargetDir) + ".importing"
	if _, err := os.Stat(staging); err == nil {
		return nil, fmt.Errorf("checkpoint import: staging directory %q already exists", staging)
	}
	if err := os.MkdirAll(filepath.Dir(staging), 0o755); err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(staging)
		}
	}()

	kv, err := db.OpenPebbleBulk(staging)
	if err != nil {
		return nil, fmt.Errorf("checkpoint import: open staging pebble: %w", err)
	}
	writer := &importBatcher{kv: kv, limit: opts.BatchSize}
	counts := make(map[string]int64)
	pruneTable := func(names ...string) error {
		if !opts.PruneSourceTables {
			return nil
		}
		if err := writer.flush(); err != nil {
			return err
		}
		for _, name := range names {
			if err := pruneSourceTable(opts.SourceDir, name); err != nil {
				return fmt.Errorf("checkpoint import: prune source table %q: %w", name, err)
			}
		}
		return nil
	}

	// 1. Dynamic properties (required).
	assetOptimized, nProps, err := importProperties(src, writer, opts.Progress)
	src.closeTable("properties")
	if err != nil {
		_ = kv.Close()
		return nil, err
	}
	if err := pruneTable("properties"); err != nil {
		_ = kv.Close()
		return nil, err
	}
	counts["properties"] = nProps

	// 2. Accounts (merging account-asset when ALLOW_ASSET_OPTIMIZATION == 1).
	nAcc, err := importAccounts(src, writer, assetOptimized, opts.Progress)
	src.closeTable("account")
	src.closeTable("account-asset")
	if err != nil {
		_ = kv.Close()
		return nil, err
	}
	if err := pruneTable("account", "account-asset"); err != nil {
		_ = kv.Close()
		return nil, err
	}
	counts["account"] = nAcc

	// 3. Direct 1:1 tables.
	for _, spec := range []struct {
		store    string
		prefix   string
		required bool
	}{
		{"witness", "w/", false},
		{"contract", "m/", false},
		{"abi", "abi/", false},
		{"code", "c/", false},
		{"contract-state", "ce/", false},
		{"storage-row", "sr/", false},
		{"asset-issue", "ai/", false},
		{"asset-issue-v2", "ai2/", false},
		{"proposal", "pr/", false},
		{"exchange-v2", "ex2/", false},
		{"market_order", "mo/", false},
		{"market_account", "ma/", false},
		{"market_pair_to_price", "mp/", false},
		{"market_pair_price_to_order", "mpo/", false},
		{"DelegatedResource", "dr/", false},
		{"DelegatedResourceAccountIndex", "di/", false},
		{"votes", "vo/", false},
		{"recent-block", "rb/", false},
		{"recent-transaction", "rti/", false},
	} {
		n, err := importDirectTable(src, writer, spec.store, spec.prefix, spec.required, opts.Progress)
		src.closeTable(spec.store)
		if err != nil {
			_ = kv.Close()
			return nil, err
		}
		if err := pruneTable(spec.store); err != nil {
			_ = kv.Close()
			return nil, err
		}
		if n > 0 {
			counts[spec.store] = n
		}
	}

	// 4. Witness schedule (active_witnesses -> schedule/active).
	if n, err := importWitnessSchedule(src, writer); err != nil {
		src.closeTable("witness_schedule")
		_ = kv.Close()
		return nil, err
	} else {
		src.closeTable("witness_schedule")
		if err := pruneTable("witness_schedule"); err != nil {
			_ = kv.Close()
			return nil, err
		}
		if n > 0 {
			counts["witness_schedule"] = n
		}
	}

	// 5. Delegation reward stores (reward-vi first, then delegation so newer
	// delegation entries supersede migrated historical Vi rows).
	if n, err := importDelegationStore(src, writer, "reward-vi", opts.Progress); err != nil {
		src.closeTable("reward-vi")
		_ = kv.Close()
		return nil, err
	} else {
		src.closeTable("reward-vi")
		if err := pruneTable("reward-vi"); err != nil {
			_ = kv.Close()
			return nil, err
		}
		if n > 0 {
			counts["reward-vi"] = n
		}
	}
	if n, err := importDelegationStore(src, writer, "delegation", opts.Progress); err != nil {
		src.closeTable("delegation")
		_ = kv.Close()
		return nil, err
	} else {
		src.closeTable("delegation")
		if err := pruneTable("delegation"); err != nil {
			_ = kv.Close()
			return nil, err
		}
		if n > 0 {
			counts["delegation"] = n
		}
	}

	// 6. Transaction inclusion index (trans 8-byte height rows -> txi/<32B>).
	nTx, hasTxIndex, err := importTransactionIndex(src, writer, opts.Progress)
	src.closeTable("trans")
	if err != nil {
		_ = kv.Close()
		return nil, err
	}
	if err := pruneTable("trans"); err != nil {
		_ = kv.Close()
		return nil, err
	}
	if nTx > 0 {
		counts["trans"] = nTx
	}

	// 7. Chain bootstrap metadata (root, head, retained recent blocks, import anchor).
	retained, err := importChainMetadata(src, writer, opts, tip, hasTxIndex)
	src.closeTable("block")
	src.closeTable("block-index")
	if err != nil {
		_ = kv.Close()
		return nil, err
	}
	if err := pruneTable("block", "block-index"); err != nil {
		_ = kv.Close()
		return nil, err
	}

	report := &ImportReport{
		Network:        opts.Network,
		GenesisID:      opts.ExpectedGenesis,
		Tip:            tip,
		TargetDir:      opts.TargetDir,
		ImportedTables: counts,
		RetainedBlocks: retained,
		HasTxIndex:     hasTxIndex,
	}
	manifestBytes, err := json.Marshal(report)
	if err != nil {
		_ = kv.Close()
		return nil, err
	}
	sum := sha256.Sum256(manifestBytes)
	report.ManifestSHA256 = hex.EncodeToString(sum[:])
	sealedManifest, err := json.Marshal(report)
	if err != nil {
		_ = kv.Close()
		return nil, err
	}
	if err := writer.put([]byte("meta/chain/import-manifest"), sealedManifest); err != nil {
		_ = kv.Close()
		return nil, err
	}
	if err := writer.flush(); err != nil {
		_ = kv.Close()
		return nil, err
	}
	if err := kv.Flush(); err != nil {
		_ = kv.Close()
		return nil, fmt.Errorf("checkpoint import: flush staging pebble: %w", err)
	}
	if err := kv.Close(); err != nil {
		return nil, fmt.Errorf("checkpoint import: close staging pebble: %w", err)
	}
	if err := os.Rename(staging, opts.TargetDir); err != nil {
		return nil, fmt.Errorf("checkpoint import: publish target directory: %w", err)
	}
	committed = true
	return report, nil
}

func openOptionalTable(src *tables, name string) (*leveldb.DB, bool, error) {
	if _, err := src.root.Stat(name); errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	h, err := src.open(name)
	if err != nil {
		return nil, false, err
	}
	return h, true, nil
}

func reportImportProgress(fn func(string, int64, bool), table string, count int64, done bool) {
	if fn == nil {
		return
	}
	if done || (count > 0 && count%defaultImportProgressEvery == 0) {
		fn(table, count, done)
	}
}

func importProperties(src *tables, w *importBatcher, progress func(string, int64, bool)) (assetOptimized bool, count int64, err error) {
	props, err := src.open("properties")
	if err != nil {
		return false, 0, fmt.Errorf("checkpoint import: open properties: %w", err)
	}
	it := props.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		name := string(it.Key())
		val := bytes.Clone(it.Value())
		goName := name
		switch name {
		case "latest_block_header_timestamp":
			goName = "LATEST_BLOCK_HEADER_TIMESTAMP"
		case " ALLOW_SAME_TOKEN_NAME":
			goName = "ALLOW_SAME_TOKEN_NAME"
		case "ALLOW_ASSET_OPTIMIZATION":
			if len(val) == 8 && binary.BigEndian.Uint64(val) == 1 {
				assetOptimized = true
			}
		case "state_flag", "BLOCK_FILLED_SLOTS_INDEX", "TOTAL_SIGN_NUM",
			"WITNESS_ALLOWANCE_FROZEN_TIME", "VERSION_NUMBER",
			"MAX_FROZEN_TIME", "MIN_FROZEN_TIME",
			"MAX_FROZEN_SUPPLY_NUMBER", "MAX_FROZEN_SUPPLY_TIME", "MIN_FROZEN_SUPPLY_TIME":
			if len(val) == 4 {
				val = be(int64(int32(binary.BigEndian.Uint32(val))))
			}
		}
		if err := w.put(append([]byte("p/"), []byte(goName)...), val); err != nil {
			return false, count, err
		}
		count++
		reportImportProgress(progress, "properties", count, false)
	}
	if err := it.Error(); err != nil {
		return false, count, err
	}
	if err := w.put([]byte("p/gotron:resource-genesis-time-ms"), be(0)); err != nil {
		return false, count, err
	}
	reportImportProgress(progress, "properties", count, true)
	return assetOptimized, count, nil
}

func importAccounts(src *tables, w *importBatcher, assetOptimized bool, progress func(string, int64, bool)) (int64, error) {
	accounts, ok, err := openOptionalTable(src, "account")
	if err != nil || !ok {
		return 0, err
	}
	var assets *leveldb.DB
	if assetOptimized {
		assets, _, err = openOptionalTable(src, "account-asset")
		if err != nil {
			return 0, err
		}
	}
	var count int64
	it := accounts.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		addr := bytes.Clone(it.Key())
		raw := bytes.Clone(it.Value())
		if assets != nil {
			var acc core.Account
			if err := proto.Unmarshal(raw, &acc); err != nil {
				return count, fmt.Errorf("checkpoint import: decode account %x: %w", addr, err)
			}
			if acc.AssetOptimized {
				ait := assets.NewIterator(util.BytesPrefix(addr), nil)
				for ait.Next() {
					ak, av := ait.Key(), ait.Value()
					if len(ak) <= len(addr) || len(av) != 8 {
						continue
					}
					if acc.AssetV2 == nil {
						acc.AssetV2 = make(map[string]int64)
					}
					id := string(ak[len(addr):])
					if _, exists := acc.AssetV2[id]; !exists {
						acc.AssetV2[id] = int64(binary.BigEndian.Uint64(av))
					}
				}
				aerr := ait.Error()
				ait.Release()
				if aerr != nil {
					return count, aerr
				}
				// Drop zero-balance TRC10 entries (e.g. inline spends merged
				// verbatim from tmp by DbLite.recover) so Pebble matches
				// AccountAssetStore's deletion semantics.
				for id, bal := range acc.AssetV2 {
					if bal == 0 {
						delete(acc.AssetV2, id)
					}
				}
				// Every split account-asset balance has now been merged inline
				// into acc.AssetV2; clear AssetOptimized so the logical account
				// capsule is self-contained inside Pebble.
				acc.AssetOptimized = false
				raw, err = (proto.MarshalOptions{Deterministic: true}).Marshal(&acc)
				if err != nil {
					return count, err
				}
			}
		}
		if err := w.put(append([]byte("a/"), addr...), raw); err != nil {
			return count, err
		}
		count++
		reportImportProgress(progress, "account", count, false)
	}
	if err := it.Error(); err != nil {
		return count, err
	}
	reportImportProgress(progress, "account", count, true)
	return count, nil
}

func importDirectTable(src *tables, w *importBatcher, store, prefix string, required bool, progress func(string, int64, bool)) (int64, error) {
	h, ok, err := openOptionalTable(src, store)
	if err != nil {
		return 0, err
	}
	if !ok {
		if required {
			return 0, fmt.Errorf("checkpoint import: missing required store %q", store)
		}
		return 0, nil
	}
	var count int64
	p := []byte(prefix)
	it := h.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		k := make([]byte, 0, len(p)+len(it.Key()))
		k = append(k, p...)
		k = append(k, it.Key()...)
		if err := w.put(k, it.Value()); err != nil {
			return count, err
		}
		count++
		reportImportProgress(progress, store, count, false)
	}
	if err := it.Error(); err != nil {
		return count, err
	}
	reportImportProgress(progress, store, count, true)
	return count, nil
}

func importWitnessSchedule(src *tables, w *importBatcher) (int64, error) {
	h, ok, err := openOptionalTable(src, "witness_schedule")
	if err != nil || !ok {
		return 0, err
	}
	v, err := h.Get([]byte("active_witnesses"), nil)
	if errors.Is(err, leveldb.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err := w.put([]byte("schedule/active"), v); err != nil {
		return 0, err
	}
	return 1, nil
}

func importDelegationStore(src *tables, w *importBatcher, storeName string, progress func(string, int64, bool)) (int64, error) {
	h, ok, err := openOptionalTable(src, storeName)
	if err != nil || !ok {
		return 0, err
	}
	suffixTag := map[string]string{
		"reward":       "r",
		"vote":         "o",
		"brokerage":    "bk",
		"account-vote": "a",
		"vi":           "v",
	}
	var count int64
	it := h.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		k, v := it.Key(), bytes.Clone(it.Value())
		if len(k) == 21 && k[0] == 0x41 {
			if err := w.put(append([]byte("dg/bc/"), k...), v); err != nil {
				return count, err
			}
			count++
			reportImportProgress(progress, storeName, count, false)
			continue
		}
		ks := string(k)
		if rest, ok := strings.CutPrefix(ks, "end-"); ok {
			addr, err := hex.DecodeString(rest)
			if err == nil && len(addr) == 21 {
				if err := w.put(append([]byte("dg/ec/"), addr...), v); err != nil {
					return count, err
				}
				count++
				reportImportProgress(progress, storeName, count, false)
			}
			continue
		}
		// Format: <cycle>-<42-hex-addr>-<suffix> (cycle may be -1 for current brokerage).
		dashStart := 0
		if strings.HasPrefix(ks, "-") {
			dashStart = 1
		}
		relDash := strings.IndexByte(ks[dashStart:], '-')
		if relDash <= 0 {
			continue
		}
		firstDash := dashStart + relDash
		cycle, err := strconv.ParseInt(ks[:firstDash], 10, 64)
		if err != nil {
			continue
		}
		rem := ks[firstDash+1:]
		secondDash := strings.IndexByte(rem, '-')
		if secondDash != 42 {
			continue
		}
		addr, err := hex.DecodeString(rem[:42])
		if err != nil || len(addr) != 21 {
			continue
		}
		suffix := rem[43:]
		tag, ok := suffixTag[suffix]
		if !ok {
			continue
		}
		switch tag {
		case "bk":
			if len(v) == 4 {
				v = be(int64(int32(binary.BigEndian.Uint32(v))))
			}
		case "a":
			// java-tron stores a full Account protobuf snapshot under
			// <cycle>-<addr>-account-vote; convert to go-tron's compact
			// AccountVote layout expected by DelegationStore.GetAccountVote.
			var acc core.Account
			if err := proto.Unmarshal(v, &acc); err != nil {
				continue
			}
			av := &state.AccountVote{
				Addresses: make([][]byte, 0, len(acc.Votes)),
				Counts:    make([]int64, 0, len(acc.Votes)),
			}
			for _, vote := range acc.Votes {
				if len(vote.VoteAddress) != 21 {
					continue
				}
				av.Addresses = append(av.Addresses, vote.VoteAddress)
				av.Counts = append(av.Counts, vote.VoteCount)
			}
			v = state.EncodeAccountVote(av)
		}
		outKey := make([]byte, 0, len("dg/")+len(tag)+1+8+21)
		outKey = append(outKey, "dg/"...)
		outKey = append(outKey, tag...)
		outKey = append(outKey, '/')
		outKey = append(outKey, be(cycle)...)
		outKey = append(outKey, addr...)
		if err := w.put(outKey, v); err != nil {
			return count, err
		}
		count++
		reportImportProgress(progress, storeName, count, false)
	}
	if err := it.Error(); err != nil {
		return count, err
	}
	reportImportProgress(progress, storeName, count, true)
	return count, nil
}

func importTransactionIndex(src *tables, w *importBatcher, progress func(string, int64, bool)) (int64, bool, error) {
	h, ok, err := openOptionalTable(src, "trans")
	if err != nil || !ok {
		return 0, false, err
	}
	var count int64
	it := h.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		k, v := it.Key(), it.Value()
		if len(k) != 32 || len(v) != 8 {
			continue
		}
		outKey := make([]byte, 0, 4+32)
		outKey = append(outKey, "txi/"...)
		outKey = append(outKey, k...)
		if err := w.put(outKey, v); err != nil {
			return count, false, err
		}
		count++
		reportImportProgress(progress, "trans", count, false)
	}
	if err := it.Error(); err != nil {
		return count, false, err
	}
	reportImportProgress(progress, "trans", count, true)
	return count, true, nil
}

func importChainMetadata(src *tables, w *importBatcher, opts ImportOptions, tip NativeTip, hasTxIndex bool) (int64, error) {
	blkStore, err := src.open("block")
	if err != nil {
		return 0, fmt.Errorf("checkpoint import: open block store: %w", err)
	}
	idxStore, err := src.open("block-index")
	if err != nil {
		return 0, fmt.Errorf("checkpoint import: open block-index: %w", err)
	}

	genesisID, err := hex.DecodeString(opts.ExpectedGenesis)
	if err != nil || len(genesisID) != 32 {
		return 0, fmt.Errorf("checkpoint import: invalid expected genesis ID %q", opts.ExpectedGenesis)
	}
	var genesisBytes []byte
	rawGen, err := blkStore.Get(genesisID, nil)
	switch {
	case err == nil:
		var gb core.Block
		if err := proto.Unmarshal(rawGen, &gb); err != nil {
			return 0, fmt.Errorf("checkpoint import: decode native genesis block: %w", err)
		}
		gotID, err := block.ID(&gb)
		if err != nil || !bytes.Equal(gotID, genesisID) {
			return 0, errors.New("checkpoint import: native genesis block ID mismatch")
		}
		genesisBytes = rawGen
	case errors.Is(err, leveldb.ErrNotFound) && opts.GenesisBlock != nil:
		gotID, idErr := block.ID(opts.GenesisBlock)
		if idErr != nil || !bytes.Equal(gotID, genesisID) {
			return 0, errors.New("checkpoint import: fallback genesis block does not match expected genesis ID")
		}
		genesisBytes, err = (proto.MarshalOptions{Deterministic: true}).Marshal(opts.GenesisBlock)
		if err != nil {
			return 0, err
		}
	default:
		return 0, fmt.Errorf("checkpoint import: genesis block body unavailable in source and no fallback provided: %w", err)
	}

	tipID, err := hex.DecodeString(tip.ID)
	if err != nil || len(tipID) != 32 {
		return 0, errors.New("checkpoint import: invalid tip block ID")
	}
	tipBytes, err := blkStore.Get(tipID, nil)
	if err != nil {
		return 0, fmt.Errorf("checkpoint import: read tip block %s: %w", tip.ID, err)
	}

	if err := w.put([]byte("meta/chain/root"), genesisBytes); err != nil {
		return 0, err
	}
	if err := w.put(append([]byte("meta/chain/blocks/"), genesisID...), genesisBytes); err != nil {
		return 0, err
	}
	if err := w.put([]byte("meta/chain/head"), tipBytes); err != nil {
		return 0, err
	}
	if err := w.put(append([]byte("meta/chain/blocks/"), tipID...), tipBytes); err != nil {
		return 0, err
	}
	if tip.Number > 0 {
		if err := w.put([]byte("meta/chain/import-anchor"), tipID); err != nil {
			return 0, err
		}
	}
	if hasTxIndex && tip.Number > 0 {
		if err := w.put([]byte("local/tx-index-tip/v1"), tipID); err != nil {
			return 0, err
		}
	}

	// Copy up to RetainBlocks contiguous ancestors below tip.Number if present.
	retained := int64(1)
	floor := tip.Number - opts.RetainBlocks + 1
	if floor < 1 {
		floor = 1
	}
	for h := tip.Number - 1; h >= floor; h-- {
		id, err := idxStore.Get(be(h), nil)
		if err != nil || len(id) != 32 {
			break
		}
		raw, err := blkStore.Get(id, nil)
		if err != nil {
			break
		}
		if err := w.put(append([]byte("meta/chain/blocks/"), id...), raw); err != nil {
			return retained, err
		}
		retained++
	}
	return retained, nil
}
