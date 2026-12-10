package vmoracle

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/replay"
)

type indexedAction struct {
	Root, From, To, Note string
	Value                int64
	Rejected             bool
}
type scanAction struct {
	Hash, From, To, Note string
	InternalHash         string `json:"internal_hash"`
	Block, Timestamp     int64
	Rejected, Confirmed  *bool
	Value                *int64 `json:"call_value"`
}
type actionPage struct {
	Start, Limit, Total, RangeTotal int
	TotalHitsAccurate               bool
	Data                            []scanAction
}
type archiveAction struct {
	Hash, CallerAddress, TransferToAddress, Note string
	TransactionIndex                             *int
	Rejected                                     json.RawMessage
	CallValueInfo                                []struct {
		CallValue json.RawMessage
		TokenID   json.RawMessage
	}
}
type indexedBlock struct {
	SQD struct {
		Header struct {
			Number, Timestamp int64
			Hash, ParentHash  string
		}
		InternalTransactions []archiveAction
	}
	Pages        []actionPage
	ControlBlock *replay.BlockFixture
}
type actionWitness struct {
	SchemaVersion                              int
	ScanEndpoint, SQDEndpoint, ControlEndpoint string
	Blocks                                     []indexedBlock
}

func readActionWitness(t *testing.T) actionWitness {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test", "differential", "testdata")
	raw, err := os.ReadFile(filepath.Join(dir, "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Source struct{ InternalActions, InternalActionsSHA256 string }
	}
	if json.Unmarshal(raw, &m) != nil || m.Source.InternalActions != "contract_block.internal-actions.json.gz" {
		t.Fatal("missing internal-action input")
	}
	var witness actionWitness
	readApprovalInput(t, filepath.Join(dir, m.Source.InternalActions), m.Source.InternalActionsSHA256, &witness)
	if witness.SchemaVersion != 1 || witness.ScanEndpoint != "https://apilist.tronscanapi.com/api/internal-transaction" || witness.SQDEndpoint != "https://portal.sqd.dev/datasets/tron-mainnet/stream" || witness.ControlEndpoint != "https://api.trongrid.io/wallet/getblockbynum" || len(witness.Blocks) != 9 {
		t.Fatal("unexpected published range or sources")
	}
	return witness
}

// Each publisher has a different parent identity and address encoding. Close every
// TRONSCAN page, then join SQD's index to the canonical signed body, not page order.
func reconcileActions(b replay.BlockFixture, view indexedBlock) (map[string]indexedAction, error) {
	header := view.SQD.Header
	if header.Number != b.Number || header.Hash != b.BlockID || header.ParentHash != b.ParentHash || header.Timestamp != b.Timestamp {
		return nil, fmt.Errorf("SQD header disagrees at %d", b.Number)
	}
	pages := view.Pages
	if len(pages) == 0 || pages[0].Total < 0 || pages[0].Total > 500 || len(pages) != max(1, (pages[0].Total+49)/50) {
		return nil, fmt.Errorf("unclosed page count")
	}
	scan := map[string]indexedAction{}
	for i, page := range pages {
		start := 50 * i
		if page.Start != start || page.Limit != 50 || !page.TotalHitsAccurate || page.Total != pages[0].Total || page.RangeTotal != page.Total || len(page.Data) != min(50, page.Total-start) {
			return nil, fmt.Errorf("incomplete page %d/%d", b.Number, start)
		}
		for _, r := range page.Data {
			from, e1 := address.FromBase58(r.From)
			to, e2 := address.FromBase58(r.To)
			raw, e3 := hex.DecodeString(r.InternalHash)
			if e1 != nil || e2 != nil || e3 != nil || len(raw) != 32 || r.Block != b.Number || r.Timestamp != b.Timestamp || r.Confirmed == nil || !*r.Confirmed || r.Rejected == nil || r.Value == nil || *r.Value < 0 || r.Note == "" {
				return nil, fmt.Errorf("invalid confirmed row %s", r.InternalHash)
			}
			if _, ok := scan[r.InternalHash]; ok {
				return nil, fmt.Errorf("duplicate TRONSCAN internal hash")
			}
			scan[r.InternalHash] = indexedAction{r.Hash, from.Hex(), to.Hex(), r.Note, *r.Value, *r.Rejected}
		}
	}
	sqd := map[string]indexedAction{}
	for _, r := range view.SQD.InternalTransactions {
		if r.TransactionIndex == nil || *r.TransactionIndex < 0 || *r.TransactionIndex >= len(b.Transactions) || len(r.CallValueInfo) != 1 || string(r.CallValueInfo[0].TokenID) != "null" {
			return nil, fmt.Errorf("foreign SQD index or unexpected call assets")
		}
		note, err := hex.DecodeString(r.Note)
		if err != nil || len(note) == 0 {
			return nil, fmt.Errorf("undecodable SQD action")
		}
		if _, ok := sqd[r.Hash]; ok {
			return nil, fmt.Errorf("duplicate SQD internal hash")
		}
		var value int64 // SQD represents protobuf defaults as explicit null.
		var rejected bool
		// Missing fields are not explicit nulls. Unmarshal(null) leaves a Go
		// scalar at zero; these two defaults are documented by the SQD format.
		if err := json.Unmarshal(r.Rejected, &rejected); err != nil {
			return nil, fmt.Errorf("unknown SQD rejection status")
		}
		if err := json.Unmarshal(r.CallValueInfo[0].CallValue, &value); err != nil || value < 0 {
			return nil, fmt.Errorf("unknown SQD call value")
		}

		sqd[r.Hash] = indexedAction{b.Transactions[*r.TransactionIndex].TxID, r.CallerAddress, r.TransferToAddress, string(note), value, rejected}
	}
	if !maps.Equal(scan, sqd) {
		return nil, fmt.Errorf("internal actions disagree at %d: TRONSCAN=%d SQD=%d", b.Number, len(scan), len(sqd))
	}
	return scan, nil
}

func verifyApprovalActions(t *testing.T, interval approvalInterval) map[string]indexedAction {
	t.Helper()
	w := readActionWitness(t)
	net := map[string]indexedAction{}
	counts := []int{9, 30, 27, 24, 3, 67, 48, 18, 15}
	for i, v := range w.Blocks {
		control := i == 0 || i == 8
		var b replay.BlockFixture
		if control {
			if v.ControlBlock == nil {
				t.Fatal("missing signed feature control")
			}
			b = *v.ControlBlock
			full, err := b.Build()
			if err != nil {
				t.Fatal(err)
			}
			if err = b.Check(full); err != nil {
				t.Fatal(err)
			}
		} else {
			if v.ControlBlock != nil {
				t.Fatal("cannot replace signed history block with indexer block")
			}
			b = interval.windows[i-1].Block // already rehashed by verifiedApprovalInterval
		}
		rows, err := reconcileActions(b, v)
		if err != nil || len(rows) != counts[i] {
			t.Fatalf("actions at %d: rows=%d err=%v", b.Number, len(rows), err)
		}
		if control {
			h, root, grant := int64(83009492), "2f507e3f06a1700d153c002c30747bd494f5cef7d6a535645bfec1917027f959", int64(32_595_000_000)
			if i == 8 {
				h, root, grant = 87723384, "f35cac343dcb5d2950f317de8c0b4eb7a10bc28137bd131a09e377c897ae7efd", 709_271_000_000
			}
			count, delegations := 0, 0
			for _, r := range rows {
				if r.Root != root {
					continue
				}
				count++
				if !r.Rejected && r.Note == "delegateResourceOfEnergy" && r.Value == grant && r.From != r.To {
					delegations++
				}
			}
			if b.Number != h || count != 9 || delegations != 1 {
				t.Fatal("missing bracketing featured-action positive control")
			}
			continue
		}
		for id, row := range rows {
			if _, exists := net[id]; exists {
				t.Fatal("duplicate action across blocks")
			}
			net[id] = row
		}
	}
	return net
}

func TestMainnetContractBlockRejectsIncompleteActionIndexes(t *testing.T) {
	i := verifiedApprovalInterval(t)
	w := readActionWitness(t)
	b, v := i.windows[4].Block, w.Blocks[5] // 67 rows, two pages
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		mutate func(*indexedBlock)
	}{
		{"missing final page", func(v *indexedBlock) { v.Pages = v.Pages[:1] }},
		{"estimated total", func(v *indexedBlock) { v.Pages[1].TotalHitsAccurate = false }},
		{"duplicate across pages", func(v *indexedBlock) { v.Pages[1].Data[0] = v.Pages[0].Data[0] }},
		{"foreign header", func(v *indexedBlock) { v.SQD.Header.Hash = v.SQD.Header.ParentHash }},
		{"wrong canonical parent transaction", func(v *indexedBlock) { n := 0; v.SQD.InternalTransactions[0].TransactionIndex = &n }},
		{"changed caller", func(v *indexedBlock) { v.SQD.InternalTransactions[0].CallerAddress = i.accounts[0].Owner }},
		{"different asset", func(v *indexedBlock) {
			v.SQD.InternalTransactions[0].CallValueInfo[0].TokenID = json.RawMessage(`"1000001"`)
		}},
		{"changed value", func(v *indexedBlock) {
			v.SQD.InternalTransactions[0].CallValueInfo[0].CallValue = json.RawMessage("42")
		}},
		{"missing rejection flag", func(v *indexedBlock) { v.SQD.InternalTransactions[0].Rejected = nil }},
		{"missing call value", func(v *indexedBlock) { v.SQD.InternalTransactions[0].CallValueInfo[0].CallValue = nil }},
		{"missing action", func(v *indexedBlock) { v.SQD.InternalTransactions = v.SQD.InternalTransactions[1:] }},
	} {
		t.Run(c.name, func(t *testing.T) {
			var x indexedBlock
			if err := json.Unmarshal(raw, &x); err != nil {
				t.Fatal(err)
			}
			c.mutate(&x)
			if _, err := reconcileActions(b, x); err == nil {
				t.Fatal("accepted incomplete or inconsistent published action table")
			}
		})
	}
}
