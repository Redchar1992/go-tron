package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	byNumber80   = "/wallet/getblockbynum"
	byID80       = "/wallet/getblockbyid"
	mixedBlock80 = "use only the request body for the block selector and visible mode"
	badObject80  = "expected one JSON object with the block selector and optional visible boolean"
)

func historicalBlocks80(t *testing.T) []*core.Block {
	t.Helper()
	f, err := os.Open("../p2p/testdata/nile-first-three.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const limit = 128 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || fmt.Sprintf("%x", sha256.Sum256(data)) != firstThreeSHA63 {
		t.Fatal("historical header fixture does not match its fixed digest")
	}
	var fixture struct {
		Blocks []struct {
			Number, Timestamp                               int64
			Version                                         int32
			ParentHash, TxTrieRoot, WitnessAddress, BlockID string
			Transactions                                    []json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil || len(fixture.Blocks) != 3 {
		t.Fatalf("bad historical fixture shape: %v", err)
	}
	parent := config.NileGenesisID
	blocks := make([]*core.Block, 0, len(fixture.Blocks))
	for index, record := range fixture.Blocks {
		raw := &core.BlockHeaderRaw{Number: record.Number, Timestamp: record.Timestamp, Version: record.Version,
			ParentHash: nile45Bytes(t, record.ParentHash), TxTrieRoot: nile45Bytes(t, record.TxTrieRoot),
			WitnessAddress: nile45Bytes(t, record.WitnessAddress)}
		id := blockID53(t, raw)[2:]
		if raw.Number != int64(index+1) || record.ParentHash != parent || record.BlockID != id || len(record.Transactions) != 0 {
			t.Fatalf("published fixture mismatch at %d", index+1)
		}
		t.Logf("archive height=%d time-ms=%d id=%s parent=%s", raw.Number, raw.Timestamp, id, parent)
		blocks = append(blocks, &core.Block{BlockHeader: &core.BlockHeader{RawData: raw}})
		parent = id
	}
	return blocks
}

type blockTargetBackend80 struct {
	byNum       map[int64]*core.Block
	byHash      map[string]*core.Block
	numbers     []int64
	ids         []string
	other       int
	replacement *core.Block
	onRead      func()
}

func (b *blockTargetBackend80) HeadBlock() *core.Block                { b.other++; return nil }
func (b *blockTargetBackend80) Account([]byte) (*core.Account, error) { b.other++; return nil, nil }
func (b *blockTargetBackend80) BlockByNumber(n int64) (*core.Block, error) {
	b.numbers = append(b.numbers, n)
	if b.onRead != nil {
		b.onRead()
	}
	if b.replacement != nil {
		return b.replacement, nil
	}
	return b.byNum[n], nil
}
func (b *blockTargetBackend80) BlockByID(id []byte) (*core.Block, error) {
	key := hex.EncodeToString(id)
	b.ids = append(b.ids, key)
	if b.onRead != nil {
		b.onRead()
	}
	if b.replacement != nil {
		return b.replacement, nil
	}
	return b.byHash[key], nil
}
func newBlockTargetBackend80(t *testing.T, blocks ...*core.Block) *blockTargetBackend80 {
	t.Helper()
	b := &blockTargetBackend80{byNum: make(map[int64]*core.Block), byHash: make(map[string]*core.Block)}
	for _, v := range blocks {
		h := v.GetBlockHeader().GetRawData()
		b.byNum[h.Number] = v
		b.byHash[blockID53(t, h)[2:]] = v
	}
	return b
}

func blockRequest80(s *Server, method, path, query, body, media string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path+query, strings.NewReader(body))
	if media != "" {
		r.Header.Set("Content-Type", media)
	}
	w := httptest.NewRecorder()
	s.httpHandler().ServeHTTP(w, r)
	return w
}

func blockResult80(t *testing.T, w *httptest.ResponseRecorder, status int, want *core.Block, message string) {
	t.Helper()
	var got *core.Block
	id := "none"
	height := int64(-1)
	if w.Code == 200 {
		got = new(core.Block)
		if protojson.Unmarshal(w.Body.Bytes(), got) != nil || got.GetBlockHeader().GetRawData() == nil {
			t.Fatalf("invalid response block %s", w.Body)
		}
		raw := got.GetBlockHeader().GetRawData()
		height, id = raw.Number, blockID53(t, raw)[2:]
	}
	t.Logf("HTTP=%d height=%d id=%s", w.Code, height, id)
	if w.Code != status {
		t.Errorf("HTTP=%d; want %d", w.Code, status)
	}
	if status == 200 {
		if !proto.Equal(want, got) || id != blockID53(t, want.GetBlockHeader().GetRawData())[2:] {
			t.Errorf("wrong full block; wanted %s", blockID53(t, want.GetBlockHeader().GetRawData()))
		}
		return
	}
	var errBody map[string]string
	if got != nil || json.Unmarshal(w.Body.Bytes(), &errBody) != nil || len(errBody) != 1 || errBody["Error"] != message {
		t.Errorf("expected only sanitized %q error, got %s", message, w.Body)
	}
	if status == http.StatusMethodNotAllowed && w.Header().Get("Allow") != "GET, POST" {
		t.Error("wrong Allow header")
	}
}

func blockProbe80(t *testing.T, s *Server, b *blockTargetBackend80, method, path, query, body, media string,
	status int, want *core.Block, message string, numbers []int64, ids []string) {
	t.Helper()
	n, i := len(b.numbers), len(b.ids)
	w := blockRequest80(s, method, path, query, body, media)
	blockResult80(t, w, status, want, message)
	ns, is := b.numbers[n:], b.ids[i:]
	t.Logf("byNumber=%v byID=%v other=%d", ns, is, b.other)
	if !slices.Equal(ns, numbers) || !slices.Equal(is, ids) || b.other != 0 {
		t.Error("unexpected read target, count or fallback")
	}
}

func TestNileBlockTargetBaseline80(t *testing.T) {
	cfg, _ := nile44(t)
	bs := historicalBlocks80(t)
	for _, path := range []string{byNumber80, byID80} {
		t.Run(strings.TrimPrefix(path, "/wallet/"), func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := newBlockTargetBackend80(t, bs...)
			s.SetBackend(b)
			field, first, second := "num", "1", "2"
			object := "{\"num\":1}"
			if path == byID80 {
				field, first, second = "value", blockID53(t, bs[0].BlockHeader.RawData)[2:], blockID53(t, bs[1].BlockHeader.RawData)[2:]
				object = "{\"value\":\"" + first + "\"}"
			}
			for _, c := range []struct {
				name, method, query, body string
				status                    int
				n                         int
				msg                       string
			}{
				{"get-1", "GET", "?" + field + "=" + first, "", 200, 1, ""},
				{"get-2", "GET", "?" + field + "=" + second, "", 200, 2, ""},
				{"post-1", "POST", "", object, 200, 1, ""},
				{"post-1-url-2", "POST", "?" + field + "=" + second, object, 400, 0, mixedBlock80},
				{"get-2-then-1", "GET", "?" + field + "=" + second + "&" + field + "=" + first, "", 400, 0, "provide exactly one block selector"},
				{"restored-1", "GET", "?" + field + "=" + first, "", 200, 1, ""},
			} {
				t.Run(c.name, func(t *testing.T) {
					var want *core.Block
					var numbers []int64
					var ids []string
					if c.n > 0 {
						want = bs[c.n-1]
						if path == byNumber80 {
							numbers = []int64{int64(c.n)}
						} else {
							ids = []string{blockID53(t, want.BlockHeader.RawData)[2:]}
						}
					}
					blockProbe80(t, s, b, c.method, path, c.query, c.body, "application/json", c.status, want, c.msg, numbers, ids)
				})
			}
		})
	}
}

func TestNileBlockTargetExactIntegers80(t *testing.T) {
	cfg, zero := nile44(t)
	const large int64 = 9007199254740993
	const max int64 = 9223372036854775807
	synthetic := func(n int64) *core.Block {
		return &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: n, Timestamp: 123456789}}}
	}
	for _, c := range []struct {
		n     int64
		block *core.Block
	}{
		{0, zero}, {large, synthetic(large)}, {max, synthetic(max)},
	} {
		t.Run(strconv.FormatInt(c.n, 10), func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := newBlockTargetBackend80(t, c.block)
			s.SetBackend(b)
			id := blockID53(t, c.block.GetBlockHeader().GetRawData())[2:]
			blockProbe80(t, s, b, "POST", byNumber80, "", fmt.Sprintf("{\"num\":%d,\"visible\":false}", c.n), "application/json; charset=utf-8", 200, c.block, "", []int64{c.n}, nil)
			blockProbe80(t, s, b, "POST", byID80, "", fmt.Sprintf("{\"visible\":true,\"value\":\"0X%s\"}", strings.ToUpper(id)), "application/json; charset=\"UTF-8\"", 200, c.block, "", nil, []string{id})
			blockProbe80(t, s, b, "GET", byNumber80, "?num=%20%2B000"+strconv.FormatInt(c.n, 10)+"%20", "", "", 200, c.block, "", []int64{c.n}, nil)
			blockProbe80(t, s, b, "GET", byID80, "?value=0x"+id, "", "", 200, c.block, "", nil, []string{id})
		})
	}
}

func TestNileBlockTargetMalformed80(t *testing.T) {
	cfg, _ := nile44(t)
	blocks := historicalBlocks80(t)
	id := blockID53(t, blocks[0].GetBlockHeader().GetRawData())[2:]
	const malformedNum = "num must be a non-negative decimal height"
	const malformedID = "value must be a 32-byte block id hex"
	const media = "application/json"
	for _, c := range []struct {
		path, key, value, jsonValue, other, otherJSON string
	}{
		{byNumber80, "num", "1", "1", "value", "\"" + id + "\""},
		{byID80, "value", id, "\"" + id + "\"", "num", "1"},
	} {
		t.Run(strings.TrimPrefix(c.path, "/wallet/"), func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := newBlockTargetBackend80(t, blocks...)
			s.SetBackend(b)
			object := fmt.Sprintf("{\"%s\":%s}", c.key, c.jsonValue)
			query := "?" + c.key + "=" + c.value
			escapedKey := "\\" + fmt.Sprintf("u%04x", c.key[0]) + c.key[1:]
			for _, bad := range []struct {
				name, method, query, body, ctype string
				status                           int
				msg                              string
			}{
				{"get-duplicate-same", "GET", query + "&" + c.key + "=" + c.value, "", "", 400, "provide exactly one block selector"},
				{"get-two-selectors", "GET", query + "&" + c.other + "=1", "", "", 400, "provide exactly one block selector"},
				{"get-invalid-query", "GET", query + "&extra=%zz", "", "", 400, "invalid block query"},
				{"get-with-body", "GET", query, object, media, 400, "GET block lookup does not accept a request body"},
				{"get-body-only", "GET", "", object, media, 400, "GET block lookup does not accept a request body"},
				{"other-method", "PUT", query, object, media, 405, "block lookup requires GET or POST"},
				{"post-query-only", "POST", query, "", media, 400, mixedBlock80},
				{"post-other-selector-in-query", "POST", "?" + c.other + "=1", object, media, 400, mixedBlock80},
				{"post-visible-in-query", "POST", "?visible=true", object, media, 400, mixedBlock80},
				{"post-wrong-media", "POST", "", object, "text/plain", 415, "block lookup POST requires UTF-8 application/json"},
				{"post-missing-media", "POST", "", object, "", 415, "block lookup POST requires UTF-8 application/json"},
				{"post-empty", "POST", "", "", media, 400, badObject80},
				{"post-no-selection", "POST", "", "{\"visible\":true}", media, 400, badObject80},
				{"post-null-selection", "POST", "", fmt.Sprintf("{\"%s\":null}", c.key), media, 400, badObject80},
				{"post-object-selection", "POST", "", fmt.Sprintf("{\"%s\":{\"value\":1}}", c.key), media, 400, badObject80},
				{"post-same-selection", "POST", "", fmt.Sprintf("{\"%s\":%s,\"%s\":%s}", c.key, c.jsonValue, escapedKey, c.jsonValue), media, 400, badObject80},
				{"post-two-selectors", "POST", "", fmt.Sprintf("{\"%s\":%s,\"%s\":%s}", c.key, c.jsonValue, c.other, c.otherJSON), media, 400, badObject80},
				{"post-duplicate-visible", "POST", "", object[:len(object)-1] + ",\"visible\":false,\"visible\":false}", media, 400, badObject80},
				{"post-visible-not-bool", "POST", "", object[:len(object)-1] + ",\"visible\":\"true\"}", media, 400, badObject80},
				{"post-unknown-field", "POST", "", object[:len(object)-1] + ",\"filter\":true}", media, 400, badObject80},
				{"post-array", "POST", "", "[" + object + "]", media, 400, badObject80},
				{"post-second-object", "POST", "", object + object, media, 400, badObject80},
				{"post-truncated", "POST", "", object[:len(object)-1], media, 400, badObject80},
			} {
				t.Run(bad.name, func(t *testing.T) {
					blockProbe80(t, s, b, bad.method, c.path, bad.query, bad.body, bad.ctype, bad.status, nil, bad.msg, nil, nil)
				})
			}
			if c.path == byNumber80 {
				t.Run("get-missing", func(t *testing.T) {
					blockProbe80(t, s, b, "GET", c.path, "", "", "", 400, nil, "num is required", nil, nil)
				})
				for _, n := range []string{"-1", "-0", "1.0", "1.0000000000000001", "1e0", "1e3", "9223372036854775808", "1e309", "\"1\"", "true", "01"} {
					t.Run("num-"+n, func(t *testing.T) {
						msg := malformedNum
						switch n {
						case "\"1\"", "true", "01":
							msg = badObject80
						}
						blockProbe80(t, s, b, "POST", c.path, "", "{\"num\":"+n+"}", media, 400, nil, msg, nil, nil)
					})
				}
			} else {
				negative := "8" + id[1:]
				t.Run("get-missing", func(t *testing.T) { blockProbe80(t, s, b, "GET", c.path, "", "", "", 400, nil, malformedID, nil, nil) })
				for _, val := range []string{"", "0x0", "bad_hex", "0x0X" + id, id[:62], id + "00", "0x" + negative} {
					t.Run("id-"+val, func(t *testing.T) {
						msg := malformedID
						if val == "0x"+negative {
							msg = "block id encodes a negative height"
						}
						blockProbe80(t, s, b, "POST", c.path, "", fmt.Sprintf("{\"value\":\"%s\"}", val), media, 400, nil, msg, nil, nil)
					})
				}
			}
		})
	}
}

func TestNileBlockTargetBodyLimit80(t *testing.T) {
	cfg, _ := nile44(t)
	h := historicalBlocks80(t)[0]
	id := blockID53(t, h.GetBlockHeader().GetRawData())[2:]
	const limit = 4 << 20 // The pre-existing ordinary HTTP body cap.
	for _, c := range []struct{ path, object string }{
		{byNumber80, "{\"num\":1}"}, {byID80, fmt.Sprintf("{\"value\":\"%s\"}", id)},
	} {
		t.Run(strings.TrimPrefix(c.path, "/wallet/"), func(t *testing.T) {
			s := New(cfg, slog.Default())
			b := newBlockTargetBackend80(t, h)
			s.SetBackend(b)
			base := c.object + strings.Repeat(" ", limit-len(c.object))
			for _, m := range []struct {
				name, tail string
				code       int
			}{
				{"exact-limit", "", 200}, {"plus-one", " ", 413}, {"second-object-past-limit", c.object, 413},
			} {
				t.Run(m.name, func(t *testing.T) {
					r := httptest.NewRequest("POST", c.path, io.NopCloser(strings.NewReader(base+m.tail)))
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					before := len(b.numbers) + len(b.ids)
					s.httpHandler().ServeHTTP(w, r)
					gotCalls := len(b.numbers) + len(b.ids) - before
					t.Logf("bodyBytes=%d status=%d calls=%d", len(base)+len(m.tail), w.Code, gotCalls)
					if m.code == 200 {
						blockResult80(t, w, 200, h, "")
						if gotCalls != 1 || b.other != 0 {
							t.Error("at limit did not read exactly one target")
						}
					} else {
						blockResult80(t, w, 413, nil, "block request body is too large")
						if gotCalls != 0 || b.other != 0 {
							t.Error("over-limit body triggered a lookup")
						}
					}
				})
			}
		})
	}
}

func TestNileBlockTargetEvidenceAndLegacy80(t *testing.T) {
	blocks := historicalBlocks80(t)
	a, b2 := blocks[0], blocks[1]
	idA, idB := blockID53(t, a.GetBlockHeader().GetRawData())[2:], blockID53(t, b2.GetBlockHeader().GetRawData())[2:]
	wrongSameHeight := idA[:62] + "00"
	if wrongSameHeight == idA {
		t.Fatal("bad test selector")
	}
	for _, path := range []string{byNumber80, byID80} {
		t.Run(strings.TrimPrefix(path, "/wallet/"), func(t *testing.T) {
			cfg, _ := nile44(t)
			s := New(cfg, slog.Default())
			back := newBlockTargetBackend80(t, blocks...)
			s.SetBackend(back)
			good, wrong, legacy := "{\"num\":1}", "{\"num\":1}", "?num=2"
			wA, wWrong := []int64{1}, []int64{1}
			var iA, iWrong []string
			wrongResponse := b2
			if path == byID80 {
				good, wrong, legacy = fmt.Sprintf("{\"value\":\"%s\"}", idA), fmt.Sprintf("{\"value\":\"%s\"}", wrongSameHeight), "?value="+idB
				wA, wWrong = nil, nil
				iA, iWrong = []string{idA}, []string{wrongSameHeight}
				wrongResponse = a
			}
			cfg.ChainID = "private-configuration-mismatch"
			blockProbe80(t, s, back, "PUT", path, legacy, "{", "text/plain", 503, nil, "invalid chain identity configuration", nil, nil)
			cfg.ChainID = config.NileChainID
			back.replacement = wrongResponse
			blockProbe80(t, s, back, "POST", path, "", wrong, "application/json", 502, nil, "local block conflicts with requested height, ID, or Nile genesis", wWrong, iWrong)
			back.replacement = nil
			replaced := newBlockTargetBackend80(t, b2)
			back.onRead = func() { s.SetBackend(replaced); s.SetBackend(back) }
			blockProbe80(t, s, back, "POST", path, "", good, "application/json", 503, nil, "node state source changed; retry", wA, iA)
			if len(replaced.numbers)+len(replaced.ids)+replaced.other != 0 {
				t.Fatal("read the replacement source")
			}
			back.onRead = nil
			blockProbe80(t, s, back, "POST", path, "", good, "application/json", 200, a, "", wA, iA)

			s = New(config.Default(), slog.Default())
			s.SetBackend(back)
			number, id := []int64{2}, []string(nil)
			if path == byID80 {
				number, id = nil, []string{idB}
			}
			blockProbe80(t, s, back, "POST", path, legacy, good, "text/plain", 200, b2, "", number, id)
		})
	}
}
