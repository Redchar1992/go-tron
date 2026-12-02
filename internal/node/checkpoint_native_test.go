package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

func TestMainnetContractBlockCheckpointNativeRows(t *testing.T) {
	f, b := parentControl(t)
	tip := checkpoint.Anchor{Number: f.Number, ID: f.BlockID, Timestamp: f.Timestamp}
	address := signoffAddr(9)
	missing := signoffAddr(98)
	s := nativeStores{"account": {}, "account-asset": {}, "storage-row": {}, "contract": {}, "delegation": {}}
	storeAnchor(t, s, b)
	s.add("account", address, enc(t, &core.Account{Address: address, AssetOptimized: true, AssetV2: map[string]int64{"1000001": 17}}))
	s.add("properties", []byte("ALLOW_ASSET_OPTIMIZATION"), n64(1))
	for k, v := range map[string]int64{"1000001": 3, "1000002": 11} {
		s.add("account-asset", append(bytes.Clone(address), k...), n64(v))
	}
	s.add("account-asset", append(bytes.Clone(missing), "1000002"...), n64(999))
	s.add("delegation", []byte("7-"+hex.EncodeToString(address)+"-brokerage"), []byte{0, 0, 0, 13})
	dir := t.TempDir()
	saveStores(t, dir, s)
	baseline := fileTree(t, dir)
	p, e := checkpoint.Open(dir, tip)
	if e != nil {
		t.Fatal(e)
	}
	read := func(src *checkpoint.Snapshot) {
		t.Helper()
		b, e := src.Get(append([]byte("a/"), address...))
		var a core.Account
		if e != nil || proto.Unmarshal(b, &a) != nil || len(a.AssetV2) != 2 || a.AssetV2["1000001"] != 17 || a.AssetV2["1000002"] != 11 {
			t.Fatalf("optimized native balances %+v %v", a.AssetV2, e)
		}
		if _, e = src.Get(append([]byte("a/"), missing...)); !errors.Is(e, db.ErrNotFound) {
			t.Fatalf("known absent account: %v", e)
		}
		if _, e = src.Get(append(append([]byte("s/"), missing...), make([]byte, 32)...)); !errors.Is(e, db.ErrNotFound) {
			t.Fatalf("storage of genuinely absent parent contract: %v", e)
		}
		k := append(append([]byte("dg/bk/"), n64(7)...), address...)
		v, e := src.Get(k)
		if e != nil || !bytes.Equal(v, n64(13)) {
			t.Fatalf("native int -> long royalty %x %v", v, e)
		}
	}
	read(p)
	export := t.TempDir()
	proof, e := p.Export(export)
	if e != nil {
		t.Fatal(e)
	}
	q, e := checkpoint.Open(proof, tip)
	if e != nil {
		t.Fatal(e)
	}
	read(q)
	q.Close()
	// A stale source handle cannot certify a new manifest (even when the tip
	// rows stayed constant). Modify only a disposable control's metadata.
	manifest := filepath.Join(dir, "account", "CURRENT")
	now := time.Now().Add(2 * time.Hour)
	if e = os.Chtimes(manifest, now, now); e != nil {
		t.Fatal(e)
	}
	if e = p.Verify(); e == nil || !strings.Contains(e.Error(), "changed") {
		t.Fatalf("mutable raw source accepted: %v", e)
	}
	p.Close()
	if len(baseline) != len(fileTree(t, dir)) {
		t.Fatal("source file created or deleted")
	}
	wire, e := os.ReadFile(proof)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(export, strings.Repeat("0", 64)+".readset.json.gz")
	if e = os.WriteFile(path, wire, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = checkpoint.Open(path, tip); e == nil {
		t.Fatal("incorrect digest accepted")
	}
	// Neither a V2 checkpoint nor a nonempty V1 rollback store can silently be
	// ignored. Restore/merge such a snapshot using java-tron on a different copy.
	other := t.TempDir()
	saveStores(t, other, s)
	if e = os.MkdirAll(filepath.Join(other, "checkpoint", "0001"), 0700); e != nil {
		t.Fatal(e)
	}
	if _, e = checkpoint.Open(other, tip); e == nil || !strings.Contains(e.Error(), "v2") {
		t.Fatalf("v2 checkpoint accepted: %v", e)
	}
	other = t.TempDir()
	s.add("tmp", []byte("pending"), []byte("data"))
	saveStores(t, other, s)
	if _, e = checkpoint.Open(other, tip); e == nil || !strings.Contains(e.Error(), "v1") {
		t.Fatalf("v1 checkpoint accepted: %v", e)
	}
	delete(s, "tmp")
	// A RocksDB CURRENT can look like a LevelDB CURRENT; never try to convert
	// or repair it as a side effect of opening it.
	if e = os.WriteFile(filepath.Join(dir, "properties", "engine.properties"), []byte("ENGINE=ROCKSDB\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = checkpoint.Open(dir, tip); e == nil || !strings.Contains(e.Error(), "ROCKSDB") {
		t.Fatalf("wrong engine accepted: %v", e)
	}
	other = t.TempDir()
	tampered := proto.Clone(b).(*core.Block)
	tampered.Transactions = tampered.Transactions[:len(tampered.Transactions)-1]
	id, _ := hex.DecodeString(tip.ID)
	s.add("block", id, enc(t, tampered))
	saveStores(t, other, s)
	if _, e = checkpoint.Open(other, tip); e == nil || !strings.Contains(e.Error(), "Merkle") {
		t.Fatalf("bad parent body accepted: %v", e)
	}
}
