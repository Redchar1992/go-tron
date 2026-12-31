package api

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	txPath79      = "/wallet/gettransactionbyid"
	infoPath79    = "/wallet/gettransactioninfobyid"
	mixed79       = "use only the request body for transaction id and visible mode"
	object79      = "expected one JSON object with a value string and optional visible boolean"
	target79BadID = "transaction id must be 32 bytes"
)

type txTargetRecord79 struct {
	tx   *core.Transaction
	info *core.TransactionInfo
}

type txTargetBackend79 struct {
	block                      *core.Block
	rows                       map[string]txTargetRecord79
	txIDs, infoIDs, oldInfoIDs []string
	other                      int
	onRead                     func()
}

func (b *txTargetBackend79) HeadBlock() *core.Block { b.other++; return nil }
func (b *txTargetBackend79) Account([]byte) (*core.Account, error) {
	b.other++
	return nil, db.ErrNotFound
}
func (b *txTargetBackend79) TransactionByID(id []byte) (*core.Transaction, *core.Block, error) {
	key := hex.EncodeToString(id)
	b.txIDs = append(b.txIDs, key)
	if b.onRead != nil {
		b.onRead()
	}
	row, ok := b.rows[key]
	if !ok {
		return nil, nil, db.ErrNotFound
	}
	return row.tx, b.block, nil
}
func (b *txTargetBackend79) TransactionInfoByID(id []byte) (*core.TransactionInfo, error) {
	key := hex.EncodeToString(id)
	b.oldInfoIDs = append(b.oldInfoIDs, key)
	row, ok := b.rows[key]
	if !ok {
		return nil, db.ErrNotFound
	}
	return row.info, nil
}
func (b *txTargetBackend79) TransactionInfoWithHeaderByID(id []byte) (*core.TransactionInfo, *core.BlockHeaderRaw, error) {
	key := hex.EncodeToString(id)
	b.infoIDs = append(b.infoIDs, key)
	if b.onRead != nil {
		b.onRead()
	}
	row, ok := b.rows[key]
	if !ok {
		return nil, nil, db.ErrNotFound
	}
	return row.info, b.block.GetBlockHeader().GetRawData(), nil
}

type txTargetFixture79 struct {
	cfg       *config.Config
	server    *Server
	b         *txTargetBackend79
	a, winner string
}

func newTxTargetFixture79(t *testing.T) *txTargetFixture79 {
	t.Helper()
	cfg, _ := nile44(t)
	a, b := newTx53(791), newTx53(792)
	a.Ret = []*core.Transaction_Result{{Ret: core.Transaction_Result_FAILED, ContractRet: core.Transaction_Result_REVERT}}
	b.Ret = []*core.Transaction_Result{{Ret: core.Transaction_Result_SUCESS, ContractRet: core.Transaction_Result_SUCCESS}}
	block := newTxBlock53(t, []*core.Transaction{a, b})
	retained := &txTargetBackend79{block: block, rows: make(map[string]txTargetRecord79)}
	for _, tx := range block.Transactions {
		id := target53(t, tx)
		r := tx.Ret[0].GetContractRet()
		tot := core.TransactionInfo_SUCESS
		if r == core.Transaction_Result_REVERT {
			tot = core.TransactionInfo_FAILED
		}
		retained.rows[hex.EncodeToString(id)] = txTargetRecord79{tx, &core.TransactionInfo{
			Id: id, BlockNumber: block.GetBlockHeader().GetRawData().GetNumber(),
			BlockTimeStamp: block.GetBlockHeader().GetRawData().GetTimestamp(),
			Result:         tot, Receipt: &core.ResourceReceipt{Result: r},
		}}
	}
	s := New(cfg, slog.Default())
	s.SetBackend(retained)
	return &txTargetFixture79{cfg: cfg, server: s, b: retained, a: hex.EncodeToString(target53(t, a)), winner: hex.EncodeToString(target53(t, b))}
}

func txObject79(id string) string { return "{\"value\":\"" + id + "\"}" }

func (f *txTargetFixture79) request(method, path, query, body, media string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path+query, strings.NewReader(body))
	if media != "" {
		r.Header.Set("Content-Type", media)
	}
	w := httptest.NewRecorder()
	f.server.httpHandler().ServeHTTP(w, r)
	return w
}

func (f *txTargetFixture79) response(t *testing.T, path string, w *httptest.ResponseRecorder, code int, wantID string) {
	t.Helper()
	id, outcome := "none", "none"
	if w.Code == http.StatusOK {
		var message proto.Message
		if path == txPath79 {
			message = new(core.Transaction)
		} else {
			message = new(core.TransactionInfo)
		}
		if err := decodeWalletResponse(w.Body.Bytes(), message); err != nil {
			t.Fatal(err)
		}
		switch out := message.(type) {
		case *core.Transaction:
			id = hex.EncodeToString(target53(t, out))
			if len(out.Ret) != 1 {
				t.Fatal("missing returned transaction outcome")
			}
			outcome = out.Ret[0].GetContractRet().String()
			if row, ok := f.b.rows[id]; !ok || !proto.Equal(out, row.tx) {
				t.Error("wrong full transaction")
			}
		case *core.TransactionInfo:
			id = hex.EncodeToString(out.GetId())
			outcome = out.GetReceipt().GetResult().String()
			if row, ok := f.b.rows[id]; !ok || !proto.Equal(out, row.info) {
				t.Error("wrong full receipt")
			}
		}
	}
	t.Logf("path=%s HTTP=%d id=%s outcome=%s", path, w.Code, id, outcome)
	if w.Code != code {
		t.Errorf("HTTP=%d; want %d", w.Code, code)
	}
	if code == 200 {
		wantOutcome := "SUCCESS"
		if wantID == f.a {
			wantOutcome = "REVERT"
		}
		if id != wantID || outcome != wantOutcome {
			t.Errorf("wanted complete ID %s with %s", wantID, wantOutcome)
		}
	}
}

func (f *txTargetFixture79) probe(t *testing.T, method, path, query, body, media string, code int, wantID, message string) {
	t.Helper()
	nt, ni, nl := len(f.b.txIDs), len(f.b.infoIDs), len(f.b.oldInfoIDs)
	w := f.request(method, path, query, body, media)
	f.response(t, path, w, code, wantID)
	if code == http.StatusMethodNotAllowed && w.Header().Get("Allow") != "GET, POST" {
		t.Error("wrong Allow header")
	}
	if code != 200 {
		var fields map[string]string
		if json.Unmarshal(w.Body.Bytes(), &fields) != nil || len(fields) != 1 || fields["Error"] != message {
			t.Errorf("expected public error %q only, got %s", message, w.Body.String())
		}
	}
	txs, infos, old := f.b.txIDs[nt:], f.b.infoIDs[ni:], f.b.oldInfoIDs[nl:]
	t.Logf("tx=%v same-receipt=%v legacy-receipt=%v other=%d", txs, infos, old, f.b.other)
	var txWant, infoWant []string
	if wantID != "" {
		if path == txPath79 {
			txWant = []string{wantID}
		} else {
			infoWant = []string{wantID}
		}
	}
	if !slices.Equal(txs, txWant) || !slices.Equal(infos, infoWant) || len(old) != 0 || f.b.other != 0 {
		t.Error("wrong read source, target or count")
	}
}

func TestNileTxTargetBoundary79(t *testing.T) {
	for _, path := range []string{txPath79, infoPath79} {
		t.Run(strings.TrimPrefix(path, "/wallet/"), func(t *testing.T) {
			f := newTxTargetFixture79(t)
			a, b := f.a, f.winner
			for _, c := range []struct {
				name, method, query, body, media string
				http                             int
				want, message                    string
			}{
				{"get-A", "GET", "?value=0x" + a, "", "", 200, a, ""},
				{"get-B", "GET", "?value=0X" + b, "", "", 200, b, ""},
				{"post-A", "POST", "", txObject79(a), "", 200, a, ""},
				{"post-B", "POST", "", txObject79(b), "application/json", 200, b, ""},
				{"body-A-url-B", "POST", "?value=" + b, txObject79(a), "application/json", 400, "", mixed79},
				{"get-B-then-A", "GET", "?value=" + b + "&value=" + a, "", "", 400, "", "provide exactly one transaction id"},
				{"post-A-then-B", "POST", "", "{\"value\":\"" + a + "\",\"value\":\"" + b + "\"}", "application/json", 400, "", object79},
				{"restored-A", "POST", "", txObject79(a), "application/json", 200, a, ""},
				{"restored-B", "GET", "?value=" + b, "", "", 200, b, ""},
			} {
				t.Run(c.name, func(t *testing.T) { f.probe(t, c.method, path, c.query, c.body, c.media, c.http, c.want, c.message) })
			}
		})
	}
}

func TestNileTxTargetFormats79(t *testing.T) {
	for _, path := range []string{txPath79, infoPath79} {
		t.Run(strings.TrimPrefix(path, "/wallet/"), func(t *testing.T) {
			f := newTxTargetFixture79(t)
			a, b := f.a, f.winner
			wire, err := protojson.Marshal(&apiProto.BytesMessage{Value: nile45Bytes(t, a)})
			if err != nil {
				t.Fatal(err)
			}
			urlRaw := base64.RawURLEncoding.EncodeToString(nile45Bytes(t, b))
			normal := base64.StdEncoding.EncodeToString(nile45Bytes(t, a))
			escapedBreak := normal[:20] + "\\r\\n\\r\\n" + normal[20:]
			for _, c := range []struct{ name, body, media, want string }{
				{"bytesmessage-json", string(wire), "application/json", a},
				{"bytesmessage-without-content-type", string(wire), "", a},
				{"bytesmessage-url-safe-unpadded", txObject79(urlRaw), "application/json; charset=utf-8", b},
				{"bytesmessage-compatible-linebreak", txObject79(escapedBreak), "application/json", a},
				{"hex-visible-true", "{\"visible\":true,\"value\":\"0X" + strings.ToUpper(a) + "\"}", "application/json; charset=\"UTF-8\"", a},
				{"hex-visible-false", "{\"value\":\"" + b + "\",\"visible\":false}", "application/json", b},
			} {
				t.Run(c.name, func(t *testing.T) {
					// Compare each positive format to the unchanged old decoder;
					// protojson's own padding rules determine what it accepts.
					id, err := (&walletJSON{}).parseBytesParam(httptest.NewRequest("POST", path, strings.NewReader(c.body)), 32)
					if err != nil || hex.EncodeToString(id) != c.want {
						t.Fatalf("not a compatible fixture: %x %v", id, err)
					}
					f.probe(t, "POST", path, "", c.body, c.media, 200, c.want, "")
				})
			}
		})
	}
}

func TestNileTxTargetRejectsBeforeRead79(t *testing.T) {
	for _, path := range []string{txPath79, infoPath79} {
		t.Run(strings.TrimPrefix(path, "/wallet/"), func(t *testing.T) {
			f := newTxTargetFixture79(t)
			a, b := f.a, f.winner
			body := txObject79(a)
			const media = "application/json"
			for _, c := range []struct {
				name, method, query, body, media string
				code                             int
				message                          string
			}{
				{"get-equal-duplicate", "GET", "?value=" + a + "&%76alue=" + a, "", "", 400, "provide exactly one transaction id"},
				{"get-body-source", "GET", "?value=" + b, body, media, 400, "GET transaction lookup does not accept a request body"},
				{"get-only-body", "GET", "", body, media, 400, "GET transaction lookup does not accept a request body"},
				{"get-absent", "GET", "", "", "", 400, target79BadID},
				{"get-empty", "GET", "?value=", "", "", 400, target79BadID},
				{"get-invalid-query", "GET", "?value=" + a + "&bad=%zz", "", "", 400, "invalid transaction query"},
				{"get-short", "GET", "?value=" + a[:62], "", "", 400, target79BadID},
				{"get-double-prefix", "GET", "?value=0x0X" + a, "", "", 400, target79BadID},
				{"unsupported-method", "PUT", "?value=" + a, body, media, 405, "transaction lookup requires GET or POST"},
				{"post-same-target-in-url", "POST", "?value=" + a, body, media, 400, mixed79},
				{"post-query-only", "POST", "?value=" + b, "", media, 400, mixed79},
				{"post-query-visible", "POST", "?visible=true", body, media, 400, mixed79},
				{"post-form", "POST", "", body, "application/x-www-form-urlencoded", 415, "transaction lookup POST requires UTF-8 application/json"},
				{"post-non-utf8", "POST", "", body, "application/json; charset=iso-8859-1", 415, "transaction lookup POST requires UTF-8 application/json"},
				{"post-empty", "POST", "", "", media, 400, object79},
				{"post-no-value", "POST", "", "{\"visible\":false}", media, 400, object79},
				{"post-null", "POST", "", "{\"value\":null}", media, 400, object79},
				{"post-non-string", "POST", "", "{\"value\":21}", media, 400, object79},
				{"post-duplicate-equal", "POST", "", "{\"value\":\"" + a + "\",\"\\" + "u0076alue\":\"" + a + "\"}", media, 400, object79},
				{"post-duplicate-mode", "POST", "", "{\"value\":\"" + a + "\",\"visible\":false,\"visible\":true}", media, 400, object79},
				{"post-non-bool-mode", "POST", "", "{\"value\":\"" + a + "\",\"visible\":\"false\"}", media, 400, object79},
				{"post-null-mode", "POST", "", "{\"value\":\"" + a + "\",\"visible\":null}", media, 400, object79},
				{"post-extra-field", "POST", "", "{\"value\":\"" + a + "\",\"other\":0}", media, 400, object79},
				{"post-array", "POST", "", "[" + body + "]", media, 400, object79},
				{"post-trailing-object", "POST", "", body + " " + txObject79(b), media, 400, object79},
				{"post-trailing-junk", "POST", "", body + " !", media, 400, object79},
				{"post-truncated", "POST", "", body[:len(body)-1], media, 400, object79},
				{"post-invalid-hex", "POST", "", txObject79("!" + a[1:]), media, 400, target79BadID},
				{"post-short-base64", "POST", "", txObject79(base64.StdEncoding.EncodeToString(make([]byte, 31))), media, 400, target79BadID},
				{"post-long-base64", "POST", "", txObject79(base64.StdEncoding.EncodeToString(make([]byte, 33))), media, 400, target79BadID},
			} {
				t.Run(c.name, func(t *testing.T) {
					f.probe(t, c.method, path, c.query, c.body, c.media, c.code, "", c.message)
				})
			}
		})
	}
}

func TestNileTxTargetBodyLimit79(t *testing.T) {
	const cap79 = 1 << 20 // Existing route cap under the shared 4 MiB middleware.
	for _, path := range []string{txPath79, infoPath79} {
		t.Run(strings.TrimPrefix(path, "/wallet/"), func(t *testing.T) {
			f := newTxTargetFixture79(t)
			object := txObject79(f.a)
			atCap := object + strings.Repeat(" ", cap79-len(object))
			for _, c := range []struct {
				name, body   string
				want, single int
			}{
				{"exact-cap", atCap, 200, 1},
				{"plus-one", atCap + " ", 413, 0},
				{"second-object-after-cap", atCap + txObject79(f.winner), 413, 0},
			} {
				t.Run(c.name, func(t *testing.T) {
					r := httptest.NewRequest("POST", path, io.NopCloser(strings.NewReader(c.body)))
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					before := len(f.b.txIDs) + len(f.b.infoIDs)
					f.server.httpHandler().ServeHTTP(w, r)
					f.response(t, path, w, c.want, f.a)
					got := len(f.b.txIDs) + len(f.b.infoIDs) - before
					t.Logf("requestBytes=%d status=%d calls=%d", len(c.body), w.Code, got)
					if got != c.single || len(f.b.oldInfoIDs)+f.b.other != 0 {
						t.Fatal("bad read count at the body limit")
					}
					if c.want == 413 && strings.TrimSpace(w.Body.String()) != "{\"Error\":\"transaction request body is too large\"}" {
						t.Fatal("unstable or unsafe size error")
					}
				})
			}
		})
	}
}

func TestNileTxTargetEvidenceAndLegacy79(t *testing.T) {
	for _, path := range []string{txPath79, infoPath79} {
		t.Run(strings.TrimPrefix(path, "/wallet/"), func(t *testing.T) {
			f := newTxTargetFixture79(t)
			a, b := f.a, f.winner
			body := txObject79(a)
			f.cfg.ChainID = "private-config"
			f.probe(t, "PUT", path, "?value="+b, "{", "text/plain", 503, "", "invalid chain identity configuration")
			f.cfg.ChainID = config.NileChainID
			if path == txPath79 {
				root := f.b.block.BlockHeader.RawData.TxTrieRoot
				root[31] ^= 1
				f.probe(t, "POST", path, "", body, "application/json", 502, a, "local transaction or block conflicts with lookup")
				root[31] ^= 1
			} else {
				raw := f.b.block.BlockHeader.RawData
				raw.Version = -1
				f.probe(t, "POST", path, "", body, "application/json", 502, a, "invalid local block header")
				raw.Version = 0
			}
			other := newTxTargetFixture79(t).b
			f.b.onRead = func() { f.server.SetBackend(other); f.server.SetBackend(f.b) }
			rebind := "node state source changed during transaction lookup"
			if path == infoPath79 {
				rebind = "node state source changed during receipt lookup"
			}
			f.probe(t, "POST", path, "", body, "application/json", 503, a, rebind)
			if len(other.txIDs)+len(other.infoIDs)+len(other.oldInfoIDs)+other.other != 0 {
				t.Fatal("read replacement source")
			}
			f.b.onRead = nil
			f.probe(t, "POST", path, "", body, "application/json", 200, a, "")
			f.probe(t, "POST", path, "", txObject79(b), "application/json", 200, b, "")
			oldTx, oldReceipt, oldHeader := len(f.b.txIDs), len(f.b.oldInfoIDs), len(f.b.infoIDs)
			f.server = New(config.Default(), slog.Default())
			f.server.SetBackend(f.b)
			w := f.request("POST", path, "?value="+b, body, "text/plain")
			f.response(t, path, w, 200, b)
			var wantTx, wantReceipt []string
			if path == txPath79 {
				wantTx = []string{b}
			} else {
				wantReceipt = []string{b}
			}
			if !slices.Equal(f.b.txIDs[oldTx:], wantTx) || !slices.Equal(f.b.oldInfoIDs[oldReceipt:], wantReceipt) || len(f.b.infoIDs) != oldHeader {
				t.Fatal("old unbound parser or reader changed")
			}
		})
	}
}
