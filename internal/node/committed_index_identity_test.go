package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

type committedIndexFault113 struct {
	*auditedMemKV112
	key   []byte
	cause error
	hits  int
}

func (s *committedIndexFault113) Get(key []byte) ([]byte, error) {
	if bytes.Equal(key, s.key) {
		s.hits++
		s.txiReads = append(s.txiReads, string(key))
		return nil, s.cause
	}
	return s.auditedMemKV112.Get(key)
}

func TestCommittedIndexIdentity113(t *testing.T) {
	t.Run("same-raw-different-ret-first-repeat", func(t *testing.T) {
		txsets := chainTxs112()
		a, b := txsets[2][0], txsets[2][1]
		aLate, bEarly := proto.CloneOf(a), proto.CloneOf(b)
		aLate.Ret[0].Fee++
		bEarly.Ret[0].Fee++
		for _, pair := range [][2]*core.Transaction{{a, aLate}, {b, bEarly}} {
			original, variant := nativeBytes112(t, pair[0]), nativeBytes112(t, pair[1])
			if !bytes.Equal(indexKey112(t, pair[0]), indexKey112(t, pair[1])) ||
				sha256.Sum256(original) == sha256.Sum256(variant) {
				t.Fatal("fixture must keep the raw ID and change the full-transaction leaf")
			}
		}
		// B repeats before A, even though A's first occurrence is earlier.
		txsets[2] = append(txsets[2], bEarly, aLate)
		f := image112(t, true, txsets...)
		s := f.audit(t)
		base, err := loadCommittedBoundary(s)
		key := f.rows[2][1]
		want := fmt.Sprintf("node: committed head %x height 2 tx 2 duplicates index ID %x of tx 1",
			f.ids[2], key[len("txi/"):])
		if base != nil || err == nil || err.Error() != want {
			t.Fatalf("first repeated raw ID: got boundary=%t err=%v", base != nil, err)
		}
		requireIndexReads112(t, s, f.rows[2][:2]...)
		t.Logf("A,B,B,A with differing ret: %v; only the first two rows were read", err)
	})

	for _, mode := range []string{"missing-row", "wrong-height"} {
		t.Run(mode+"-before-missing-raw", func(t *testing.T) {
			txsets := chainTxs112()
			txsets[2][1].RawData = nil
			f := image112(t, true, txsets...)
			key := f.rows[2][0]
			id := key[len("txi/"):]
			want := fmt.Sprintf("node: committed head %x height 2 tx 0 index row %x", f.ids[2], id)
			if mode == "missing-row" {
				if err := f.store.Delete(key); err != nil {
					t.Fatal(err)
				}
				want += ": " + db.ErrNotFound.Error()
			} else {
				if err := f.store.Put(key, binary.BigEndian.AppendUint64(nil, 1)); err != nil {
					t.Fatal(err)
				}
				want += " has invalid height encoding (got height 1, want 2)"
			}

			s := f.audit(t)
			base, err := loadCommittedBoundary(s)
			if base != nil || err == nil || err.Error() != want ||
				errors.Is(err, db.ErrNotFound) != (mode == "missing-row") ||
				errors.Is(err, txidentity.ErrMissingRawData) {
				t.Fatalf("prior index row must fail before the next raw_data is checked: boundary=%t err=%v", base != nil, err)
			}
			requireIndexReads112(t, s, key)
			t.Logf("first error unchanged: %v; no read for tx 1", err)
		})
	}

	t.Run("encoding-failure-direct-object", func(t *testing.T) {
		f := image112(t, true, chainTxs112()...)
		candidate := proto.CloneOf(f.blocks[1])
		candidate.Transactions[1].RawData.Contract = []*core.Transaction_Contract{
			{Parameter: &anypb.Any{TypeUrl: string([]byte{0xff})}},
		}
		// This unencodable object is never serialized or inserted into KV.
		// Exercise only the index checker, not a presumed wire-decoding path.
		frozen := proto.CloneOf(candidate)
		s := f.audit(t)
		err := checkCommittedBlockIndex(s, "ancestor", f.ids[1][:], candidate)
		var encode *txidentity.EncodingError
		want := fmt.Sprintf("node: committed ancestor %x height 1 tx 1: cannot encode transaction raw_data", f.ids[1])
		if !errors.As(err, &encode) || errors.Unwrap(encode) == nil || err.Error() != want ||
			!proto.Equal(frozen, candidate) {
			t.Fatalf("typed encoding failure or input preservation lost: %v", err)
		}
		requireIndexReads112(t, s, f.rows[1][0])
		t.Logf("direct object only: %v; no row read for tx 1, object unchanged", err)
	})

	t.Run("ancestor-read-fault-then-recovery", func(t *testing.T) {
		f := image112(t, true, chainTxs112()...)
		audit := f.audit(t)
		key := f.rows[1][1]
		cause := errors.New("synthetic committed index read failure")
		fault := &committedIndexFault113{auditedMemKV112: audit, key: key, cause: cause}
		base, err := loadCommittedBoundary(fault)
		if err != nil {
			t.Fatal(err)
		}
		requireBoundary112(t, f, base, true)
		requireIndexReads112(t, audit, f.rows[2]...)
		bodies, available, err := loadCanonicalBlocks(fault, base)
		want := fmt.Sprintf("node: committed ancestor %x height 1 tx 1 index row %x: %v",
			f.ids[1], key[len("txi/"):], cause)
		if bodies != nil || !available || !errors.Is(err, cause) || err.Error() != want || fault.hits != 1 {
			t.Fatalf("read fault escaped or changed: bodies=%d available=%t hits=%d err=%v", len(bodies), available, fault.hits, err)
		}
		requireBoundary112(t, f, base, true)
		requireIndexReads112(t, audit, append(append([][]byte(nil), f.rows[2]...), f.rows[1]...)...)
		t.Logf("read order head tx 0,1 then ancestor tx 0,1; no partial bodies: %v", err)
		healthyBoundary112(t, f)
		t.Log("same original MemKV reopened without the injected read fault")
	})
}
