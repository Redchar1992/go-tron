package nilewire_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
)

type cappedReader struct {
	r io.Reader
	n int
}

func (r cappedReader) Read(p []byte) (int, error) { return r.r.Read(p[:min(r.n, len(p))]) }

func wantError(t *testing.T, d *nilewire.Decoder, phase nilewire.Phase, want error) {
	t.Helper()
	if data, err := d.ReadFrame(phase); data != nil || !errors.Is(err, want) {
		t.Fatalf("phase %d: got %d bytes, err=%v; want no bytes, %v", phase, len(data), err, want)
	}
}

func TestSourceVarintVectors(t *testing.T) {
	for _, tc := range []struct {
		n      int
		prefix []byte
	}{
		{0, []byte{0x00}}, {5, []byte{0x05}}, {127, []byte{0x7f}},
		{128, []byte{0x80, 0x01}}, {300, []byte{0xac, 0x02}},
		{16384, []byte{0x80, 0x80, 0x01}}, {1 << 21, []byte{0x80, 0x80, 0x80, 0x01}},
	} {
		t.Run(fmt.Sprint(tc.n), func(t *testing.T) {
			body := bytes.Repeat([]byte{0xa5}, tc.n)
			if tc.n == 5 {
				body = []byte{1, 2, 3, 4, 5} // complete/split source fixture
			}
			segment := 1 // force short reads inside both prefix and body
			if tc.n > 300 {
				segment = 97
			}
			r := io.MultiReader(cappedReader{bytes.NewReader(tc.prefix), 1}, cappedReader{bytes.NewReader(body), segment})
			d := nilewire.NewDecoder(r)
			got, err := d.ReadFrame(nilewire.AfterHandshake)
			if err != nil || got == nil || !bytes.Equal(got, body) {
				t.Fatalf("decode %x: got len=%d, err=%v", tc.prefix, len(got), err)
			}
			wantError(t, d, nilewire.AfterHandshake, io.EOF)
			var w bytes.Buffer
			if err := nilewire.WriteFrame(&w, nilewire.AfterHandshake, body); err != nil ||
				w.Len() != tc.n+len(tc.prefix) || !bytes.Equal(w.Bytes()[:len(tc.prefix)], tc.prefix) ||
				!bytes.Equal(w.Bytes()[len(tc.prefix):], body) {
				t.Fatalf("write prefix %x, len=%d: %v", tc.prefix, w.Len(), err)
			}
			t.Logf("source vector len=%d prefix=%x; one complete frame then EOF", tc.n, tc.prefix)
		})
	}
}

func TestTwoFramesAtEverySplit(t *testing.T) {
	wire := []byte{2, 1, 2, 3, 3, 4, 5} // source's two-frame fixture
	for split := 0; split <= len(wire); split++ {
		d := nilewire.NewDecoder(io.MultiReader(bytes.NewReader(wire[:split]), bytes.NewReader(wire[split:])))
		first, e1 := d.ReadFrame(nilewire.BeforeHandshake)
		second, e2 := d.ReadFrame(nilewire.BeforeHandshake)
		if e1 != nil || e2 != nil || !bytes.Equal(first, []byte{1, 2}) || !bytes.Equal(second, []byte{3, 4, 5}) {
			t.Fatalf("split %d: got %x/%v and %x/%v", split, first, e1, second, e2)
		}
		first[0] = 0xff
		if second[0] != 3 || wire[1] != 1 {
			t.Fatal("payloads must be independent of one another and input")
		}
		wantError(t, d, nilewire.BeforeHandshake, io.EOF)
	}
	t.Log("two frames 020102 03030405: all 8 split points preserve order and ownership")
}

func TestPhaseLimitsAreExclusive(t *testing.T) {
	for _, tc := range []struct {
		phase     nilewire.Phase
		limit     int
		below, at []byte
	}{
		{nilewire.BeforeHandshake, 1024, []byte{0xff, 0x07}, []byte{0x80, 0x08}},
		{nilewire.AfterHandshake, 5 * 1024 * 1024, []byte{0xff, 0xff, 0xbf, 0x02}, []byte{0x80, 0x80, 0xc0, 0x02}},
	} {
		t.Run(fmt.Sprint(tc.limit), func(t *testing.T) {
			body := bytes.Repeat([]byte{0x42}, tc.limit)
			body[0], body[len(body)-2] = 0x20, 0xa5
			var w bytes.Buffer
			if err := nilewire.WriteFrame(&w, tc.phase, body[:tc.limit-1]); err != nil ||
				w.Len() != len(tc.below)+tc.limit-1 || !bytes.Equal(w.Bytes()[:len(tc.below)], tc.below) {
				t.Fatalf("write limit-1: len=%d err=%v", w.Len(), err)
			}
			d := nilewire.NewDecoder(io.MultiReader(bytes.NewReader(tc.below), bytes.NewReader(body[:tc.limit-1])))
			if p, err := d.ReadFrame(tc.phase); err != nil || !bytes.Equal(p, body[:tc.limit-1]) {
				t.Fatalf("read limit-1: len=%d err=%v", len(p), err)
			}
			wantError(t, d, tc.phase, io.EOF)
			// Rejection depends on the complete prefix, not on seeing a body.
			wantError(t, nilewire.NewDecoder(bytes.NewReader(tc.at)), tc.phase, nilewire.ErrFrameTooLarge)
			w.Reset()
			if err := nilewire.WriteFrame(&w, tc.phase, body); !errors.Is(err, nilewire.ErrFrameTooLarge) || w.Len() != 0 {
				t.Fatalf("write at limit: len=%d err=%v", w.Len(), err)
			}
			t.Logf("phase %d: %d (%x) accepted, %d (%x) rejected without payload", tc.phase, tc.limit-1, tc.below, tc.limit, tc.at)
		})
	}
}

func TestPhaseIsExplicitEvenWithPrefetch(t *testing.T) {
	// Opaque markers, not valid handshake messages. The next payload needs
	// the higher limit, even though the first had the 0xfd marker and the
	// buffered read may have already fetched both frames.
	first, next := []byte{0xfd, 0x20}, make([]byte, 1024)
	next[0] = 0x20
	var w bytes.Buffer
	if err := nilewire.WriteFrame(&w, nilewire.BeforeHandshake, first); err != nil {
		t.Fatal(err)
	}
	if err := nilewire.WriteFrame(&w, nilewire.AfterHandshake, next); err != nil {
		t.Fatal(err)
	}
	for _, advance := range []bool{false, true} {
		d := nilewire.NewDecoder(bytes.NewReader(w.Bytes()))
		wantError(t, d, 0, nilewire.ErrInvalidPhase)
		if got, err := d.ReadFrame(nilewire.BeforeHandshake); err != nil || !bytes.Equal(got, first) {
			t.Fatalf("opaque first payload changed: %x %v", got, err)
		}
		if advance {
			if got, err := d.ReadFrame(nilewire.AfterHandshake); err != nil || !bytes.Equal(got, next) {
				t.Fatalf("explicit phase, next payload length=%d, err=%v", len(got), err)
			}
			wantError(t, d, nilewire.AfterHandshake, io.EOF)
		} else {
			wantError(t, d, nilewire.BeforeHandshake, nilewire.ErrFrameTooLarge)
			wantError(t, d, nilewire.AfterHandshake, nilewire.ErrFrameTooLarge) // no same-stream recovery
		}
	}
}

func TestInvalidAndTruncatedFramesRequireNewStream(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire []byte
		want error
	}{
		{"empty", nil, io.EOF},
		{"partial_prefix_1", []byte{0x80}, io.ErrUnexpectedEOF},
		{"partial_prefix_2", []byte{0x80, 0x80}, io.ErrUnexpectedEOF},
		{"partial_prefix_3", []byte{0x80, 0x80, 0x80}, io.ErrUnexpectedEOF},
		{"partial_prefix_4", []byte{0x80, 0x80, 0x80, 0x80}, io.ErrUnexpectedEOF},
		{"prefix_only", []byte{5}, io.ErrUnexpectedEOF},
		{"body_truncated", []byte{5, 1, 2}, io.ErrUnexpectedEOF},
		{"five_byte_positive_over_limit", []byte{0x80, 0x80, 0x80, 0x80, 0x01}, nilewire.ErrFrameTooLarge},
		{"fifth_continuation", []byte{0x80, 0x80, 0x80, 0x80, 0x80, 1, 0x42}, nilewire.ErrInvalidLength},
		{"negative", []byte{0x80, 0x80, 0x80, 0x80, 0x08, 1, 0x42}, nilewire.ErrInvalidLength},
		{"cannot_wrap_to_zero", []byte{0x80, 0x80, 0x80, 0x80, 0x10, 1, 0x42}, nilewire.ErrInvalidLength},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := nilewire.NewDecoder(bytes.NewReader(tc.wire))
			wantError(t, d, nilewire.AfterHandshake, tc.want)
			wantError(t, d, nilewire.AfterHandshake, tc.want)
			fresh := nilewire.NewDecoder(bytes.NewReader([]byte{1, 0x42}))
			if p, err := fresh.ReadFrame(nilewire.BeforeHandshake); err != nil || !bytes.Equal(p, []byte{0x42}) {
				t.Fatalf("new stream did not recover: %x, %v", p, err)
			}
			t.Logf("wire=%x, no frame (%v), repeated call terminal; fresh 0142 -> 42", tc.wire, tc.want)
		})
	}
}

func TestNonMinimalButInRangeAndEmptyFrame(t *testing.T) {
	d := nilewire.NewDecoder(bytes.NewReader([]byte{0x81, 0, 0x42, 0}))
	if p, err := d.ReadFrame(nilewire.BeforeHandshake); err != nil || !bytes.Equal(p, []byte{0x42}) {
		t.Fatalf("nonminimal in-range prefix: %x %v", p, err)
	}
	if p, err := d.ReadFrame(nilewire.BeforeHandshake); err != nil || p == nil || len(p) != 0 {
		t.Fatalf("zero frame: %v %v", p, err)
	}
	wantError(t, d, nilewire.BeforeHandshake, io.EOF)
}

type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(p []byte) (int, error) { return f(p) }

type noProgress struct{}

func (noProgress) Read([]byte) (int, error) { return 0, nil }

func TestIOFailuresDoNotImplyProgress(t *testing.T) {
	wantError(t, nilewire.NewDecoder(noProgress{}), nilewire.BeforeHandshake, io.ErrNoProgress)
	wantError(t, nilewire.NewDecoder(io.MultiReader(bytes.NewReader([]byte{3, 1}), noProgress{})), nilewire.BeforeHandshake, io.ErrNoProgress)
	calls := 0
	w := writeFunc(func(p []byte) (int, error) {
		calls++
		return len(p) - 1, nil
	})
	if err := nilewire.WriteFrame(w, 0, []byte{1}); !errors.Is(err, nilewire.ErrInvalidPhase) || calls != 0 {
		t.Fatalf("invalid phase wrote bytes: calls=%d err=%v", calls, err)
	}
	if err := nilewire.WriteFrame(w, nilewire.BeforeHandshake, []byte{1}); !errors.Is(err, io.ErrShortWrite) || calls != 1 {
		t.Fatalf("partial prefix should not write body: calls=%d err=%v", calls, err)
	}
	fault := errors.New("body write broke")
	w = func(p []byte) (int, error) {
		calls++
		if calls == 2 {
			return len(p), nil // next stream's prefix
		}
		return 1, fault
	}
	if err := nilewire.WriteFrame(w, nilewire.BeforeHandshake, []byte{1, 2}); !errors.Is(err, fault) || calls != 3 {
		t.Fatalf("did not expose the write failure: calls=%d err=%v", calls, err)
	}
}
