package checkpoint

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// TestOpenMarketPairPriceToOrderCustomComparator proves our read-only LevelDB
// reader opens java-tron's market_pair_price_to_order store using the exact
// "MarketOrderPriceComparator" name without comparator mismatch errors.
func TestOpenMarketPairPriceToOrderCustomComparator(t *testing.T) {
	dir := t.TempDir()
	storeDir := filepath.Join(dir, "market_pair_price_to_order")

	// Build a LevelDB database with java-tron's exact custom comparator.
	h, err := leveldb.OpenFile(storeDir, &opt.Options{
		Comparer: marketOrderPriceComparer{},
	})
	if err != nil {
		t.Fatalf("create market_pair_price_to_order: %v", err)
	}
	k1 := state.MarketCreatePairPriceKey([]byte("1000001"), []byte("_"), 100, 3_000_000) // price 30k
	k2 := state.MarketCreatePairPriceKey([]byte("1000001"), []byte("_"), 100, 1_000_000) // price 10k (lower!)
	v1, _ := proto.Marshal(&core.MarketOrderIdList{Head: []byte{1}, Tail: []byte{1}})
	v2, _ := proto.Marshal(&core.MarketOrderIdList{Head: []byte{2}, Tail: []byte{2}})
	if err := h.Put(k1, v1, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.Put(k2, v2, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	src := &tables{root: root, db: make(map[string]table)}
	defer src.close()

	ro, err := src.open("market_pair_price_to_order")
	if err != nil {
		t.Fatalf("open market_pair_price_to_order read-only: %v", err)
	}
	it := ro.NewIterator(nil, nil)
	defer it.Release()
	var keys [][]byte
	for it.First(); it.Valid(); it.Next() {
		keys = append(keys, bytes.Clone(it.Key()))
	}
	if err := it.Error(); err != nil {
		t.Fatalf("iterate: %v", err)
	}
	if len(keys) != 2 || !bytes.Equal(keys[0], k2) || !bytes.Equal(keys[1], k1) {
		t.Fatalf("unexpected custom-comparator order: got %d keys", len(keys))
	}
}
