package state

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"testing"
)

func TestMainnetContractBlockNativeTransactionRingBounds(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		slot string
	}{{0, "0000"}, {65535, "ffff"}, {65536, "0000"}, {65537, "0001"}} {
		k, v, e := RecentTransactionRow(tc.n, nil)
		if e != nil || hex.EncodeToString(k) != tc.slot || string(v) != fmt.Sprintf(`{"num":%d,"transactionIds":[]}`, tc.n) {
			t.Fatalf("height %d: %x %q %v", tc.n, k, v, e)
		}
	}
	if _, _, e := RecentTransactionRow(-1, nil); e == nil {
		t.Fatal("negative height accepted")
	}
	for _, n := range []int{31, 32, 33} {
		id := bytes.Repeat([]byte{1}, n)
		_, _, e := RecentTransactionRow(1, [][]byte{id})
		_, f := TransactionIndexKey(id)
		if (e == nil) != (n == 32) || (f == nil) != (n == 32) {
			t.Fatalf("wrong ID width rule for %d", n)
		}
	}
}
