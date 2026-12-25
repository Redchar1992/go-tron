package txidentity_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

const (
	archiveCount111    = 556
	archiveRawBytes111 = 93869
	archiveMaxRaw111   = 567
	archiveIDSum111    = "b57c9a742da33ff9224a39a0ed90b2ff64a5f7eaa25bdd827debdd7565bb7105"
)

var mainnetArchive111 = flag.Bool("g111-mainnet-archive", false, "verify the pinned mainnet raw_data and ordered TxID projections")

type blockMetadata111 struct {
	Number    int64  `json:"number"`
	BlockID   string `json:"blockID"`
	Timestamp int64  `json:"timestamp"`
}

// Decode only the fields selected by the supplied projection. Other values
// are not retained, interpreted, or used as transaction inputs. The stream
// hash covers the file for pinning, not any transaction or state computation.
func archiveProjection111(t *testing.T, filename, wantSHA string, out any) {
	t.Helper()
	const limit = 1 << 20
	path := filepath.Join("..", "..", "..", "test", "differential", "testdata", filename)
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		t.Fatalf("pinned file %s is not a bounded regular input", filename)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("pinned file %s is unavailable", filename)
	}
	defer f.Close()
	sum := sha256.New()
	reader := io.TeeReader(io.LimitReader(f, limit+1), sum)
	d := json.NewDecoder(reader)
	if d.Decode(out) != nil {
		t.Fatalf("invalid metadata or identity projection in %s", filename)
	}
	if _, err := d.Token(); err != io.EOF {
		t.Fatalf("trailing data or read error in %s", filename)
	}
	if fmt.Sprintf("%x", sum.Sum(nil)) != wantSHA {
		t.Fatalf("incorrect pin for %s", filename)
	}
	t.Logf("pinned projection source %s SHA-256 %s", filename, wantSHA)
}

func TestArchivedMainnetTxIdentity111(t *testing.T) {
	if !*mainnetArchive111 {
		t.Skip("pinned mainnet acceptance requires explicit -g111-mainnet-archive")
	}
	var archived struct {
		Network string `json:"network"`
		Block   struct {
			blockMetadata111
			Transactions []struct {
				RawDataHex string `json:"rawDataHex"`
				TxID       string `json:"txID"`
			} `json:"transactions"`
		} `json:"block"`
	}
	var ordered struct {
		Network string           `json:"network"`
		Child   blockMetadata111 `json:"child"`
		TxIDs   []string         `json:"txIDs"`
	}
	archiveProjection111(t, "contract_block.json",
		"26f53cd4b49d3def960040d73a93b50bbcc5bad035b6bbde7397a6c77e9a2815", &archived)
	archiveProjection111(t, "contract_block.target.json",
		"15bcb6282ec482f133d3909f438f52d01e1e8201bab1d24ab1b41ad6b3547f36", &ordered)
	child := blockMetadata111{86495208, "000000000527cfe8b6a608a53f567089b3792c7124280028ca61273a5c7a4eeb", 1790157951000}
	if archived.Network != "mainnet" || ordered.Network != archived.Network ||
		archived.Block.blockMetadata111 != child || ordered.Child != child ||
		len(archived.Block.Transactions) != archiveCount111 || len(ordered.TxIDs) != archiveCount111 {
		t.Fatal("incorrect projected archive metadata or ordered transaction count")
	}

	txs := make([]*core.Transaction, archiveCount111)
	original := make([][]byte, len(txs))
	marshal := proto.MarshalOptions{Deterministic: true}
	tot, largest := 0, 0
	actualSum, oracleSum := sha256.New(), sha256.New()
	for i, row := range archived.Block.Transactions {
		pos := i + 1
		wire, err := hex.DecodeString(row.RawDataHex)
		if err != nil || len(wire) == 0 {
			t.Fatalf("position %d: invalid archived raw_data projection", pos)
		}
		raw := new(core.TransactionRaw)
		if proto.Unmarshal(wire, raw) != nil {
			t.Fatalf("position %d: cannot decode native raw_data", pos)
		}
		roundTrip, err := marshal.Marshal(raw)
		if err != nil || !bytes.Equal(roundTrip, wire) {
			t.Fatalf("position %d: raw_data deterministic round-trip failed (%d archived, %d re-encoded bytes)",
				pos, len(wire), len(roundTrip))
		}
		actual, err := txidentity.RawID(raw)
		oracle := sha256.Sum256(wire)
		declared, e1 := hex.DecodeString(row.TxID)
		orderedID, e2 := hex.DecodeString(ordered.TxIDs[i])
		if err != nil || e1 != nil || e2 != nil || actual != oracle ||
			!bytes.Equal(declared, oracle[:]) || !bytes.Equal(orderedID, oracle[:]) {
			t.Fatalf("position %d: candidate, raw-wire hash and ordered ID projections do not agree", pos)
		}
		_, _ = actualSum.Write(actual[:])
		_, _ = oracleSum.Write(oracle[:])
		tot += len(wire)
		largest = max(largest, len(wire))
		txs[i], original[i] = &core.Transaction{RawData: raw}, wire
	}
	if tot != archiveRawBytes111 || largest != archiveMaxRaw111 ||
		fmt.Sprintf("%x", actualSum.Sum(nil)) != archiveIDSum111 ||
		fmt.Sprintf("%x", oracleSum.Sum(nil)) != archiveIDSum111 {
		t.Fatalf("archive aggregate differs: raw bytes=%d max=%d ordered hash=%x oracle=%x",
			tot, largest, actualSum.Sum(nil), oracleSum.Sum(nil))
	}
	recheck := func(t *testing.T) {
		t.Helper()
		if err := txidentity.CheckUnique(txs); err != nil {
			t.Fatalf("untouched archive batch failed the same identity check: %v", err)
		}
		for i, tx := range txs {
			encoded, err := marshal.Marshal(tx.RawData)
			if err != nil || !bytes.Equal(encoded, original[i]) || len(tx.Ret) != 0 || len(tx.Signature) != 0 {
				t.Fatalf("position %d: projected original was changed", i+1)
			}
		}
	}
	recheck(t)
	t.Logf("mainnet #%d id=%s time_ms=%d count=%d distinct=%d raw_bytes=%d max_bytes=%d ordered-ID-SHA256=%s",
		child.Number, child.BlockID, child.Timestamp, len(txs), len(txs), tot, largest, archiveIDSum111)
	t.Log("each candidate ID equals the independent original-wire hash and both ordered projections")
	for _, c := range []struct {
		name          string
		edit          func([]*core.Transaction, *testing.T)
		first, second int
	}{
		{"same-raw-different-ret", func(batch []*core.Transaction, t *testing.T) {
			batch[0] = &core.Transaction{RawData: proto.CloneOf(batch[0].RawData), Ret: []*core.Transaction_Result{{Fee: 1}}}
			batch[1] = &core.Transaction{RawData: proto.CloneOf(batch[0].RawData), Ret: []*core.Transaction_Result{{Fee: 2}}}
			a, e1 := marshal.Marshal(batch[0])
			b, e2 := marshal.Marshal(batch[1])
			if e1 != nil || e2 != nil || bytes.Equal(a, b) || !proto.Equal(batch[0].RawData, batch[1].RawData) {
				t.Fatal("synthetic ret variant must keep identical raw_data but change complete bytes")
			}
		}, 1, 2},
		{"nonadjacent", func(batch []*core.Transaction, _ *testing.T) {
			batch[len(batch)-1] = proto.CloneOf(batch[0])
		}, 1, archiveCount111},
		{"first-repeat-in-order", func(batch []*core.Transaction, _ *testing.T) {
			batch[223] = proto.CloneOf(batch[1])
			batch[len(batch)-1] = proto.CloneOf(batch[0])
		}, 2, 224},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidate := slices.Clone(txs)
			c.edit(candidate, t)
			var repeated *txidentity.DuplicateError
			if err := txidentity.CheckUnique(candidate); !errors.As(err, &repeated) ||
				repeated.First != c.first || repeated.Second != c.second {
				t.Fatalf("expected typed duplicate at %d and %d: %v", c.first, c.second, err)
			}
			recheck(t)
			t.Logf("positions %d and %d rejected; all %d untouched inputs pass again", c.first, c.second, len(txs))
		})
	}
	t.Run("missing-raw", func(t *testing.T) {
		candidate := slices.Clone(txs)
		candidate[100] = &core.Transaction{}
		var invalid *txidentity.RawDataError
		if err := txidentity.CheckUnique(candidate); !errors.As(err, &invalid) || invalid.Position != 101 ||
			!errors.Is(err, txidentity.ErrMissingRawData) {
			t.Fatalf("expected a missing raw_data error at position 101: %v", err)
		}
		recheck(t)
		t.Log("position 101 missing raw_data rejected; untouched inputs pass again")
	})
	t.Run("unencodable-raw", func(t *testing.T) {
		candidate := slices.Clone(txs)
		candidate[255] = &core.Transaction{RawData: unencodable111()}
		var invalid *txidentity.RawDataError
		var encoding *txidentity.EncodingError
		if err := txidentity.CheckUnique(candidate); !errors.As(err, &invalid) || invalid.Position != 256 ||
			!errors.As(err, &encoding) || errors.Unwrap(encoding) == nil {
			t.Fatalf("expected an encoding error at position 256: %v", err)
		}
		recheck(t)
		t.Log("position 256 raw_data encode error preserved; untouched inputs pass again")
	})
}
