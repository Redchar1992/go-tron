package vmoracle

import (
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/replay"
)

const tether58 = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
const sender58 = "TNXoiAJ3dct8Fjg4M9fkLFh9S2v9TXc32G"
const blacklistPositive = "TZACYaKBQfwC5JdLh9xRBHisJ4teEQNywo"

func eventTopic(sig string) string        { return hex.EncodeToString(crypto.Keccak256([]byte(sig))) }
func word256(n int64) string              { return fmt.Sprintf("%064x", n) }
func abiAddress(a address.Address) string { return fmt.Sprintf("%064x", a.Hash()) }
func blacklistSlot(a address.Address) string {
	var key [64]byte
	copy(key[12:32], a.Hash())
	key[63] = 9
	return hex.EncodeToString(crypto.Keccak256(key[:]))
}

// These event-index observations are independent of the three transfers under
// test. A missing, paginated or differently scoped response is not evidence of zero.
func verifyAdminInterval(h historyData) error {
	birth, own := h.Cases["deploy"], h.Cases["ownership"]
	names := []string{"OwnershipTransferred", "Params", "Deprecate", "Pause", "Unpause"}
	if len(h.Events) != len(names) || len(h.Blacklist) != 2 {
		return fmt.Errorf("missing administrative history")
	}
	for i, c := range h.Events {
		q := fmt.Sprintf("https://api.trongrid.io/v1/contracts/%s/events?only_confirmed=true&event_name=%s&min_block_timestamp=%d&max_block_timestamp=%d&limit=200&order_by=block_timestamp%%2Casc", tether58, names[i], birth.Block.Timestamp, h.Through.Timestamp)
		if c.Name != names[i] || c.Query != q || c.Rows == nil || c.PageSize == nil || *c.PageSize != len(c.Rows) || c.HasNext == nil || *c.HasNext {
			return fmt.Errorf("incomplete %s event interval", names[i])
		}
		if i != 0 {
			if len(c.Rows) != 0 {
				return fmt.Errorf("unmodeled %s update", c.Name)
			}
			continue
		}
		if len(c.Rows) != 1 || len(own.Info.Log) != 1 {
			return fmt.Errorf("ownership chain missing or ambiguous")
		}
		e, l := c.Rows[0], own.Info.Log[0]
		if own.Block.Number <= birth.Block.Number || own.Block.Number >= h.Through.Number || e.ID != own.TxID || e.Height != own.Block.Number || e.Time != own.Block.Timestamp || e.Name != c.Name || e.Address != tether58 ||
			l.Address != "a614f803b6fd780986a42c78ec9c7f77e6ded13c" || len(l.Topics) != 3 || len(l.Topics[1]) != 64 || len(l.Topics[2]) != 64 || l.Topics[0] != eventTopic("OwnershipTransferred(address,address)") ||
			e.Result["previousOwner"] != "0x"+l.Topics[1][24:] || e.Result["newOwner"] != "0x"+l.Topics[2][24:] {
			return fmt.Errorf("indexed ownership event contradicts signed case/confirmed log")
		}
	}
	for i, who := range []string{sender58, blacklistPositive} {
		c := h.Blacklist[i]
		url := "https://apilist.tronscanapi.com/api/stableCoin/blackList?tokenAddress=" + tether58 + "&blackAddress=" + who + "&sort=2&direction=1&start=0&limit=20"
		if c.Holder != who || c.Query != url || c.Response.Total == nil || *c.Response.Total != i || c.Response.Data == nil || len(c.Response.Data) != i {
			return fmt.Errorf("unbound sender blacklist history or missing positive control")
		}
		if i == 0 {
			continue
		}
		row := c.Response.Data[0]
		r := h.ControlReceipt
		if row.BlackAddress != who || row.ContractAddress != tether58 || row.TransHash != r.ID || row.Time*1000 != r.BlockTimeStamp || r.ID != "c8295ff7bd54d45b491f532ff908e4e0a8253456e164994020e83ad958b8b926" || r.Receipt.Result != "SUCCESS" || r.BlockNumber >= h.Through.Number {
			return fmt.Errorf("wrong blacklist positive control")
		}
		a, err := address.FromBase58(who)
		if err != nil {
			return err
		}
		matches := 0
		for _, l := range r.Log {
			if l.Address == "a614f803b6fd780986a42c78ec9c7f77e6ded13c" && slices.Equal(l.Topics, []string{eventTopic("AddedBlackList(address)"), abiAddress(a)}) {
				matches++
			}
		}
		if matches != 1 {
			return fmt.Errorf("no independent on-chain confirmation of positive blacklist control")
		}
	}
	return nil
}

// Exercise the ordinary ABI on disposable in-memory copies of the captured
// runtime. These are layout controls, not historical transactions: they bind
// an observed slot to its getter, nonzero writer and the indexed event.
func checkAdminStorage(t *testing.T, f *replay.ContractBlockFixture, h historyData, code string, initial map[string]string) {
	t.Helper()
	if err := verifyAdminInterval(h); err != nil {
		t.Fatal(err)
	}
	token, _ := address.FromBase58(tether58)
	sender, _ := address.FromBase58(sender58)
	log := h.Cases["ownership"].Info.Log[0]
	admin := "41" + log.Topics[2][24:]
	account := f.PreState.Accounts[token.Hex()]
	check := func(k, want string) {
		v, ok := account.Storage[k]
		if !ok || v != want {
			t.Errorf("parent %d: storage[%s]=%q; historical projection %q", f.ParentHeader.Number, k, v, want)
		}
	}
	check(word256(2), log.Topics[2])
	for _, k := range []string{word256(3), word256(4), word256(10), blacklistSlot(sender)} {
		v, exists := initial[k]
		if exists && v != word256(0) {
			t.Fatalf("not zero after constructor and all relevant updates: %s=%s", k, v)
		}
		// Absence from a just-created account, plus complete writer history, not
		// a generic fallback for a missing historical archive word.
		check(k, word256(0))
	}
	run := func(s map[string]string, signature, args string) Execution {
		w := World{Version: f.Block.Version, Block: Block{Number: f.Block.Number, Timestamp: f.Block.Timestamp, Witness: f.Block.WitnessAddress}, DynamicProps: DynamicProps{EnergyFee: 100},
			Accounts: map[string]Account{token.Hex(): {Code: code, Storage: s}, admin: {Balance: 1_000_000_000}}}
		tx := Tx{Type: "TriggerSmartContract", Owner: admin, Contract: token.Hex(), FeeLimit: 1_000_000_000, Data: eventTopic(signature)[:8] + args}
		r, err := Execute(w, tx)
		if err != nil || r.Result != "SUCCESS" {
			t.Fatalf("layout control %s: %s %v", signature, r.Result, err)
		}
		return r
	}
	s := maps.Clone(initial)
	for _, tc := range []struct {
		sig, args, event string
		values           map[string]string
		getters          map[string]string
	}{
		{"setParams(uint256,uint256)", word256(1) + word256(2), "Params(uint256,uint256)", map[string]string{word256(3): word256(1), word256(4): word256(2_000_000)}, map[string]string{"basisPointsRate()": word256(1), "maximumFee()": word256(2_000_000)}},
		{"addBlackList(address)", abiAddress(sender), "AddedBlackList(address)", map[string]string{blacklistSlot(sender): word256(1)}, map[string]string{"getBlackListStatus(address)": word256(1)}},
		{"removeBlackList(address)", abiAddress(sender), "RemovedBlackList(address)", map[string]string{blacklistSlot(sender): word256(0)}, map[string]string{"getBlackListStatus(address)": word256(0)}},
		{"pause()", "", "Pause()", nil, map[string]string{"paused()": word256(1)}},
		{"unpause()", "", "Unpause()", map[string]string{word256(2): log.Topics[2]}, map[string]string{"paused()": word256(0), "owner()": log.Topics[2]}},
		{"deprecate(address)", abiAddress(sender), "Deprecate(address)", nil, map[string]string{"deprecated()": word256(1), "upgradedAddress()": abiAddress(sender)}},
	} {
		r := run(s, tc.sig, tc.args)
		ws := r.StorageWrites[token.Hex()]
		if len(r.Logs) != 1 || len(r.Logs[0].Topics) == 0 || r.Logs[0].Address != token.Hex() || r.Logs[0].Topics[0] != eventTopic(tc.event) || len(ws) == 0 {
			t.Fatalf("writer/event mismatch for %s: %+v %+v", tc.sig, ws, r.Logs)
		}
		if tc.values != nil && !maps.Equal(ws, tc.values) {
			t.Fatalf("%s wrote %v, want %v", tc.sig, ws, tc.values)
		}
		if tc.sig == "pause()" && ws[word256(2)] == "" || tc.sig == "deprecate(address)" && ws[word256(10)] == "" {
			t.Fatalf("%s did not change the packed slot: %v", tc.sig, ws)
		}
		maps.Copy(s, ws)
		for sig, want := range tc.getters {
			args := ""
			if strings.Contains(sig, "(address)") {
				args = abiAddress(sender)
			}
			got := run(s, sig, args)
			if got.Return != want || storageSlotCount(got.StorageWrites) != 0 {
				t.Fatalf("%s: returned %s, want %s", sig, got.Return, want)
			}
		}
	}
	t.Log("owner/paused, fee parameters, deprecation and sender blacklist: deployed/updated in reference history or explicitly empty from birth; not raw archive storage")
}

func TestMainnetContractBlockRejectsIncompleteAdminEvidence(t *testing.T) {
	_, base := readContractHistory(t)
	if err := verifyAdminInterval(base); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*historyData)
	}{
		{"no owner positive control", func(h *historyData) { h.Events[0].Rows = nil }},
		{"wrong last block time", func(h *historyData) { h.Through.Timestamp-- }},
		{"no response count", func(h *historyData) { h.Events[1].PageSize = nil }},
		{"truncated filter", func(h *historyData) { h.Events[2].HasNext = new(bool); *h.Events[2].HasNext = true }},
		{"unmodeled admin change", func(h *historyData) { h.Events[3].Rows = []adminEvent{{}}; one := 1; h.Events[3].PageSize = &one }},
		{"missing blacklist evidence", func(h *historyData) { h.Blacklist[0].Response.Total = nil }},
		{"unconfirmed blacklist positive", func(h *historyData) { h.ControlReceipt.Log = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := base
			h.Events = slices.Clone(base.Events)
			h.Blacklist = slices.Clone(base.Blacklist)
			tc.change(&h)
			if err := verifyAdminInterval(h); err == nil {
				t.Fatal("accepted missing or contradictory historical state evidence")
			}
		})
	}
}
