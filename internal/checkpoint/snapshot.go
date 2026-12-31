package checkpoint

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"github.com/syndtr/goleveldb/leveldb"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

const (
	MainnetGenesis = "00000000000000001ebf88508a03865c71d452e25f4d51194196a1d22b6653dc"
	NileGenesis    = "0000000000000000d698d4192c56cb6be724a558448e2684802de4d6cd8690dc"
)

func be(n int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(n)) }

// Anchor identifies the *state tip*, not just a block the database happens to retain.
type Anchor struct {
	Number    int64  `json:"number"`
	ID        string `json:"blockID"`
	Timestamp int64  `json:"timestamp"`
}
type Snapshot struct {
	witnessesScanned bool
	mergedAssets     map[string]bool
	t                tables
	anchor           Anchor
	path             string
	reads            int
	fault            error
	data             *readSet
	tipSignature     []byte
	tipParentID      string
	expectedGenesis  string
	portable         bool
}

func (s *Snapshot) genesisID() string {
	if s.expectedGenesis != "" {
		return s.expectedGenesis
	}
	return MainnetGenesis
}

// Validate checks the canonical representation before a tip is used as a target.
func (want Anchor) Validate() error {
	if want.Number < 0 || want.Timestamp < 0 {
		return errors.New("invalid parent height/time")
	}
	id, e := hex.DecodeString(want.ID)
	if e != nil || len(id) != 32 || hex.EncodeToString(id) != want.ID || block.NumberFromID(id) != want.Number {
		return errors.New("invalid canonical parent id")
	}
	return nil
}

func Open(path string, want Anchor) (*Snapshot, error) {
	if e := want.Validate(); e != nil {
		return nil, e
	}
	st, e := os.Stat(path)
	if e != nil {
		return nil, e
	}
	if !st.IsDir() {
		if !st.Mode().IsRegular() {
			return nil, errors.New("checkpoint must be a regular read set or directory")
		}
		return openReadSet(path, want)
	}
	root, e := os.OpenRoot(path)
	if e != nil {
		return nil, e
	}
	s := &Snapshot{t: tables{root: root, db: make(map[string]table)}, anchor: want, path: path, data: newReadSet(want)}
	if e = s.t.consolidated(); e == nil {
		e = s.checkAnchor()
	}
	if e != nil {
		_ = s.Close()
		return nil, fmt.Errorf("checkpoint: %w", e)
	}
	return s, nil
}
func (s *Snapshot) Close() error {
	if s.portable {
		return nil
	}
	return s.t.close()
}

// Verify reopens the state tip independently; rereading goleveldb's cached
// snapshot could not detect that the operator replaced a directory during replay.
func (s *Snapshot) Verify() error {
	if s.fault != nil {
		return s.fault
	}
	other, e := Open(s.path, s.anchor)
	if e != nil {
		return e
	}
	defer other.Close()
	for name, t := range s.t.db {
		root, e := other.t.root.OpenRoot(name)
		if e != nil {
			return e
		}
		e = t.fs.unchanged(root)
		_ = root.Close()
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
	}
	return nil
}

// MatchesTipSignature checks the captured native block bytes, not its height-prefixed ID.
func (s *Snapshot) MatchesTipSignature(sig []byte) bool {
	return len(sig) > 0 && bytes.Equal(sig, s.tipSignature)
}

func (s *Snapshot) Reads() int   { return s.reads }
func (s *Snapshot) Fault() error { return s.fault }
func (s *Snapshot) raw(store string, k []byte) ([]byte, error) {
	key := rawKey(store, k)
	if store == "witness" && s.witnessesScanned {
		// Only a verified complete range proves absence of a child-only key.
		if s.data.Points[key] == nil {
			return nil, db.ErrNotFound
		}
		return s.data.point(key)
	}
	if s.portable {
		return s.data.point(key)
	}
	t, e := s.t.open(store)
	if e != nil {
		return nil, e
	}
	v, e := t.Get(k, nil)
	if errors.Is(e, leveldb.ErrNotFound) {
		s.data.Points[key] = nil
		return nil, db.ErrNotFound
	}
	if e == nil {
		s.data.Points[key] = append([]byte{}, v...)
	}
	return v, e
}
func (s *Snapshot) checkAnchor() error {
	id, _ := hex.DecodeString(s.anchor.ID)
	genesis, _ := hex.DecodeString(s.genesisID())
	for _, a := range []struct {
		store string
		k, v  []byte
	}{
		{"properties", []byte("latest_block_header_number"), be(s.anchor.Number)}, {"properties", []byte("latest_block_header_hash"), id}, {"properties", []byte("latest_block_header_timestamp"), be(s.anchor.Timestamp)}, {"block-index", be(0), genesis}, {"block-index", be(s.anchor.Number), id},
	} {
		v, e := s.raw(a.store, a.k)
		if e != nil || !bytes.Equal(v, a.v) {
			return fmt.Errorf("wrong/missing %s[%x]: got %x want %x (%v)", a.store, a.k, v, a.v, e)
		}
	}
	b, e := s.raw("block", id)
	if e != nil {
		return fmt.Errorf("missing parent block capsule: %w", e)
	}
	var parent core.Block
	if e = proto.Unmarshal(b, &parent); e != nil {
		return e
	}
	if parent.GetBlockHeader().GetRawData() == nil {
		return errors.New("missing stored parent header")
	}
	s.tipSignature = bytes.Clone(parent.BlockHeader.WitnessSignature)
	s.tipParentID = hex.EncodeToString(parent.BlockHeader.RawData.ParentHash)
	actual, e := block.ID(&parent)
	if e != nil || !bytes.Equal(actual, id) || parent.BlockHeader.RawData.Timestamp != s.anchor.Timestamp {
		return errors.New("stored parent header does not hash to state tip")
	}
	root, e := block.CalcTxTrieRoot(parent.Transactions)
	if e != nil || !bytes.Equal(root, parent.BlockHeader.RawData.TxTrieRoot) {
		return errors.New("stored parent body Merkle root mismatch")
	}
	return nil
}

// PhysicalRowKey reproduces java-tron Storage.compose. The native 21-byte
// address (not its 20-byte EVM suffix), optional CREATE2 transaction hash,
// contract version, and the low 16 bytes of the resulting slot matter.
func PhysicalRowKey(addr []byte, slot [32]byte, meta *core.SmartContract) ([32]byte, error) {
	var out [32]byte
	if len(addr) != 21 || addr[0] != 0x41 || meta == nil || !bytes.Equal(meta.ContractAddress, addr) || meta.Version < 0 || meta.Version > 1 {
		return out, errors.New("invalid storage metadata")
	}
	salt := meta.TrxHash
	if len(salt) > 0 && len(salt) != 32 {
		return out, errors.New("invalid contract transaction hash")
	}
	var input []byte
	input = append(input, addr...)
	// ByteUtil.isNullOrZeroArray means null or zero *length*, not all-zero contents.
	if len(salt) > 0 {
		input = append(input, salt...)
	}
	copy(out[:16], crypto.Keccak256(input)[:16])
	key := slot[:]
	if meta.Version == 1 {
		key = crypto.Keccak256(key)
	}
	copy(out[16:], key[16:])
	return out, nil
}
func (s *Snapshot) metadata(addr []byte) (*core.SmartContract, []byte, error) {
	raw, e := s.raw("contract", addr)
	if e != nil {
		return nil, nil, e
	}
	var m core.SmartContract
	if e = proto.Unmarshal(raw, &m); e != nil {
		return nil, nil, e
	}
	if !bytes.Equal(m.ContractAddress, addr) {
		return nil, nil, errors.New("contract capsule address mismatch")
	}
	return &m, raw, nil
}

// Materialized only covers successfully decoded ranges. Merely listing a
// prefix in portable input is not proof that it was validated and merged.
func (s *Snapshot) Materialized(prefix []byte) bool {
	addr, ok := bytes.CutPrefix(prefix, []byte("account-asset/"))
	return ok && s.fault == nil && s.mergedAssets[string(addr)]
}

func (s *Snapshot) account(addr []byte) ([]byte, error) {
	raw, e := s.raw("account", addr)
	if e != nil {
		return nil, e
	}
	var a core.Account
	if e = proto.Unmarshal(raw, &a); e != nil {
		return nil, e
	}
	if !bytes.Equal(a.Address, addr) {
		return nil, errors.New("account capsule address mismatch")
	}
	if !a.AssetOptimized {
		return raw, nil
	}
	flag, e := s.raw("properties", []byte("ALLOW_ASSET_OPTIMIZATION"))
	if e != nil {
		return nil, fmt.Errorf("missing asset optimization property ALLOW_ASSET_OPTIMIZATION: %v", e)
	}
	if len(flag) != 8 {
		return nil, errors.New("property ALLOW_ASSET_OPTIMIZATION is not a long")
	}
	switch binary.BigEndian.Uint64(flag) {
	case 0:
		return raw, nil
	case 1:
	default:
		return nil, errors.New("invalid asset optimization property")
	}
	// A java-tron optimized AccountCapsule may keep TRC10 balances outside its
	// protobuf. Merge that account's bounded prefix, with its inline map taking precedence.
	rows, e := s.assetRows(addr)
	if e != nil {
		return nil, e
	}
	if a.AssetV2 == nil {
		a.AssetV2 = map[string]int64{}
	}
	var last []byte
	for _, r := range rows {
		k, v := r.Key, r.Value
		if !bytes.HasPrefix(k, addr) || len(k) <= len(addr) || len(k) > len(addr)+256 || len(v) != 8 || bytes.Compare(last, k) >= 0 {
			return nil, errors.New("invalid or unordered native account-asset rows")
		}
		id := string(k[len(addr):])
		if _, ok := a.AssetV2[id]; !ok {
			a.AssetV2[id] = int64(binary.BigEndian.Uint64(v))
		}
		last = k
	}
	merged, err := proto.MarshalOptions{Deterministic: true}.Marshal(&a)
	if err != nil {
		return nil, err
	}
	if s.mergedAssets == nil {
		s.mergedAssets = make(map[string]bool)
	}
	s.mergedAssets[string(addr)] = true
	return merged, nil
}

// A missing table, unknown namespace or corrupt data is sticky, even when a
// VM getter or legacy actuator attempts to interpret its error as absent/zero.
func (s *Snapshot) Get(k []byte) ([]byte, error) {
	s.reads++
	v, e := s.logical(k)
	if e != nil && !errors.Is(e, db.ErrNotFound) && s.fault == nil {
		s.fault = fmt.Errorf("checkpoint read %x: %w", k, e)
	}
	return v, e
}
func (s *Snapshot) logical(k []byte) ([]byte, error) {
	group, key, ok := bytes.Cut(k, []byte("/"))
	if !ok {
		return nil, errors.New("invalid Go state key")
	}
	switch string(group) {
	case "schedule":
		if string(key) != "active" {
			return nil, fmt.Errorf("unknown witness schedule key %q", key)
		}
		return s.raw("witness_schedule", []byte("active_witnesses"))
	case "txi":
		if len(key) != 32 {
			return nil, errors.New("invalid transaction index key")
		}
		// Native has() also rejects a present legacy full transaction capsule.
		// Do not reinterpret an unknown read-set point as an absent transaction.
		return s.raw("trans", key)
	case "rti":
		if len(key) != 2 {
			return nil, errors.New("invalid recent-transaction slot")
		}
		return s.raw("recent-transaction", key)
	case "rb":
		if len(key) != 2 {
			return nil, errors.New("invalid recent-block key")
		}
		v, err := s.raw("recent-block", key)
		if err == nil && len(v) != 8 {
			return nil, errors.New("invalid recent-block hash")
		}
		return v, err
	case "p":
		if string(key) == "gotron:resource-genesis-time-ms" {
			return be(0), nil
		} // bound by canonical mainnet genesis index
		name := string(key)
		if name == "LATEST_BLOCK_HEADER_TIMESTAMP" {
			name = "latest_block_header_timestamp"
		}
		if name == "ALLOW_SAME_TOKEN_NAME" {
			name = " ALLOW_SAME_TOKEN_NAME"
		}
		b, e := s.raw("properties", []byte(name))
		// HistoryBlockHashUtil deploy may have skipped an occupied address.
		// An explicit missing marker means off; an uncaptured point is unknown.
		// A known absent version vote vector means the fork has not passed.
		// New proposal rows may also be provably absent in an older snapshot
		// and default to zero (DynamicPropertiesStore). Uncaptured read-set
		// points still fail.
		if (name == "BLOCK_HASH_HISTORY_INSTALLED" || name == "FORK_VERSION_27" || name == "FORK_VERSION_37" || name == "FORK_VERSION_38" ||
			name == "ALLOW_TVM_OSAKA" || name == "ALLOW_TVM_SELFDESTRUCT_RESTRICTION" ||
			name == "ALLOW_STRICT_ECDSA_VALIDATION" || name == "CLOSE_EXCHANGE" ||
			name == "ALLOW_HARDEN_EXCHANGE_CALCULATION" ||
			name == "ALLOW_HARDEN_RESOURCE_CALCULATION" ||
			name == "ALLOW_OPTIMIZE_TVM_STORAGE" || name == "ALLOW_OPTIMIZE_TVM_STORAGE_KEY" ||
			name == "ALLOW_TVM_VOTE_POWER_OPTIMIZATION" ||
			name == "ALLOW_TVM_RESOURCE_OPTIMIZATION") && errors.Is(e, db.ErrNotFound) {
			return nil, e
		}
		if e != nil {
			return nil, fmt.Errorf("required historical property %s: %v", name, e)
		}
		if name == "BLOCK_FILLED_SLOTS" {
			if len(b) != 128 || len(bytes.Trim(b, "01")) != 0 {
				return nil, errors.New("invalid native BLOCK_FILLED_SLOTS")
			}
			return b, nil
		}
		switch name {
		case "MIN_FROZEN_TIME":
			if len(b) == 4 {
				return be(int64(int32(binary.BigEndian.Uint32(b)))), nil
			}
		case "ALLOW_OPTIMIZE_TVM_STORAGE", "ALLOW_OPTIMIZE_TVM_STORAGE_KEY", "ALLOW_TVM_VOTE_POWER_OPTIMIZATION":
			if len(b) == 8 && binary.BigEndian.Uint64(b) > 1 {
				return nil, fmt.Errorf("invalid boolean property %s", name)
			}
		case "FORK_VERSION_27", "FORK_VERSION_37", "FORK_VERSION_38":
			// Malformed inputs must fault the snapshot, not certify a
			// reproducible permission rejection from a corrupt source.
			if len(b) > 1024 {
				return nil, fmt.Errorf("oversized native %s", name)
			}
			return b, nil
		case "ACTIVE_DEFAULT_OPERATIONS":
			if len(b) != 32 {
				return nil, errors.New("invalid native ACTIVE_DEFAULT_OPERATIONS")
			}
			return b, nil
		case "state_flag", "BLOCK_FILLED_SLOTS_INDEX", "TOTAL_SIGN_NUM":
			// DynamicPropertiesStore saves these as a signed Java int, not a long.
			if len(b) != 4 {
				return nil, fmt.Errorf("property %s is not a 4-byte int", name)
			}
			return be(int64(int32(binary.BigEndian.Uint32(b)))), nil
		}
		if len(b) != 8 {
			return nil, fmt.Errorf("property %s is not a long", name)
		}
		return b, nil
	case "a", "w", "m", "abi", "ce", "c", "vo":
		if len(key) != 21 || key[0] != 0x41 {
			return nil, fmt.Errorf("invalid %s address", group)
		}
		switch string(group) {
		case "a":
			return s.account(key)
		case "m":
			_, v, e := s.metadata(key)
			return v, e
		case "abi":
			// Native has() tests row presence, not the length of its protobuf.
			// raw distinguishes an empty row, a proved absence and an unknown point.
			return s.raw("abi", key)
		case "c":
			return s.raw("code", key)
		case "ce":
			return s.raw("contract-state", key)
		case "w":
			return s.raw("witness", key)
		case "vo":
			return s.raw("votes", key)
		}
	case "sr":
		if len(key) != 32 && len(key) != 48 {
			return nil, errors.New("invalid physical storage key")
		}
		v, e := s.raw("storage-row", key)
		if e == nil && len(v) != 32 {
			return nil, errors.New("invalid storage word width")
		}
		return v, e
	case "s":
		if len(key) != 53 {
			return nil, errors.New("invalid logical storage key")
		}
		addr := key[:21]
		m, _, e := s.metadata(addr)
		if e != nil {
			if errors.Is(e, db.ErrNotFound) {
				a, err := s.account(addr)
				if errors.Is(err, db.ErrNotFound) {
					return nil, db.ErrNotFound
				}
				if err != nil {
					return nil, err
				}
				var acc core.Account
				if err = proto.Unmarshal(a, &acc); err != nil {
					return nil, err
				}
				if acc.Type != core.AccountType_Contract {
					return nil, db.ErrNotFound
				}
				return nil, fmt.Errorf("cannot resolve storage layout for %x: missing metadata", addr)
			}
			return nil, e
		}
		// The logical history point is also used by independent child
		// comparison. A zero optimized row masks the old ring entry.
		if hex.EncodeToString(addr) == block.HistoryAddress {
			for _, name := range []string{"ALLOW_OPTIMIZE_TVM_STORAGE", "ALLOW_OPTIMIZE_TVM_STORAGE_KEY"} {
				flag, err := s.logical([]byte("p/" + name))
				if errors.Is(err, db.ErrNotFound) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if binary.BigEndian.Uint64(flag) == 0 {
					continue
				}
				hash, version, ok := state.ContractAddrHash(addr, m)
				if !ok {
					return nil, errors.New("invalid history storage metadata")
				}
				optimized, _ := state.PhysicalStorageKeysFromHash(hash, version, [32]byte(key[21:]))
				v, err := s.logical(append([]byte("sr/"), optimized[:]...))
				if errors.Is(err, db.ErrNotFound) {
					break
				}
				if err == nil && [32]byte(v) == [32]byte{} {
					return nil, db.ErrNotFound
				}
				return v, err
			}
		}
		row, e := PhysicalRowKey(addr, [32]byte(key[21:]), m)
		if e != nil {
			return nil, e
		}
		v, e := s.raw("storage-row", row[:])
		if e == nil && len(v) != 32 {
			return nil, errors.New("invalid storage word width")
		}
		return v, e
	case "ai", "ai2":
		if len(key) == 0 || len(key) > 256 {
			return nil, errors.New("invalid asset issue key")
		}
		v2 := string(group) == "ai2"
		table := "asset-issue"
		if v2 {
			table = "asset-issue-v2"
		}
		raw, err := s.raw(table, key)
		if err != nil {
			return nil, err
		}
		// A corrupt source is not a reproducible "asset not issued" rejection.
		if _, err := state.DecodeAssetIssue(raw, key, v2); err != nil {
			return nil, err
		}
		return raw, nil
	case "dr":
		return s.raw("DelegatedResource", key)
	case "di":
		return s.raw("DelegatedResourceAccountIndex", key)
	case "dg":
		return s.reward(key)
	}
	return nil, fmt.Errorf("unmapped Go state key %x", k)
}
func (s *Snapshot) reward(key []byte) ([]byte, error) {
	tag, data, ok := bytes.Cut(key, []byte("/"))
	if !ok {
		return nil, errors.New("invalid delegation key")
	}
	var raw []byte
	switch string(tag) {
	case "bc", "ec":
		if len(data) != 21 {
			return nil, errors.New("invalid cycle address")
		}
		if string(tag) == "bc" {
			raw = data
		} else {
			raw = []byte(fmt.Sprintf("end-%x", data))
		}
	default:
		suffix := map[string]string{"r": "reward", "o": "vote", "bk": "brokerage", "a": "account-vote", "v": "vi"}[string(tag)]
		if len(data) != 29 || suffix == "" {
			return nil, errors.New("unknown reward key")
		}
		raw = []byte(fmt.Sprintf("%d-%x-%s", int64(binary.BigEndian.Uint64(data[:8])), data[8:], suffix))
	}
	v, e := s.raw("delegation", raw)
	if e != nil {
		return nil, e
	}
	if string(tag) == "bk" {
		if len(v) != 4 {
			return nil, errors.New("invalid brokerage")
		}
		pct := int64(int32(binary.BigEndian.Uint32(v)))
		if pct < 0 || pct > 100 {
			return nil, fmt.Errorf("invalid brokerage %d", pct)
		}
		return be(pct), nil
	}
	if string(tag) != "a" && string(tag) != "v" && len(v) != 8 {
		return nil, errors.New("invalid delegation counter")
	}
	return v, nil
}
func (s *Snapshot) Has(k []byte) (bool, error) {
	_, e := s.Get(k)
	if errors.Is(e, db.ErrNotFound) {
		return false, nil
	}
	return e == nil, e
}
func (s *Snapshot) Put([]byte, []byte) error { return readOnly }
func (s *Snapshot) Delete([]byte) error      { return readOnly }

// Standby rewards require all candidates. Never approximate other scans
// (including maintenance votes) with empty ranges.
func (s *Snapshot) Scan(prefix []byte) ([]db.KVPair, error) {
	var rows []db.KVPair
	var e error
	if string(prefix) == "w/" {
		rows, e = s.scanWitnesses()
	} else {
		e = fmt.Errorf("unsupported checkpoint range scan %x", prefix)
	}
	if e != nil && s.fault == nil {
		s.fault = e
	}
	return rows, e
}
