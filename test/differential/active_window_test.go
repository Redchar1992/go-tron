package differential

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/replay"
)

const (
	activeWindowStart = 86495008
	activeWindowEnd   = 86496507
	activeWindowStep  = 500
)

// The two publishers use different log ordinals: global to a block on the
// JSON-RPC and local to a transaction on the native archive. Keep every
// event in its original order; don't join on ordinal alone or deduplicate
// two identical events in the same transaction.
type windowEvent struct {
	Height, Seconds      int64
	Block                string
	Index                int64
	ID, From, To, Amount string
}

type streamBlock struct {
	Header struct {
		Number, Timestamp int64
		Hash, ParentHash  string
	}
	Transactions []struct {
		TransactionIndex *int64
		Hash             string
	}
	Logs []struct {
		TransactionIndex, LogIndex *int64
		Address, Data              string
		Topics                     []string
	}
}

func checkActiveWindow(t *testing.T, f *replay.ContractBlockFixture, m *holderLedger, rpc []windowEvent, expected int) {
	t.Helper()
	file, err := os.Open("testdata/" + m.WindowEvidence)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	body, err := io.ReadAll(io.LimitReader(z, 8<<20))
	if err != nil || len(body) >= 8<<20 || fmt.Sprintf("%x", sha256.Sum256(body)) != m.WindowSHA256 {
		t.Fatal("unbound independent transfer window", err)
	}
	var stream struct {
		SchemaVersion int
		Endpoint      string
		Pages         []struct {
			Query  map[string]any
			SHA256 string
			Blocks []json.RawMessage
		}
	}
	if err = json.Unmarshal(body, &stream); err != nil || stream.SchemaVersion != 1 || stream.Endpoint != "https://portal.sqd.dev/datasets/tron-mainnet/stream" || len(stream.Pages) != 3 {
		t.Fatal("unbound archive pages", err)
	}
	const contract = "a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	topics := make([]string, 0, len(m.Holders))
	for _, holder := range m.Holders {
		topics = append(topics, strings.Repeat("0", 24)+holder.Hex[2:])
	}
	slices.Sort(topics)
	linked, err := f.HistoryHeaders()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]string{f.Block.Number: f.Block.BlockID}
	var lastID string
	var lastMS int64
	for _, h := range linked {
		if h.RawData.Number < activeWindowStart-1 {
			continue
		}
		id, e := block.IDFromHeaderRaw(h.RawData)
		if e != nil {
			t.Fatal(e)
		}
		if h.RawData.Number == activeWindowStart-1 {
			lastID, lastMS = hex.EncodeToString(id), h.RawData.Timestamp
			continue
		}
		ids[h.RawData.Number] = hex.EncodeToString(id)
	}
	if lastID == "" || len(ids) != int(f.Block.Number)-activeWindowStart+1 {
		t.Fatal("incomplete header coverage")
	}
	var count int
	for i, page := range stream.Pages {
		first := activeWindowStart + i*activeWindowStep
		match := func(key string) map[string]any {
			return map[string]any{"address": []string{contract}, "topic0": []string{m.Topic0}, key: topics, "transaction": true}
		}
		want, _ := json.Marshal(map[string]any{"type": "tron", "fromBlock": first, "toBlock": first + activeWindowStep - 1, "includeAllBlocks": true,
			"fields": map[string]any{"block": map[string]bool{"number": true, "timestamp": true, "hash": true, "parentHash": true},
				"log":         map[string]bool{"transactionIndex": true, "logIndex": true, "address": true, "data": true, "topics": true},
				"transaction": map[string]bool{"transactionIndex": true, "hash": true}},
			"logs": []any{match("topic1"), match("topic2")}})
		got, e := json.Marshal(page.Query)
		if e != nil || !bytes.Equal(got, want) || len(page.Blocks) != activeWindowStep {
			t.Fatalf("missing or incorrect query/page at %d", first)
		}
		// The source is compact NDJSON with one LF per block. Preserve the
		// original field order, including fields not projected into streamBlock.
		digest := sha256.New()
		for offset, raw := range page.Blocks {
			digest.Write(raw)
			digest.Write([]byte{'\n'})
			var b streamBlock
			if err := json.Unmarshal(raw, &b); err != nil {
				t.Fatal(err)
			}
			h := b.Header
			id, e := hex.DecodeString(h.Hash)
			if e != nil || len(id) != 32 || block.NumberFromID(id) != h.Number || h.Number != int64(first+offset) || h.Timestamp <= lastMS || h.Timestamp%1000 != 0 || h.ParentHash != lastID ||
				h.Number <= f.Block.Number && ids[h.Number] != h.Hash ||
				h.Number == f.Block.Number && (h.Timestamp != f.Block.Timestamp || h.ParentHash != f.Block.ParentHash) {
				t.Fatalf("disconnected archive header at %d", first+offset)
			}
			lastID, lastMS = h.Hash, h.Timestamp
			txs := make(map[int64]string)
			for _, tx := range b.Transactions {
				if tx.TransactionIndex == nil || *tx.TransactionIndex < 0 || txs[*tx.TransactionIndex] != "" || len(tx.Hash) != 64 {
					t.Fatal("duplicate or missing joined transaction")
				}
				txs[*tx.TransactionIndex] = tx.Hash
			}
			var prevTX, prevLog int64 = -1, -1
			var used int
			for _, log := range b.Logs {
				if log.TransactionIndex == nil || log.LogIndex == nil || *log.LogIndex < 0 || log.Address != contract || len(log.Topics) != 3 || log.Topics[0] != m.Topic0 || len(log.Data) != 64 || count >= len(rpc) {
					t.Fatal("foreign, incomplete or extra archive event")
				}
				ti, li := *log.TransactionIndex, *log.LogIndex
				if txs[ti] == "" || ti < prevTX || ti == prevTX && li <= prevLog {
					t.Fatal("missing join, duplicate or reordered event")
				}
				if ti != prevTX {
					used++
				}
				prevTX, prevLog = ti, li
				amount, ok := new(big.Int).SetString(log.Data, 16)
				if !ok || amount.Sign() < 0 || fmt.Sprintf("%064x", amount) != log.Data {
					t.Fatal("malformed archive amount")
				}
				address := func(word string) string {
					if len(word) != 64 || !strings.HasPrefix(word, strings.Repeat("0", 24)) {
						t.Fatal("bad address topic")
					}
					return word[24:]
				}
				event := windowEvent{h.Number, h.Timestamp / 1000, h.Hash, ti, txs[ti], address(log.Topics[1]), address(log.Topics[2]), amount.String()}
				if event != rpc[count] {
					t.Fatalf("independent transfer mismatch at %d:%d:%d", h.Number, ti, li)
				}
				count++
			}
			if used != len(txs) {
				t.Fatal("archive transaction without matching log")
			}
		}
		if page.SHA256 != hex.EncodeToString(digest.Sum(nil)) {
			t.Fatalf("archive response digest mismatch at %d", first)
		}
	}
	if count != len(rpc) || count != expected {
		t.Fatalf("incomplete overlap: %d/%d", count, len(rpc))
	}
	t.Logf("%d ordered transfers agree across RPC and archive in %d consecutive blocks; %d header IDs rehashed through the target", count, activeWindowEnd-activeWindowStart+1, len(ids))
}
