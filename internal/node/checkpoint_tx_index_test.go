package node

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

func checkChildTxIndexControls(t *testing.T, fixture, parent string, good nativeStores, child replay.BlockFixture) {
	t.Helper()
	first, e := hex.DecodeString(child.Transactions[0].TxID)
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		name, table string
		key, val    []byte
	}{
		{"wrong native height", "trans", first, n64(child.Number - 1)},
		{"missing native inclusion", "trans", first, nil},
		{"same IDs in reversed order", "recent-transaction", n64(child.Number)[6:], []byte(fmt.Sprintf(`{"num":%d,"transactionIds":["%s","%s"]}`, child.Number, child.Transactions[1].TxID, child.Transactions[0].TxID))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := maps.Clone(good)
			s[tc.table] = maps.Clone(good[tc.table])
			if tc.val == nil {
				delete(s[tc.table], string(tc.key))
			} else {
				s.add(tc.table, tc.key, tc.val)
			}
			dir := t.TempDir()
			saveStores(t, dir, s)
			if _, e := CheckpointPreflightFile(fixture, parent, dir, ""); e == nil || !strings.Contains(e.Error(), "transaction-index row") {
				t.Fatalf("preflight missed bad child index: %v", e)
			}
			r, e := CheckpointReplayFile(fixture, parent, dir)
			if e == nil || r.AcceptedTransactions != 2 || r.ChildKeysChecked != r.ChildKeysMatched+1 || r.TransactionIndex == nil || r.TransactionIndex.ChildRowsChecked != 3 || r.TransactionIndex.ChildRowsMatched != 2 {
				t.Fatalf("native index mismatch accepted or misreported: %v", e)
			}
		})
	}
}

// Run the genuine Manager with the strict parent reader. A different signature and ret
// change the Merkle leaf but must not conceal an earlier transaction with identical raw_data.
func checkIndexRollback(t *testing.T, p replay.BlockFixture, parent, child *core.Block, dir string, signer *crypto.BlockSigner) {
	t.Helper()
	src, e := checkpoint.Open(dir, checkpoint.Anchor{Number: p.Number, ID: p.BlockID, Timestamp: p.Timestamp})
	if e != nil {
		t.Fatal(e)
	}
	defer src.Close()
	o := &checkpointOverlay{Snapshot: src, read: map[string]bool{}, writes: map[string]db.Mutation{}}
	m := NewManager(db.NewDatabase(o), 0)
	m.checkpointAdmission = true
	if e = m.khaos.Start(parent); e != nil {
		t.Fatal(e)
	}
	bad := proto.Clone(child).(*core.Block)
	second := proto.Clone(bad.Transactions[0]).(*core.Transaction)
	second.Signature[0][64] += 27 // same signer, different signed wire
	second.Ret[0].ContractRet = core.Transaction_Result_OUT_OF_ENERGY
	bad.Transactions[1] = second
	signChild := func(b *core.Block) {
		t.Helper()
		h := b.BlockHeader
		h.RawData.TxTrieRoot, e = block.CalcTxTrieRoot(b.Transactions)
		if e != nil {
			t.Fatal(e)
		}
		hash, e := block.HeaderRawHash(h.RawData)
		if e != nil {
			t.Fatal(e)
		}
		h.WitnessSignature, e = signer.Sign(hash)
		if e != nil {
			t.Fatal(e)
		}
	}
	signChild(bad)
	first := bad.Transactions[0]
	var op core.TransferContract
	if e = first.RawData.Contract[0].Parameter.UnmarshalTo(&op); e != nil {
		t.Fatal(e)
	}
	before, e := m.state.Accounts.Get(op.OwnerAddress)
	if e != nil {
		t.Fatal(e)
	}
	n := bad.BlockHeader.RawData.Number
	ringKey := state.RecentTransactionKey(n64(n)[6:])
	prior, e := m.db.Get(ringKey)
	if e != nil {
		t.Fatal(e)
	}
	id := sha256.Sum256(enc(t, first.RawData))
	// Correct witness signature, but use a different key for the VM
	// transaction. No earlier index, history write or payer change can survive.
	unauthorized := proto.CloneOf(child)
	signCheckpointTx(t, unauthorized.Transactions[1], 11)
	signChild(unauthorized)
	if err := m.PushBlock(unauthorized); err == nil || !strings.Contains(err.Error(), "tx 1") || !strings.Contains(err.Error(), "permission") || m.db.Depth() != 0 || len(o.writes) != 0 || m.Head().Num != p.Number {
		t.Fatalf("invalid second signer accepted or not rolled back: %v", err)
	}
	if err := m.state.RequireUnseenTransaction(id[:]); err != nil {
		t.Fatal("permission rejection indexed first transaction", err)
	}
	if a, err := m.state.Accounts.Get(op.OwnerAddress); err != nil || !proto.Equal(before, a) {
		t.Fatal("permission rejection changed payer", err)
	}
	expired := proto.CloneOf(child)
	expired.Transactions[1].RawData.Expiration = p.Timestamp + 8999
	signCheckpointTx(t, expired.Transactions[1], 12)
	signChild(expired)
	if err := m.PushBlock(expired); err == nil || !strings.Contains(err.Error(), "tx 1: transaction expiration") || len(o.writes) != 0 || m.Head().Num != p.Number || m.db.Depth() != 0 {
		t.Fatalf("expired second transaction accepted or not rolled back: %v", err)
	}
	if err := m.state.RequireUnseenTransaction(id[:]); err != nil {
		t.Fatal("index survived expiration rejection", err)
	}
	e = m.PushBlock(bad)
	if e == nil || !strings.Contains(e.Error(), "tx 1: duplicate transaction "+hex.EncodeToString(id[:])) || src.Fault() != nil {
		t.Fatalf("wrong intra-block rejection: %v / %v", e, src.Fault())
	}
	after, e := m.state.Accounts.Get(op.OwnerAddress)
	if e != nil || !proto.Equal(before, after) {
		t.Fatal("first payer changed after rejected block")
	}
	now, e := m.db.Get(ringKey)
	if e != nil || !bytes.Equal(prior, now) || m.Head().Num != p.Number || m.db.Depth() != 0 || len(o.writes) != 0 {
		t.Fatal("failed block advanced native ring, head or committed state")
	}
	if e = m.state.RequireUnseenTransaction(id[:]); e != nil {
		t.Fatal("earlier index write survived rejection:", e)
	}
	// A consensus-included VM fault, unlike a rejected transaction, gets an
	// index. Reuse the reverted Manager; tx 0 must be admissible again.
	valid := proto.Clone(child).(*core.Block)
	valid.Transactions[1].RawData.FeeLimit = 0
	valid.Transactions[1].Ret[0].ContractRet = core.Transaction_Result_OUT_OF_ENERGY
	signCheckpointTx(t, valid.Transactions[1], 12)
	signChild(valid)
	var execs []*actuator.Receipt
	m.SetReceiptSink(func(_ int64, rs []*actuator.Receipt) { execs = rs })
	if e = m.PushBlock(valid); e != nil || len(execs) != 1 || execs[0].Result != "OUT_OF_ENERGY" {
		t.Fatalf("zero-budget VM control not included: %v (%+v)", e, execs)
	}
	failedID := sha256.Sum256(enc(t, valid.Transactions[1].RawData))
	faultKey, e := state.TransactionIndexKey(failedID[:])
	if e != nil {
		t.Fatal(e)
	}
	val, e := m.db.Get(faultKey)
	if e != nil || !bytes.Equal(val, n64(n)) {
		t.Fatalf("included VM failure was not indexed: %x %v", val, e)
	}

}

// Re-seal portable controls to separate unknown data (cannot export a prefix) from a
// genuinely present record (clean rejection before fees, even for legacy full-wire values).
func checkIndexReadSets(t *testing.T, fixture, parent, id string, signed *core.Transaction) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		row     []byte
		missing bool
	}{
		{"uncaptured transaction index key", nil, true},
		{"previously included height", n64(42), false},
		{"legacy non-height transaction capsule", enc(t, signed), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp, e := os.Open(parent)
			if e != nil {
				t.Fatal(e)
			}
			defer fp.Close()
			z, e := gzip.NewReader(fp)
			if e != nil {
				t.Fatal(e)
			}
			defer z.Close()
			var pack map[string]json.RawMessage
			if e = json.NewDecoder(z).Decode(&pack); e != nil {
				t.Fatal(e)
			}
			var points map[string]json.RawMessage
			if e = json.Unmarshal(pack["points"], &points); e != nil {
				t.Fatal(e)
			}
			k := "trans:" + id
			if v, ok := points[k]; !ok || string(v) != "null" {
				t.Fatal("original native disk lookup did not record an explicit absence")
			}
			want := "duplicate transaction " + id
			if tc.missing {
				delete(points, k)
				want = "unknown checkpoint point " + k
			} else {
				points[k], e = json.Marshal(tc.row)
				if e != nil {
					t.Fatal(e)
				}
			}
			pack["points"], e = json.Marshal(points)
			if e != nil {
				t.Fatal(e)
			}
			path := writeControlReadSet(t, pack)
			r, e := CheckpointReplayExport(fixture, path, "", t.TempDir())
			if e == nil || !strings.Contains(e.Error(), want) || r.AcceptedTransactions != 0 || r.BillsChecked != 0 || r.TransactionIndex != nil || (r.ParentReadSet == "") != tc.missing {
				t.Fatalf("incorrect strict admission/coverage: err=%v applied=%d bills=%d prefix=%q", e, r.AcceptedTransactions, r.BillsChecked, r.ParentReadSet)
			}
		})
	}
}
