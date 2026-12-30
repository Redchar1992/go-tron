package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/node"
)

func TestBalanceHistoryEndpoint(t *testing.T) {
	for _, s := range []string{"", "https://", "file:///tmp", "https://user@example.com", "https://example.com/wallet", "https://example.com?x=42"} {
		if _, err := balanceHistoryEndpoint(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	if got, err := balanceHistoryEndpoint("https://example.com/"); err != nil || got != "https://example.com/wallet/getaccountbalance" {
		t.Fatalf("%q: %v", got, err)
	}
}

func TestCompareSolidBalance(t *testing.T) {
	sample := node.SolidBalanceSample{Height: 42, SUN: 600_000_000}
	sample.BlockID[7], sample.BlockID[31] = 42, 1
	sample.Account[0], sample.Account[20] = 0x41, 1
	id := hex.EncodeToString(sample.BlockID[:])
	reply := func(amount string) string {
		return fmt.Sprintf(`{"balance":%s,"block_identifier":{"hash":"%s","number":42}}`, amount, id)
	}
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"match", reply("600000000"), 200, "sample matched"},
		{"one TRX", reply(`"599000000"`), 200, "mismatch"},
		{"last change earlier", strings.Replace(reply("600000000"), ":42", ":41", 1), 200, "unverified"},
		{"same height wrong ID", strings.Replace(reply("600000000"), id, id[:62]+"02", 1), 200, "unverified"},
		{"no history", reply("0"), 200, "unverified"},
		{"duplicate balance", strings.Replace(reply("600000000"), "{", `{"balance":599000000,`, 1), 200, "unverified"},
		{"duplicate identifier", strings.Replace(reply("600000000"), "{", `{"block_identifier":{"number":1},`, 1), 200, "unverified"},
		{"duplicate height", strings.Replace(reply("600000000"), `"number":`, `"number":1,"number":`, 1), 200, "unverified"},
		{"missing balance", strings.Replace(reply("1"), `"balance":1,`, "", 1), 200, "unverified"},
		{"overflow", reply("9223372036854775808"), 200, "unverified"},
		{"application error", `{"Error":"no trace"}`, 200, "unverified"},
		{"unavailable", reply("600000000"), 429, "unverified"},
		{"oversized", reply("600000000") + strings.Repeat(" ", 4096), 200, "unverified"},
		{"trailing", reply("600000000") + "{}", 200, "unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Account struct{ Address string } `json:"account_identifier"`
					Block   struct {
						Number int64
						Hash   string
					} `json:"block_identifier"`
				}
				if r.Method != "POST" || r.URL.Path != "/wallet/getaccountbalance" || json.NewDecoder(r.Body).Decode(&body) != nil ||
					body.Account.Address != sample.Account.Hex() || body.Block.Number != 42 || body.Block.Hash != id {
					t.Error("request is not bound to the sampled block and account")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			endpoint, err := balanceHistoryEndpoint(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			compared := compareSolidBalance(ctx, log, srv.Client(), endpoint, sample)
			got := buf.String()
			if compared != (tc.want != "unverified") || !strings.Contains(got, "lite balance "+tc.want) || !strings.Contains(got, id) {
				t.Fatalf("compared=%t log=%q", compared, got)
			}
			if tc.want == "mismatch" && (!strings.Contains(got, "localSUN=600000000") || !strings.Contains(got, "referenceSUN=599000000")) {
				t.Fatalf("missing amounts: %q", got)
			}
		})
	}
}
