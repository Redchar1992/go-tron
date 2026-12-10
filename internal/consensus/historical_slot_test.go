package consensus

import (
	"bytes"
	"testing"
)

// Parent is absolute slot 10. The first block after maintenance is slot 11 in
// the rotation even though its wall clock is absolute slot 13 (two skipped).
func TestMainnetContractBlockDPoSSlotEdges(t *testing.T) {
	row := make([]byte, 63)
	for i := 0; i < 3; i++ {
		row[21*i] = 0x41
		row[21*i+20] = byte(i + 1)
	}
	for _, c := range []struct {
		child      int64
		opt, maint bool
		want       int
	}{
		{32999, true, false, -1}, {33000, true, false, 3}, {33001, true, false, -1}, {36000, true, false, 1},
		{38999, true, true, -1}, {39000, true, true, 3}, {39001, true, true, -1}, {42000, true, true, 1},
		{32999, false, false, -1}, {33001, false, false, 3}, {33000, false, true, 2}, {38999, false, true, 2}, {39000, false, true, 3},
	} {
		w, e := MainnetScheduledWitness(row, 30000, c.child, c.opt, c.maint)
		if c.want < 0 {
			if e == nil {
				t.Errorf("accepted %+v", c)
			}
			continue
		}
		if e != nil || len(w) != 21 || int(w[20]) != c.want {
			t.Errorf("%+v: %x %v", c, w, e)
		}
	}
	for _, n := range []int{26, 27, 28} {
		active := make([]byte, n*21)
		for i := 0; i < n; i++ {
			active[i*21] = 0x41
			active[i*21+20] = byte(i + 1)
		}
		w, e := MainnetScheduledWitness(active, 30000, 33000, true, false)
		if (n <= 27 && (e != nil || !bytes.Equal(w, active[11*21:12*21]))) || (n == 28 && e == nil) {
			t.Fatalf("bad native schedule size %d: %v", n, e)
		}
	}
	for _, bad := range [][]byte{nil, row[:20], row[:22], append(bytes.Clone(row), row[:21]...), make([]byte, 28*21), make([]byte, 21)} {
		if _, e := MainnetScheduledWitness(bad, 30000, 33000, true, false); e == nil {
			t.Fatal("accepted invalid active witness list")
		}
	}
}
