package replay

import "testing"

func TestPriceAtKeepsMaintenanceBlockAtOldRate(t *testing.T) {
	const history = "0:100,1542607200000:20,1544724000000:10"
	for _, c := range []struct{ ts, want int64 }{{0, 0}, {1, 100}, {1542607199999, 100}, {1542607200000, 100}, {1542607200001, 20}, {1544724000000, 20}, {1544724000001, 10}} {
		v, err := PriceAt(history, c.ts)
		if v != c.want || (err != nil) != (c.want == 0) {
			t.Fatalf("%d: got %d %v, want %d", c.ts, v, err, c.want)
		}
	}
	for _, bad := range []string{"", "1:10", "0:0", "0:-1", "0:10,0:20", "0:10,2:10,1:20", "0:10,2:x", "0:10,", "0:10,9223372036854775808:1"} {
		if _, e := PriceAt(bad, 1); e == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
