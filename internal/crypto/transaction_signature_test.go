package crypto

import "testing"

func TestTransactionRecoveryHeader(t *testing.T) {
	for v := 0; v < 256; v++ {
		id, ok := transactionRecoveryID(byte(v))
		var want byte
		switch {
		case v <= 7:
			want = byte(v % 4)
		case v >= 27 && v <= 34:
			want = byte((v - 27) % 4)
		default:
			if ok {
				t.Errorf("accepted %d", v)
			}
			continue
		}
		if !ok || id != want {
			t.Errorf("%d: got %d,%v want %d", v, id, ok, want)
		}
	}
}
