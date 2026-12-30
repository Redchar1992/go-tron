package db

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"testing"
)

func mustGet(t *testing.T, d *Database, key string) string {
	t.Helper()
	v, err := d.Get([]byte(key))
	if err != nil {
		t.Fatalf("Get(%q) error: %v", key, err)
	}
	return string(v)
}

func assertMissing(t *testing.T, d *Database, key string) {
	t.Helper()
	if _, err := d.Get([]byte(key)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(%q): want ErrNotFound, got %v", key, err)
	}
}

func TestGetAtDepth(t *testing.T) {
	d := NewDatabase(NewMemKV())
	key := []byte("balance")
	put := func(value string) {
		t.Helper()
		if err := d.Put(key, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	put("base")
	d.BuildSession()
	put("solid")
	d.BuildSession()
	if err := d.Delete(key); err != nil {
		t.Fatal(err)
	}
	d.BuildSession()
	put("head")
	for depth, want := range []string{"base", "solid", "", "head"} {
		got, err := d.GetAtDepth(key, depth)
		if depth == 2 {
			if !errors.Is(err, ErrNotFound) || got != nil {
				t.Fatal("ignored tombstone")
			}
			continue
		}
		if err != nil || string(got) != want {
			t.Fatalf("depth %d: %q, %v", depth, got, err)
		}
		got[0] = '!'
		again, err := d.GetAtDepth(key, depth)
		if err != nil || string(again) != want {
			t.Fatal("leaked session buffer")
		}
	}
	for _, depth := range []int{-1, 4} {
		if _, err := d.GetAtDepth(key, depth); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatal("invalid depth treated as account evidence")
		}
	}
	if err := d.CommitBottomAtomic(1, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := d.GetAtDepth(key, 0); err != nil || string(got) != "solid" || mustGet(t, d, "balance") != "head" {
		t.Fatalf("flushed state %q, %v", got, err)
	}
}

func TestNoSessionWritesGoToBase(t *testing.T) {
	d := NewDatabase(NewMemKV())
	if err := d.Put([]byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, d, "a"); got != "1" {
		t.Fatalf("a = %q, want 1", got)
	}
	if d.Depth() != 0 {
		t.Fatalf("depth = %d, want 0", d.Depth())
	}
}

func TestRevokeDiscardsSessionWrites(t *testing.T) {
	base := NewMemKV()
	d := NewDatabase(base)
	_ = d.Put([]byte("a"), []byte("1")) // committed to base

	d.BuildSession()
	_ = d.Put([]byte("a"), []byte("2")) // overlay
	_ = d.Put([]byte("b"), []byte("9"))
	if got := mustGet(t, d, "a"); got != "2" {
		t.Fatalf("in-session a = %q, want 2", got)
	}
	if !d.Revoke() {
		t.Fatal("Revoke returned false")
	}
	if got := mustGet(t, d, "a"); got != "1" {
		t.Fatalf("after revoke a = %q, want 1 (base)", got)
	}
	assertMissing(t, d, "b")
}

func TestCommitFlushesToBase(t *testing.T) {
	base := NewMemKV()
	d := NewDatabase(base)
	d.BuildSession()
	_ = d.Put([]byte("a"), []byte("1"))
	_ = d.Delete([]byte("ghost")) // tombstone of absent key — harmless
	ok, err := d.Commit()
	if !ok || err != nil {
		t.Fatalf("Commit = (%v,%v)", ok, err)
	}
	if d.Depth() != 0 {
		t.Fatalf("depth = %d, want 0", d.Depth())
	}
	if v, err := base.Get([]byte("a")); err != nil || string(v) != "1" {
		t.Fatalf("base a = (%q,%v), want (1,nil)", v, err)
	}
}

func TestDeleteTombstoneHidesBaseValue(t *testing.T) {
	base := NewMemKV()
	_ = base.Put([]byte("a"), []byte("1"))
	d := NewDatabase(base)
	d.BuildSession()
	_ = d.Delete([]byte("a"))
	assertMissing(t, d, "a") // tombstone hides base value
	if has, _ := d.Has([]byte("a")); has {
		t.Fatal("Has(a) = true through tombstone, want false")
	}
	d.Revoke()
	if got := mustGet(t, d, "a"); got != "1" {
		t.Fatalf("after revoke a = %q, want 1", got)
	}
}

func TestNestedSessionsCommitMergesIntoParent(t *testing.T) {
	base := NewMemKV()
	d := NewDatabase(base)

	d.BuildSession() // outer
	_ = d.Put([]byte("a"), []byte("outer"))

	d.BuildSession() // inner
	_ = d.Put([]byte("a"), []byte("inner"))
	_ = d.Put([]byte("b"), []byte("innerB"))
	if got := mustGet(t, d, "a"); got != "inner" {
		t.Fatalf("a = %q, want inner", got)
	}

	if ok, _ := d.Commit(); !ok { // merge inner -> outer
		t.Fatal("inner commit false")
	}
	if d.Depth() != 1 {
		t.Fatalf("depth = %d, want 1", d.Depth())
	}
	// base untouched while outer still open
	if base.Len() != 0 {
		t.Fatalf("base len = %d, want 0 (outer not committed)", base.Len())
	}
	if got := mustGet(t, d, "a"); got != "inner" {
		t.Fatalf("a after inner-commit = %q, want inner (merged into outer)", got)
	}

	if ok, _ := d.Commit(); !ok { // flush outer -> base
		t.Fatal("outer commit false")
	}
	if got, _ := base.Get([]byte("a")); string(got) != "inner" {
		t.Fatalf("base a = %q, want inner", got)
	}
	if got, _ := base.Get([]byte("b")); string(got) != "innerB" {
		t.Fatalf("base b = %q, want innerB", got)
	}
}

func TestNestedRevokeInnerKeepsOuter(t *testing.T) {
	d := NewDatabase(NewMemKV())
	d.BuildSession()
	_ = d.Put([]byte("a"), []byte("outer"))
	d.BuildSession()
	_ = d.Put([]byte("a"), []byte("inner"))
	d.Revoke() // drop inner only
	if got := mustGet(t, d, "a"); got != "outer" {
		t.Fatalf("a = %q, want outer (inner revoked, outer kept)", got)
	}
	if d.Depth() != 1 {
		t.Fatalf("depth = %d, want 1", d.Depth())
	}
}

func TestCommitRevokeOnEmptyStackReportFalse(t *testing.T) {
	d := NewDatabase(NewMemKV())
	if ok, _ := d.Commit(); ok {
		t.Fatal("Commit on empty stack returned true")
	}
	if d.Revoke() {
		t.Fatal("Revoke on empty stack returned true")
	}
}

func TestCommitAllAtomicIncludesHeadMarker(t *testing.T) {
	base := NewMemKV()
	d := NewDatabase(base)
	d.BuildSession()
	if err := d.Put([]byte("state/account"), []byte("balance")); err != nil {
		t.Fatal(err)
	}
	if err := d.CommitAllAtomic([]Mutation{{Key: []byte("meta/chain/head"), Value: []byte("block-1")}}); err != nil {
		t.Fatal(err)
	}
	if d.Depth() != 0 {
		t.Fatalf("depth = %d, want 0", d.Depth())
	}
	for key, want := range map[string]string{"state/account": "balance", "meta/chain/head": "block-1"} {
		got, err := base.Get([]byte(key))
		if err != nil || string(got) != want {
			t.Fatalf("base[%q] = %q/%v, want %q", key, got, err, want)
		}
	}
}

func TestCommitBottomAtomicKeepsTopRevocable(t *testing.T) {
	base := NewMemKV()
	d := NewDatabase(base)
	for i, val := range []string{"v1", "v2", "v3"} {
		d.BuildSession()
		if err := d.Put([]byte("k"), []byte(val)); err != nil {
			t.Fatal(err)
		}
		if err := d.Put([]byte(val), []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.CommitBottomAtomic(2, []Mutation{{Key: []byte("meta/chain/head"), Value: []byte("b2")}}); err != nil {
		t.Fatalf("CommitBottomAtomic: %v", err)
	}
	if d.Depth() != 1 {
		t.Fatalf("depth = %d, want 1", d.Depth())
	}
	if got, _ := base.Get([]byte("k")); string(got) != "v2" {
		t.Fatalf("base[k] = %q, want v2", got)
	}
	if got, _ := base.Get([]byte("meta/chain/head")); string(got) != "b2" {
		t.Fatalf("base[head] = %q, want b2", got)
	}
	if _, err := base.Get([]byte("v3")); err != ErrNotFound {
		t.Fatalf("top session leaked into base: err=%v", err)
	}
	if got := mustGet(t, d, "k"); got != "v3" {
		t.Fatalf("overlay[k] = %q, want v3", got)
	}
	d.Revoke()
	if got := mustGet(t, d, "k"); got != "v2" {
		t.Fatalf("after revoke overlay[k] = %q, want v2", got)
	}
}

func TestDatabaseOverlayEquivalence(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	base := NewMemKV()
	d := NewDatabase(base)

	type refEntry struct {
		val []byte
		del bool
	}
	refBase := map[string][]byte{}
	var refSessions []map[string]refEntry

	refGet := func(k string) ([]byte, bool) {
		for i := len(refSessions) - 1; i >= 0; i-- {
			if e, ok := refSessions[i][k]; ok {
				if e.del {
					return nil, false
				}
				return e.val, true
			}
		}
		v, ok := refBase[k]
		return v, ok
	}
	refHasOverlay := func(k string) bool {
		for i := len(refSessions) - 1; i >= 0; i-- {
			if _, ok := refSessions[i][k]; ok {
				return true
			}
		}
		return false
	}

	keys := []string{"k0", "k1", "k2", "k3", "k4", "k5", "k6", "k7"}
	checkAll := func(step int) {
		t.Helper()
		if d.Depth() != len(refSessions) {
			t.Fatalf("step %d: depth = %d, want %d", step, d.Depth(), len(refSessions))
		}
		for _, k := range keys {
			wantV, wantOK := refGet(k)
			gotV, err := d.Get([]byte(k))
			if wantOK {
				if err != nil || !bytes.Equal(gotV, wantV) {
					t.Fatalf("step %d: Get(%q) = (%q, %v), want (%q, nil)", step, k, gotV, err, wantV)
				}
			} else if !errors.Is(err, ErrNotFound) {
				t.Fatalf("step %d: Get(%q) = (%q, %v), want ErrNotFound", step, k, gotV, err)
			}
			gotHas, err := d.Has([]byte(k))
			if err != nil || gotHas != wantOK {
				t.Fatalf("step %d: Has(%q) = (%v, %v), want (%v, nil)", step, k, gotHas, err, wantOK)
			}
			if gotOv := d.HasOverlay([]byte(k)); gotOv != refHasOverlay(k) {
				t.Fatalf("step %d: HasOverlay(%q) = %v, want %v", step, k, gotOv, refHasOverlay(k))
			}
		}
	}

	for step := 0; step < 1500; step++ {
		k := keys[rng.Intn(len(keys))]
		v := []byte(fmt.Sprintf("v-%d", step))
		switch op := rng.Intn(10); op {
		case 0, 1: // BuildSession
			if len(refSessions) < 12 {
				d.BuildSession()
				refSessions = append(refSessions, map[string]refEntry{})
			}
		case 2, 3: // Put
			if err := d.Put([]byte(k), v); err != nil {
				t.Fatal(err)
			}
			if len(refSessions) == 0 {
				refBase[k] = v
			} else {
				refSessions[len(refSessions)-1][k] = refEntry{val: v}
			}
		case 4: // Delete
			if err := d.Delete([]byte(k)); err != nil {
				t.Fatal(err)
			}
			if len(refSessions) == 0 {
				delete(refBase, k)
			} else {
				refSessions[len(refSessions)-1][k] = refEntry{del: true}
			}
		case 5: // Commit
			ok, err := d.Commit()
			if err != nil {
				t.Fatal(err)
			}
			if ok != (len(refSessions) > 0) {
				t.Fatalf("step %d: Commit ok=%v, len=%d", step, ok, len(refSessions))
			}
			if len(refSessions) > 0 {
				top := refSessions[len(refSessions)-1]
				refSessions = refSessions[:len(refSessions)-1]
				if len(refSessions) > 0 {
					for tk, te := range top {
						refSessions[len(refSessions)-1][tk] = te
					}
				} else {
					for tk, te := range top {
						if te.del {
							delete(refBase, tk)
						} else {
							refBase[tk] = te.val
						}
					}
				}
			}
		case 6: // Revoke
			ok := d.Revoke()
			if ok != (len(refSessions) > 0) {
				t.Fatalf("step %d: Revoke ok=%v, len=%d", step, ok, len(refSessions))
			}
			if len(refSessions) > 0 {
				refSessions = refSessions[:len(refSessions)-1]
			}
		case 7: // CommitBottomAtomic
			if len(refSessions) >= 2 {
				cnt := 1 + rng.Intn(len(refSessions)-1)
				if err := d.CommitBottomAtomic(cnt, nil); err != nil {
					t.Fatal(err)
				}
				for _, s := range refSessions[:cnt] {
					for tk, te := range s {
						if te.del {
							delete(refBase, tk)
						} else {
							refBase[tk] = te.val
						}
					}
				}
				refSessions = refSessions[cnt:]
			}
		case 8: // ReplaceSessions (failing rollback)
			drop := 0
			if len(refSessions) > 0 {
				drop = rng.Intn(len(refSessions) + 1)
			}
			_ = d.ReplaceSessions(drop, func() error {
				d.BuildSession()
				_ = d.Put([]byte(k), []byte("temp"))
				_ = d.Delete([]byte("k0"))
				return errors.New("abort branch")
			})
		case 9: // ReplaceSessions (succeeding)
			drop := 0
			if len(refSessions) > 0 {
				drop = rng.Intn(len(refSessions) + 1)
			}
			if err := d.ReplaceSessions(drop, func() error {
				d.BuildSession()
				return d.Put([]byte(k), v)
			}); err != nil {
				t.Fatal(err)
			}
			refSessions = refSessions[:len(refSessions)-drop]
			refSessions = append(refSessions, map[string]refEntry{k: {val: v}})
		}
		checkAll(step)
	}
}
