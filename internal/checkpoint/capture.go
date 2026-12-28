package checkpoint

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/util"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// NativeTip is a capture observation, not a replay input or a state proof.
type NativeTip struct {
	Anchor
	ParentID    string `json:"parentID"`
	FlushedRows int    `json:"verifiedV1Rows"`
}

// InspectLevelDB reads the *persisted* tip of an offline mainnet database.
// Unlike Open, it can inspect the last v1 redo batch, but only if every effect
// is already present. It never repairs a database or returns a usable Snapshot.
func InspectLevelDB(path string) (tip NativeTip, err error) {
	return InspectLevelDBForGenesis(path, MainnetGenesis)
}

// InspectLevelDBForGenesis reads and validates the persisted tip of an offline
// java-tron LevelDB database pinned to expectedGenesis (64 lowercase hex chars).
func InspectLevelDBForGenesis(path, expectedGenesis string) (tip NativeTip, err error) {
	return inspectLevelDBForGenesis(path, expectedGenesis, false)
}

// inspectLevelDBForImport validates an offline snapshot before importing into
// Pebble. It strictly verifies every store consumed by ImportLevelDBToPebble
// while allowing explicitly excluded non-imported stores (such as section-bloom
// or IncrementalMerkleTree omitted by streaming tar extraction) to be absent.
func inspectLevelDBForImport(path, expectedGenesis string) (tip NativeTip, err error) {
	return inspectLevelDBForGenesis(path, expectedGenesis, true)
}

func inspectLevelDBForGenesis(path, expectedGenesis string, allowMissingExcludable bool) (tip NativeTip, err error) {
	gBytes, err := hex.DecodeString(expectedGenesis)
	if err != nil || len(gBytes) != 32 || hex.EncodeToString(gBytes) != expectedGenesis {
		return tip, fmt.Errorf("invalid expected genesis ID %q", expectedGenesis)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return tip, err
	}
	s := &Snapshot{t: tables{root: root, db: make(map[string]table)}, expectedGenesis: expectedGenesis}
	defer func() { err = errors.Join(err, s.Close()) }()
	if err = s.t.rejectV2(); err != nil {
		return tip, err
	}
	props, err := s.t.open("properties")
	if err != nil {
		return tip, err
	}
	var a Anchor
	for key, dst := range map[string]*int64{"number": &a.Number, "timestamp": &a.Timestamp} {
		v, e := props.Get([]byte("latest_block_header_"+key), nil)
		if e != nil || len(v) != 8 {
			return tip, fmt.Errorf("invalid native tip %s: length %d (%v)", key, len(v), e)
		}
		*dst = int64(binary.BigEndian.Uint64(v))
	}
	id, err := props.Get([]byte("latest_block_header_hash"), nil)
	if err != nil {
		return tip, fmt.Errorf("read native tip hash: %w", err)
	}
	a.ID = hex.EncodeToString(id)
	if err = a.Validate(); err != nil {
		return tip, err
	}
	s.anchor, s.data = a, newReadSet(a)
	if err = s.checkAnchor(); err != nil {
		return tip, err
	}
	parent, _ := hex.DecodeString(s.tipParentID)
	if a.Number > 0 && (len(parent) != 32 || block.NumberFromID(parent) != a.Number-1) {
		return tip, errors.New("invalid parent reference in native tip")
	}
	n, err := s.t.verifyFlushWithOptions(props, a.Number, allowMissingExcludable)
	if err != nil {
		return tip, err
	}
	return NativeTip{Anchor: a, ParentID: s.tipParentID, FlushedRows: n}, nil
}

var storeName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// java-tron LiteFullNodeTool removes historical receipt/tx-history databases
// when splitting a snapshot at split_block_num, while keeping the last flushed
// v1 redo batch in tmp. Only these explicitly pruned history stores may be
// absent, and only when info.properties pins split_block_num == tipNumber.
func isLitePrunedHistoryStore(name string) bool {
	return name == "transactionRetStore" || name == "transactionHistoryStore"
}

const liteRecentBlocks int64 = 65536

func isLiteSplitSnapshot(root *os.Root, tipNumber int64) bool {
	raw, err := root.ReadFile("info.properties")
	if err != nil {
		return false
	}
	// Legacy LiteFullNodeTool records split_block_num == tipNumber; modern
	// java-tron DbLite.generateSnapshot writes the minimum retained block
	// getSecondBlock(snapshotDir) == tipNumber - RECENT_BLKS + 1.
	wantTip := strconv.FormatInt(tipNumber, 10)
	wantMin := ""
	if tipNumber >= liteRecentBlocks {
		wantMin = strconv.FormatInt(tipNumber-liteRecentBlocks+1, 10)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "split_block_num" {
			val := strings.TrimSpace(v)
			if val == wantTip || (wantMin != "" && val == wantMin) {
				return true
			}
		}
	}
	return false
}

// java-tron SnapshotManager.flush writes tmp BEFORE refreshOne merges the
// snapshots into each store. A clean stop can leave that last batch in tmp.
// Check it against the physical stores, not against an overlay of tmp itself.
func (s *tables) verifyFlush(props *leveldb.DB, tipNumber int64) (int, error) {
	return s.verifyFlushWithOptions(props, tipNumber, false)
}

func (s *tables) verifyFlushWithOptions(props *leveldb.DB, tipNumber int64, allowMissingExcludable bool) (int, error) {
	if _, err := s.root.Stat("tmp"); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	liteSplit := isLiteSplitSnapshot(s.root, tipNumber)
	tmp, err := s.open("tmp")
	if err != nil {
		return 0, err
	}
	it := tmp.NewIterator(nil, nil)
	defer it.Release()
	count := 0
	for it.Next() {
		k, v := it.Key(), it.Value()
		if len(k) < 5 || len(v) == 0 {
			return 0, errors.New("truncated v1 checkpoint row")
		}
		n := int(binary.BigEndian.Uint32(k))
		if n < 1 || n > len(k)-4 || n > 255 {
			return 0, errors.New("invalid v1 checkpoint store length")
		}
		name, key := string(k[4:4+n]), k[4+n:]
		if !storeName.MatchString(name) || name == "tmp" || name == "checkpoint" || name == "trans-cache" {
			return 0, fmt.Errorf("unsupported v1 checkpoint store %q", name)
		}
		// Value.Operator: CREATE, MODIFY, DELETE, PUT. Empty PUT != DELETE.
		del := v[0] == 2
		if v[0] > 3 || (del && len(v) != 1) {
			return 0, errors.New("malformed v1 checkpoint operation")
		}
		db, err := s.open(name)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if (liteSplit && isLitePrunedHistoryStore(name)) ||
					(allowMissingExcludable && isExcludableLevelDBTable(name)) {
					continue
				}
			}
			return 0, err
		}
		if name == "account" {
			err = s.checkAccountFlush(props, db, key, v[1:], del, liteSplit)
		} else {
			err = checkRow(db, key, v[1:], del)
		}
		if err != nil {
			return 0, fmt.Errorf("unmerged v1 checkpoint %s[%x]: %w", name, key, err)
		}
		count++
	}
	return count, it.Error()
}

func checkRow(db *leveldb.DB, key, value []byte, del bool) error {
	got, err := db.Get(key, nil)
	if del && errors.Is(err, leveldb.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if del || !bytes.Equal(got, value) {
		return errors.New("persisted row differs")
	}
	return nil
}

// SnapshotRoot.processAccount separates optimized TRC10 balances. A first
// conversion or deletion replaces the entire prefix; later puts are deltas.
// Offline java-tron DbLite.recover writes tmp account values verbatim into the
// account store without splitting AssetV2 into account-asset; importAccounts
// reconciles those inline AssetV2 deltas ahead of account-asset rows.
func (s *tables) checkAccountFlush(props, accounts *leveldb.DB, key, value []byte, del, liteSplit bool) error {
	flag, err := props.Get([]byte("ALLOW_ASSET_OPTIMIZATION"), nil)
	if err != nil || (!bytes.Equal(flag, be(0)) && !bytes.Equal(flag, be(1))) {
		return errors.New("missing or invalid ALLOW_ASSET_OPTIMIZATION")
	}
	if bytes.Equal(flag, be(0)) {
		return checkRow(accounts, key, value, del)
	}
	if len(key) != 21 || key[0] != 0x41 {
		return errors.New("invalid account key")
	}
	if liteSplit {
		if del {
			if err := checkRow(accounts, key, nil, true); err == nil {
				return nil
			}
		} else if raw, err := accounts.Get(key, nil); err == nil && bytes.Equal(raw, value) {
			var want core.Account
			if proto.Unmarshal(value, &want) == nil && bytes.Equal(want.Address, key) {
				return nil
			}
		}
	}
	var want core.Account
	if del {
		if err := checkRow(accounts, key, nil, true); err != nil {
			return err
		}
	} else if proto.Unmarshal(value, &want) != nil || !bytes.Equal(want.Address, key) {
		return errors.New("invalid account checkpoint")
	}
	assets, err := s.open("account-asset")
	if err != nil {
		return err
	}
	for id, balance := range want.AssetV2 {
		if err := checkRow(assets, append(bytes.Clone(key), id...), be(balance), balance == 0); err != nil {
			return fmt.Errorf("account-asset %q: %w", id, err)
		}
	}
	if !want.AssetOptimized {
		it := assets.NewIterator(util.BytesPrefix(key), nil)
		defer it.Release()
		for it.Next() {
			if want.AssetV2[string(it.Key()[len(key):])] == 0 {
				return errors.New("stale account-asset row")
			}
		}
		if err := it.Error(); err != nil {
			return err
		}
	}
	if del {
		return nil
	}
	want.Asset, want.AssetV2, want.AssetOptimized = nil, nil, true
	raw, err := accounts.Get(key, nil)
	var got core.Account
	if err != nil || proto.Unmarshal(raw, &got) != nil || !proto.Equal(&got, &want) {
		return errors.New("persisted optimized account differs")
	}
	return nil
}
