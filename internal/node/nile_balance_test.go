package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cockroachdb/pebble"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/tvm"
)

// This trace is an independent oracle for ONE account. The index provided
// candidate heights only. Block positions, txIDs and fees were checked against
// the canonical block and gettransactioninfobyblocknum. getaccountbalance
// names the last change, which may predate the block requested.
type nileBalancePoint struct {
	Height, BalanceSUN, ChangeHeight int64
	BlockID, ChangeID                string
}

type nileCharge struct {
	Height, BalanceSUN, IncomingSUN, OutgoingSUN          int64
	BlockID, TxID                                         string
	Index                                                 int
	NetFee, NetUsage, EnergyTotal, OriginUsage, EnergyFee int64
}

type nileBalanceTrace struct {
	Network, Account, Token string
	Start, Parent, End      nileBalancePoint
	LastBlock, Contract     string
	Transactions            []nileCharge
}

func readNileBalanceTrace(t *testing.T) nileBalanceTrace {
	t.Helper()
	return readBalanceFile(t, "nile-account-73860193-73883541.json", "eb3ff2eec65d34f64c693ee5c8efdc0f7071572e4756e73aeff7b488fd98807b")
}

func readNilePayer(t *testing.T) nileBalanceTrace {
	t.Helper()
	return readBalanceFile(t, "nile-stall-73886040.json", "d04fb4d1cdb2b03c57abf907c4f6fe6cfbe380da6c7d7c3b2910627f81aaabc4")
}

func readBalanceFile(t *testing.T, name, digest string) nileBalanceTrace {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		t.Fatal("unexpected Nile account trace digest")
	}
	var tr nileBalanceTrace
	if err = json.Unmarshal(data, &tr); err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestNileAccountReference(t *testing.T) {
	tr := readNileBalanceTrace(t)
	addr, err := hex.DecodeString(tr.Account)
	if err != nil || len(addr) != 21 || addr[0] != 0x41 || tr.Network != "nile" {
		t.Fatal("invalid Nile account")
	}
	// Independent balances[address] vector from the 48-byte storage regression.
	slot := make([]byte, 64)
	copy(slot[12:32], addr[1:])
	if hex.EncodeToString(crypto.Keccak256(slot)) != "703620b9bdd7830db819b4d6a9cac23e38f85895b6756b345964516a12124117" {
		t.Fatal("wrong USDT holder")
	}
	for _, p := range []nileBalancePoint{tr.Start, tr.End} {
		for h, id := range map[int64]string{p.Height: p.BlockID, p.ChangeHeight: p.ChangeID} {
			raw, err := hex.DecodeString(id)
			if err != nil || len(raw) != block.HashLen || block.NumberFromID(raw) != h || p.ChangeHeight > p.Height {
				t.Fatalf("invalid trace anchor %d", h)
			}
		}
	}
	seen := make(map[string]bool)
	balance := tr.Start.BalanceSUN
	var incoming, outgoing, net, energy int64
	var heights, calls int
	for i, r := range tr.Transactions {
		id, err := hex.DecodeString(r.BlockID)
		if err != nil || len(id) != block.HashLen || block.NumberFromID(id) != r.Height || r.Height <= tr.Start.Height || r.Height > tr.End.Height || seen[r.TxID] {
			t.Fatalf("invalid or duplicate entry %d", i)
		}
		seen[r.TxID] = true
		if i > 0 {
			prev := tr.Transactions[i-1]
			if prev.Height > r.Height || prev.Height == r.Height && (prev.BlockID != r.BlockID || prev.Index >= r.Index || prev.BalanceSUN != r.BalanceSUN) {
				t.Fatalf("unordered entry %d", i)
			}
		}
		incoming += r.IncomingSUN
		outgoing += r.OutgoingSUN
		balance += r.IncomingSUN - r.OutgoingSUN
		if r.IncomingSUN == 0 { // the sender pays for incoming transfers
			net += r.NetFee
			energy += r.EnergyFee
			balance -= r.NetFee + r.EnergyFee
		}
		if r.EnergyTotal > 0 {
			calls++
			if r.EnergyTotal != 29650 || r.EnergyFee != (r.EnergyTotal-r.OriginUsage)*100 {
				t.Fatalf("inconsistent energy at #%d", r.Height)
			}
		}
		if i+1 == len(tr.Transactions) || tr.Transactions[i+1].Height != r.Height {
			heights++
			if balance != r.BalanceSUN {
				t.Fatalf("#%d ledger delta %+d SUN", r.Height, balance-r.BalanceSUN)
			}
		}
	}
	last := tr.Transactions[len(tr.Transactions)-1]
	if len(seen) != 48 || heights != 46 || calls != 8 || last.Height != tr.End.ChangeHeight || last.BlockID != tr.End.ChangeID || balance != tr.End.BalanceSUN {
		t.Fatal("incomplete Nile account ledger")
	}
	t.Logf("reference only: %d changes, %d heights, %d calls, SUN %d + %d - %d - net %d - energy %d = %d", len(seen), heights, calls, tr.Start.BalanceSUN, incoming, outgoing, net, energy, balance)
}

// Compare receipts from the execution sinks, never the peer-supplied tx.ret.
func (r nileCharge) compare(fees []bandwidth.Receipt, calls []*actuator.Receipt) error {
	matches := 0
	for _, f := range fees {
		if hex.EncodeToString(f.TxID) != r.TxID {
			continue
		}
		matches++
		if f.NetFee != r.NetFee || f.Fee != r.NetFee || f.FreeNetUsage+f.NetUsage != r.NetUsage {
			return fmt.Errorf("net/total fee %d/%d want %d, usage %d want %d", f.NetFee, f.Fee, r.NetFee, f.FreeNetUsage+f.NetUsage, r.NetUsage)
		}
	}
	if matches != 1 {
		return fmt.Errorf("got %d bandwidth receipts", matches)
	}
	n := 0
	for _, c := range calls {
		if hex.EncodeToString(c.TxID) != r.TxID {
			continue
		}
		n++
		e := c.Energy
		if c.Reverted || c.Result != "SUCCESS" || e.EnergyUsageTotal != r.EnergyTotal || e.OriginEnergyUsage != r.OriginUsage || e.EnergyUsage != 0 || e.EnergyFee != r.EnergyFee || e.EnergyPenaltyTotal != 0 {
			return fmt.Errorf("VM %s %+v want total %d, origin %d, caller 0, fee %d SUN", c.Result, e, r.EnergyTotal, r.OriginUsage, r.EnergyFee)
		}
	}
	if n > 1 || (n == 1) != (r.EnergyTotal != 0) {
		return fmt.Errorf("unexpected VM receipt count %d", n)
	}
	return nil
}

// Opt-in only. Import the cold database into a NEW temporary store. The other
// input must be an offline Pebble copy with the retained signed blocks. No
// active node, peer, remote balance or partial-state provider is involved.
func TestNileAccountReplay(t *testing.T) {
	replayNileAccount(t, readNileBalanceTrace(t))
}

func TestNileStallReplay(t *testing.T) {
	replayNileAccount(t, readNilePayer(t))
}

func replayNileAccount(t *testing.T, tr nileBalanceTrace) {
	t.Helper()
	cold, archive := os.Getenv("GOTRON_NILE_COLD_DB"), os.Getenv("GOTRON_NILE_BLOCK_COPY")
	if cold == "" && archive == "" {
		t.Skip("requires original cold LevelDB and offline block copy")
	}
	if cold == "" || archive == "" {
		t.Fatal("both Nile replay inputs are required")
	}
	voteFixture := readNileVoteFixture(t)
	blocks, err := pebble.Open(archive, &pebble.Options{ReadOnly: true, ErrorIfNotExists: true})
	if err != nil {
		t.Fatal(err)
	}
	defer blocks.Close()
	read := func(id []byte, h int64) *core.Block {
		t.Helper()
		// A rejected block is absent from the journal. Supply its verified
		// public body only, with no state, receipts or balance overrides.
		if h == tr.End.Height && tr.LastBlock != "" {
			return tr.stallBlock(t)
		}
		raw, closer, e := blocks.Get(storedBlockKey(id))
		if e != nil {
			t.Fatalf("#%d archive: %v", h, e)
		}
		defer closer.Close()
		b := new(core.Block)
		if e = proto.Unmarshal(raw, b); e != nil {
			t.Fatal(e)
		}
		got, e := block.ID(b)
		if e != nil || !bytes.Equal(id, got) || block.Number(b) != h {
			t.Fatalf("#%d archive ID mismatch", h)
		}
		if e := validateBlock(b); e != nil {
			t.Fatalf("#%d archive transaction root: %v", h, e)
		}
		return b
	}
	// Walk the pinned suffix before doing a multi-GB import. Hold only IDs.
	ids := make([][]byte, tr.End.Height-tr.Start.Height+1)
	ids[len(ids)-1], _ = hex.DecodeString(tr.End.BlockID)
	for i := len(ids) - 1; i > 0; i-- {
		ids[i-1] = block.ParentHash(read(ids[i], tr.Start.Height+int64(i)))
	}
	if hex.EncodeToString(ids[0]) != tr.Start.BlockID {
		t.Fatal("archive does not extend the pinned cold tip")
	}
	cfg, err := config.Load("../../configs/nile-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	root, err := cfg.Genesis.Block()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "replay")
	report, err := checkpoint.ImportLevelDBToPebble(checkpoint.ImportOptions{SourceDir: cold, TargetDir: dir, Network: tr.Network, ExpectedGenesis: config.NileGenesisID, GenesisBlock: root})
	if err != nil {
		t.Fatal(err)
	}
	if report.Tip.Number != tr.Start.Height || report.Tip.ID != tr.Start.BlockID || !report.HasTxIndex {
		t.Fatal("wrong cold tip or missing transaction index")
	}
	store, err := db.OpenPebble(dir)
	if err != nil {
		t.Fatal(err)
	}
	closeReplay := func() {
		if store != nil {
			err := store.Close()
			store = nil
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	defer closeReplay()
	n := New(cfg, Options{Mode: ModeFullNode, P2PDisabled: true}, slog.Default())
	if err = n.openCommittedLedger(store); err != nil {
		t.Fatal(err)
	}
	m := n.Manager()
	if m.nileWarnVMMismatch {
		t.Fatal("historical replay requires strict VM result checks")
	}
	m.SetSolidifyRetention(64)
	var fees []bandwidth.Receipt
	var calls []*actuator.Receipt
	m.SetFeeReceiptSink(func(_ int64, rows []bandwidth.Receipt) { fees = rows })
	m.SetReceiptSink(func(_ int64, rows []*actuator.Receipt) { calls = rows })
	account, _ := hex.DecodeString(tr.Account)
	pos, want := 0, tr.Start.BalanceSUN
	for i, id := range ids {
		h := tr.Start.Height + int64(i)
		if i > 0 {
			fees, calls = nil, nil
			b := read(id, h)
			if err = m.PushBlock(b); err != nil {
				if errors.Is(err, tvm.ErrStakingOpDeferred) {
					checkNileRejectedReplay(t, n, dir, closeReplay, b, err)
				}
				t.Fatalf("#%d execution: %v", h, err)
			}
			voteFixture.checkHistoricalCall(t, b, calls)
			for pos < len(tr.Transactions) && tr.Transactions[pos].Height == h {
				r := tr.Transactions[pos]
				if r.BlockID != hex.EncodeToString(id) || r.Index < 0 || r.Index >= len(b.Transactions) || hex.EncodeToString(actuator.TxID(b.Transactions[r.Index])) != r.TxID {
					t.Fatalf("#%d tx %d does not match reference", h, r.Index)
				}
				if tr.Contract != "" {
					var call core.TriggerSmartContract
					if err := b.Transactions[r.Index].GetRawData().GetContract()[0].GetParameter().UnmarshalTo(&call); err != nil || !bytes.Equal(account, call.OwnerAddress) || hex.EncodeToString(call.ContractAddress) != tr.Contract {
						t.Fatalf("#%d tx %d payer/contract mismatch", h, r.Index)
					}
				}
				if err = r.compare(fees, calls); err != nil {
					t.Fatalf("#%d tx %d %s: %v", h, r.Index, r.TxID, err)
				}
				pos++
				want = r.BalanceSUN
			}
		}
		a, raw, head, genesis, err := m.LocalAccountAtHead(account)
		if err != nil || raw == nil || raw.Number != h || !bytes.Equal(head[:], id) || hex.EncodeToString(genesis[:]) != config.NileGenesisID || !bytes.Equal(a.GetAddress(), account) {
			t.Fatalf("#%d no matching local account view: %v", h, err)
		}
		if a.Balance != want {
			t.Fatalf("#%d %x first block-end delta %+d SUN, Go %d expected %d (verify any unindexed changes independently)", h, id, a.Balance-want, a.Balance, want)
		}
	}
	if pos != len(tr.Transactions) || want != tr.End.BalanceSUN {
		t.Fatal("incomplete comparison")
	}
	t.Logf("compared %d blocks, %d reference receipts, import manifest %s", len(ids)-1, pos, report.ManifestSHA256)
}

func TestNileAccountChargeDistinguishesPayers(t *testing.T) {
	r := readNileBalanceTrace(t).Transactions[0]
	id, err := hex.DecodeString(r.TxID)
	if err != nil {
		t.Fatal(err)
	}
	fees := []bandwidth.Receipt{{TxID: id, FreeNetUsage: 345}}
	vm := &actuator.Receipt{TxID: id, Result: "SUCCESS"}
	vm.Energy.EnergyUsageTotal = 29650
	vm.Energy.OriginEnergyUsage = 26783
	vm.Energy.EnergyFee = 286700
	calls := []*actuator.Receipt{vm}
	if err := r.compare(fees, calls); err != nil {
		t.Fatal(err)
	}
	// The total is unchanged and the caller still burns the same TRX.
	// A swap between the two staked-energy payers is a real difference.
	vm.Energy.OriginEnergyUsage--
	vm.Energy.EnergyUsage++
	if r.compare(fees, calls) == nil {
		t.Fatal("missed energy attribution difference")
	}
	if r.compare(fees, nil) == nil || r.compare(nil, calls) == nil {
		t.Fatal("missing receipt accepted")
	}
}

// The public #73886040 body is encoded as a protobuf from raw_data_hex,
// signatures and results agreed by the two providers. Check the full ID,
// parent and transaction root before using its first transaction.
func (tr nileBalanceTrace) stallBlock(t *testing.T) *core.Block {
	t.Helper()
	raw, err := hex.DecodeString(tr.LastBlock)
	if err != nil {
		t.Fatal(err)
	}
	b := new(core.Block)
	if err := proto.Unmarshal(raw, b); err != nil {
		t.Fatal(err)
	}
	if err := validateBlock(b); err != nil {
		t.Fatal(err)
	}
	if block.Number(b) != tr.End.Height || hex.EncodeToString(localBlockID(t, b)) != tr.End.BlockID ||
		hex.EncodeToString(block.ParentHash(b)) != tr.Parent.BlockID || len(b.Transactions) != 8 {
		t.Fatal("wrong Nile stall block")
	}
	return b
}

func TestNileStallPayer(t *testing.T) {
	tr := readNilePayer(t)
	b := tr.stallBlock(t)
	tx := b.Transactions[0]
	addr, err := actuator.TransactionOwner(tx)
	if err != nil || hex.EncodeToString(addr) != tr.Account || len(tr.Transactions) != 8 ||
		hex.EncodeToString(actuator.TxID(tx)) != tr.Transactions[7].TxID {
		t.Fatal("wrong payer or transaction")
	}
	value := tr.Start.BalanceSUN
	for i, r := range tr.Transactions {
		if r.NetFee != 667000 || r.EnergyFee != 10260800 || r.EnergyTotal != 102608 || r.OriginUsage != 0 ||
			r.Height <= tr.Start.Height || i > 0 && tr.Transactions[i-1].Height >= r.Height {
			t.Fatalf("unexpected charge at #%d", r.Height)
		}
		if i == 7 && (r.BlockID != tr.End.BlockID || r.Index != 0 || value != tr.Parent.BalanceSUN ||
			tr.Transactions[i-1].BlockID != tr.Parent.ChangeID) {
			t.Fatal("wrong last change or parent balance")
		}
		value -= r.NetFee + r.EnergyFee
		if value != r.BalanceSUN {
			t.Fatalf("payer delta at #%d", r.Height)
		}
	}
	if value != tr.End.BalanceSUN {
		t.Fatal("wrong payer end balance")
	}

	// Isolate bandwidth with a controlled, unstaked payer. No historical
	// VM state is supplied or inferred by this admission test.
	m, _ := feeManager(t, 0)
	for k, v := range map[string]int64{"ALLOW_CREATION_OF_CONTRACTS": 1, "FREE_NET_LIMIT": 0, "TRANSACTION_FEE": 1000} {
		if err := m.state.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	for _, initial := range []int64{0, tr.Parent.BalanceSUN} {
		if err := m.state.Accounts.Put(&core.Account{Address: addr, Balance: initial}); err != nil {
			t.Fatal(err)
		}
		f, err := m.applyTransactionFee(tx, nil)
		if initial == 0 {
			if err == nil || !strings.Contains(err.Error(), "balance 0 < bandwidth fee 667000") || bal(t, m, addr) != 0 {
				t.Fatalf("expected observed fee rejection, got %v", err)
			}
		} else if err != nil || f == nil || f.NetFee != 667000 || f.Fee != 667000 || bal(t, m, addr) != initial-667000 {
			t.Fatalf("wrong bandwidth charge %+v %v", f, err)
		}
	}
}

func TestNileStallResultGuard(t *testing.T) {
	tx := readNilePayer(t).stallBlock(t).Transactions[0]
	r := &actuator.Receipt{Result: "OUT_OF_ENERGY", Reverted: true}
	actual := []*actuator.Receipt{r}
	if checkNileVMResult(tx, actual) == nil || checkNileVMResult(tx, nil) == nil {
		t.Fatal("declared success hid a failed or missing execution")
	}
	tx.Ret[0].ContractRet = core.Transaction_Result_OUT_OF_ENERGY
	if err := checkNileVMResult(tx, actual); err != nil {
		t.Fatal(err)
	}
	r.Result = "REVERT"
	if checkNileVMResult(tx, actual) == nil {
		t.Fatal("different failures treated as equivalent")
	}
	tx.Ret[0].ContractRet = core.Transaction_Result_REVERT
	if err := checkNileVMResult(tx, actual); err != nil {
		t.Fatal(err)
	}
	r.Result, r.Reverted = "SUCCESS", false
	if checkNileVMResult(tx, actual) == nil {
		t.Fatal("unexpected local success accepted")
	}
}

// A deterministic unsupported opcode must leave a restorable prefix.
// Reopen only the test's temporary ledger. The caller still fails the
// replay at the original error even if this recovery check succeeds.
func checkNileRejectedReplay(t *testing.T, n *Node, dir string, closeReplay func(), rejected *core.Block, cause error) {
	t.Helper()
	before, err := n.Manager().NileSyncView().Snapshot()
	if err != nil || before.Head.Number != block.Number(rejected)-1 || !bytes.Equal(before.Head.ID[:], block.ParentHash(rejected)) {
		t.Fatalf("rejection %v did not preserve the parent: head #%d, err %v", cause, before.Head.Number, err)
	}
	closeReplay()
	store, err := db.OpenPebble(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	recovered := New(n.cfg, Options{Mode: ModeFullNode, P2PDisabled: true}, slog.Default())
	if err := recovered.openCommittedLedger(store); err != nil {
		t.Fatalf("reopen after %v: %v", cause, err)
	}
	m := recovered.Manager()
	check := func() {
		t.Helper()
		got, err := m.NileSyncView().Snapshot()
		if err != nil || got.GenesisID != before.GenesisID || got.Head != before.Head || got.Solid != before.Solid {
			t.Fatalf("recovery diverged after %v: head #%d, solid #%d, err %v", cause, got.Head.Number, got.Solid.Number, err)
		}
	}
	check()
	if err := m.PushBlock(rejected); !errors.Is(err, tvm.ErrStakingOpDeferred) || err.Error() != cause.Error() {
		t.Fatalf("replay changed rejection %v to %v", cause, err)
	}
	check()
	t.Logf("restored and retried with unchanged head #%d %x and solid #%d %x", before.Head.Number, before.Head.ID, before.Solid.Number, before.Solid.ID)
}
