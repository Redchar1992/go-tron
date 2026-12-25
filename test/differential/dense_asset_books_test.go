package differential

import (
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

const densePrestateAnchorID = "00000000002dc6c07171644d5c0ae0bd8027ae49a16ba3da019c294a837fb789"

type denseAssetKey struct{ name, address string }

type denseAssetBooks struct {
	mirrors map[string]string
	units   map[denseAssetKey]int64
}

// seedDenseAssetBooks supplies an explicit synthetic prestate for dense.json.
// The wire names, spenders and minimum opening units come from the ordered
// transfers AFTER the anchor. The fixture has no issuance rows or balances:
// mirror IDs and issuers below are test-local, NOT inferred mainnet metadata.
// No recipient balances, TRX, fees or resource state are seeded here.
func seedDenseAssetBooks(t *testing.T, st *state.State) denseAssetBooks {
	t.Helper()
	books := denseAssetBooks{map[string]string{}, map[denseAssetKey]int64{}}
	if err := st.Properties.PutInt64([]byte("ALLOW_SAME_TOKEN_NAME"), 0); err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct {
		name, mirrorID, spender string
		units                   int64
	}{
		{"Kiss", "1", "41d2dd385ede8f30a0dd94d9ab14ecd0323204b611", 5005},
		{"RingCoin", "2", "41adb988b91205495cc7a1ac29a4fcedf1266eb8d3", 1},
		{"IPFS", "3", "41d13433f53fdf88820c2e530da7828ce15d6585cb", 19},
		{"CoffeeTRX", "4", "41edfd6bd3f4e2656d61ba0e01c7d7ec7fc244e946", 17},
		{"Emoney", "5", "41edfd6bd3f4e2656d61ba0e01c7d7ec7fc244e946", 2500},
	} {
		if err := st.AssetIssues.Put(&core.AssetIssueContract{
			Name: []byte(row.name), Id: row.mirrorID, OwnerAddress: addr21(0xe0 + byte(i)),
		}, false); err != nil {
			t.Fatal(err)
		}
		addr, err := hex.DecodeString(row.spender)
		if err != nil {
			t.Fatal(err)
		}
		a, err := st.Accounts.Get(addr)
		switch {
		case errors.Is(err, db.ErrNotFound):
			a = &core.Account{Address: addr, Asset: map[string]int64{}, AssetV2: map[string]int64{}}
		case err != nil:
			t.Fatal(err)
		}
		a.Asset[row.name], a.AssetV2[row.mirrorID] = row.units, row.units
		if err := st.Accounts.Put(a); err != nil {
			t.Fatal(err)
		}
		books.mirrors[row.name] = row.mirrorID
		books.units[denseAssetKey{row.name, string(addr)}] = row.units
	}
	return books
}

// Check actual debit/credit and both balance maps after each applied block,
// rather than counting captured TRC10 transactions as executions by their root.
func (books denseAssetBooks) checkTransfers(t *testing.T, st *state.State, b *core.Block) int {
	t.Helper()
	var touched []denseAssetKey
	for i, tx := range b.GetTransactions() {
		for _, c := range tx.GetRawData().GetContract() {
			if c.GetType() != core.Transaction_Contract_TransferAssetContract {
				continue
			}
			param := new(core.TransferAssetContract)
			if err := c.GetParameter().UnmarshalTo(param); err != nil {
				t.Fatal(err)
			}
			name, amount := string(param.GetAssetName()), param.GetAmount()
			from, to := denseAssetKey{name, string(param.GetOwnerAddress())}, denseAssetKey{name, string(param.GetToAddress())}
			if _, ok := books.mirrors[name]; !ok || amount <= 0 || books.units[from] < amount {
				t.Fatalf("dense block %d tx %d: unexpected debit of %d %q from %x", block.Number(b), i, amount, name, from.address)
			}
			books.units[from] -= amount
			books.units[to] += amount
			touched = append(touched, from, to)
		}
	}
	for _, k := range touched {
		a, err := st.Accounts.Get([]byte(k.address))
		if err != nil {
			t.Fatalf("dense block %d: load account %x: %v", block.Number(b), k.address, err)
		}
		v1, hasV1 := a.GetAsset()[k.name]
		v2, hasV2 := a.GetAssetV2()[books.mirrors[k.name]]
		if want := books.units[k]; !hasV1 || !hasV2 || v1 != want || v2 != want {
			t.Fatalf("dense block %d: %q %x V1=%d/%t V2=%d/%t; want %d in both",
				block.Number(b), k.name, k.address, v1, hasV1, v2, hasV2, want)
		}
	}
	return len(touched) / 2
}
