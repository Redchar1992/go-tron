package vmoracle

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/tvm"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type approvalActivity struct {
	Block, Timestamp int64
	TxID             string
}
type approvalAccount struct {
	resourceCase               // exact same parent balance query, explicit presence and two replies
	BalanceAnchor, BirthParent replay.BlockFixture
	HistoryURL                 string
	PageSize                   *int
	HasNext                    *bool
	History                    []approvalActivity
	CreateTime                 int64
}
type approvalHistory struct {
	SchemaVersion  int
	Parent, Target string
	BalanceNodes   []string
	Earlier        []historyWindow
	Accounts       []approvalAccount
}

func readApprovalInput(t *testing.T, path, digest string, out any) {
	t.Helper()
	file, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer file.Close()
	z, e := gzip.NewReader(file)
	if e != nil {
		t.Fatal(e)
	}
	defer z.Close()
	raw, e := io.ReadAll(io.LimitReader(z, 4<<20))
	if e != nil || len(raw) >= 4<<20 || fmt.Sprintf("%x", sha256.Sum256(raw)) != digest {
		t.Fatalf("unbound history or receipts: %s", path)
	}
	if e = json.Unmarshal(raw, out); e != nil {
		t.Fatal(e)
	}
}

type approvalInterval struct {
	fixture    *replay.ContractBlockFixture
	windows    []historyWindow
	accounts   []approvalAccount
	grantedSUN map[string]int64
	price      int64
}

// The two accounts first appear within six blocks of the target. Inspect every signed
// transaction and receipt in the interval, not just a negative address-index query.
func verifiedApprovalInterval(t *testing.T) approvalInterval {
	t.Helper()
	f, h := readContractHistory(t)
	resources := readResourceHistory(t, f)
	dir := filepath.Join(repoRoot(t), "test", "differential", "testdata")
	raw, e := os.ReadFile(filepath.Join(dir, "contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	var meta struct {
		Source struct{ ApprovalEvidence, ApprovalSHA256 string }
	}
	if e = json.Unmarshal(raw, &meta); e != nil || meta.Source.ApprovalEvidence != "contract_block_approvals.json.gz" {
		t.Fatal("no bound approval history")
	}
	var ah approvalHistory
	readApprovalInput(t, filepath.Join(dir, meta.Source.ApprovalEvidence), meta.Source.ApprovalSHA256, &ah)
	var target []historyInfo
	readApprovalInput(t, filepath.Join(dir, "contract_block.receipts.json.gz"), f.ReceiptArchiveSHA256, &target)
	if ah.SchemaVersion != 1 || ah.Parent != f.ParentHeader.BlockID || ah.Target != f.Block.BlockID || !slices.Equal(ah.BalanceNodes, resources.BalanceNodes) || len(ah.Accounts) != 2 || len(ah.Earlier) != 3 || len(h.Prior) != 3 {
		t.Fatal("wrong approval evidence scope")
	}
	windows := append(slices.Concat(ah.Earlier, h.Prior), historyWindow{f.Block, target})
	blockByHeight := map[int64]replay.BlockFixture{}
	tracked := map[string]bool{}
	holderCall := map[string]string{}
	principals := map[string]int64{}
	for n, a := range ah.Accounts {
		if a.Index != []int{110, 131}[n] || len(a.Owner) != 42 || a.Owner[:2] != "41" || tracked[a.Owner] {
			t.Fatal("wrong approval cohort")
		}
		tracked[a.Owner] = true
		holderCall[a.Owner] = f.Block.Transactions[a.Index].TxID
	}
	byID := map[string]*core.Transaction{}
	activity := map[string][]approvalActivity{}
	infos := map[string]historyInfo{}
	positions := map[string]int{}
	grants := map[string][]string{}
	approvalTopic := fmt.Sprintf("%x", crypto.Keccak256([]byte("Approval(address,address,uint256)")))
	for wi, w := range windows {
		b, e := w.Block.Build()
		if e != nil {
			t.Fatal(e)
		}
		if e = w.Block.Check(b); e != nil {
			t.Fatal(e)
		}
		if w.Block.Number != f.Block.Number-6+int64(wi) || (wi > 0 && w.Block.ParentHash != windows[wi-1].Block.BlockID) || len(w.Infos) != len(b.Transactions) {
			t.Fatal("unlinked or incomplete receipt interval")
		}
		blockByHeight[w.Block.Number] = w.Block
		for i, signed := range b.Transactions {
			row := w.Infos[i]
			id := fmt.Sprintf("%x", actuator.TxID(signed))
			if row.ID != id || w.Block.Transactions[i].TxID != id || byID[id] != nil || row.BlockNumber != w.Block.Number || row.BlockTimeStamp != w.Block.Timestamp || len(signed.RawData.Contract) != 1 || len(signed.Ret) != 1 {
				t.Fatalf("unbound receipt at %d/%d", w.Block.Number, i)
			}
			entry := signed.RawData.Contract[0]
			m, e := entry.Parameter.UnmarshalNew()
			if e != nil {
				t.Fatal(e)
			}
			rm := m.ProtoReflect()
			if string(rm.Descriptor().Name()) != entry.Type.String() {
				t.Fatal("contract tag does not match payload")
			}
			isVM := entry.Type == core.Transaction_Contract_TriggerSmartContract || entry.Type == core.Transaction_Contract_CreateSmartContract
			if (isVM && signed.Ret[0].GetContractRet().String() != row.Receipt.Result) || (!isVM && (row.Receipt.Result != "" || len(row.Log) != 0)) {
				t.Fatalf("wrong receipt kind or result at %d/%d", w.Block.Number, i)
			}
			byID[id], infos[id], positions[id] = signed, row, i
			relevant := map[string]bool{}
			for _, name := range []protoreflect.Name{"owner_address", "to_address", "receiver_address", "account_address"} {
				if field := rm.Descriptor().Fields().ByName(name); field != nil {
					who := hex.EncodeToString(rm.Get(field).Bytes())
					if tracked[who] {
						relevant[who] = true
					}
				}
			}
			for who := range relevant {
				activity[who] = append(activity[who], approvalActivity{row.BlockNumber, row.BlockTimeStamp, id})
			}
			for _, log := range row.Log {
				if log.Address != historicalUSDT[2:] || len(log.Topics) == 0 || log.Topics[0] != approvalTopic {
					continue
				}
				if len(log.Topics) != 3 || len(log.Topics[1]) != 64 {
					t.Fatal("malformed USDT Approval in full interval")
				}
				who := "41" + log.Topics[1][24:]
				if tracked[who] && id != holderCall[who] {
					grants[who] = append(grants[who], id)
				}
			}
		}
	}
	if len(infos) != 2592+556 {
		t.Fatalf("incorrect historical interval: %d", len(infos))
	}
	// Validate all 186 target-native operations using the shared verifier before
	// checking that neither allowance owner spent/received liquid TRX before entry.
	bindFaultFunding(t, f, resources)
	price, e := replay.PriceAt(h.Prices[0].Energy, f.Block.Timestamp)
	if e != nil || price != 100 {
		t.Fatal("wrong historical energy price")
	}
	for n, a := range ah.Accounts {
		owner := a.Owner
		id := f.Block.Transactions[a.Index].TxID
		last := len(a.History) - 1
		url := "https://api.trongrid.io/v1/accounts/" + owner + "/transactions?only_confirmed=true&min_timestamp=0&max_timestamp=" + strconv.FormatInt(f.Block.Timestamp, 10) + "&order_by=block_timestamp%2Casc&limit=200"
		if a.HistoryURL != url || a.PageSize == nil || *a.PageSize != len(a.History) || a.HasNext == nil || *a.HasNext || last != 2+n || !slices.Equal(activity[owner], a.History) || a.History[last].TxID != id || len(grants[owner]) != 0 {
			t.Fatalf("wrong or incomplete activity/approval interval at %d", a.Index)
		}
		first := a.History[0]
		birth := blockByHeight[first.Block]
		historicalHeader(t, a.BirthParent)
		if a.BirthParent.Number+1 != birth.Number || a.BirthParent.BlockID != birth.ParentHash || a.CreateTime != a.BirthParent.Timestamp {
			t.Fatal("unbound account activation time")
		}
		var signedCall *core.TriggerSmartContract
		for j, link := range a.History {
			tx := byID[link.TxID]
			entry := tx.RawData.Contract[0]
			m, e := entry.Parameter.UnmarshalNew()
			if e != nil {
				t.Fatal(e)
			}
			// Incoming funders may use permission keys different from their owner
			// address. Bind all wire signatures to the Merkle leaf; authenticate the
			// allowance holder below, without claiming historic funder permissions.
			if len(tx.Signature) == 0 || tx.Ret[0].GetContractRet().String() != "SUCCESS" {
				t.Fatal("unsigned or unsuccessful indexed activity")
			}
			for _, signature := range tx.Signature {
				if len(signature) != 65 {
					t.Fatal("malformed confirmed activity signature")
				}
			}
			switch op := m.(type) {
			case *core.TransferContract:
				if hex.EncodeToString(op.ToAddress) != owner || op.Amount != []int64{10_000_000, 811_801}[n] || (n == 0 && (j != 0 || positions[link.TxID] != 290 || infos[link.TxID].Fee != 1_100_000)) || (n == 1 && (j != 2 || positions[link.TxID] != 273)) {
					t.Fatal("not the signed activation/funding transfer")
				}
			case *core.AccountCreateContract:
				if n != 1 || j != 0 || positions[link.TxID] != 20 || hex.EncodeToString(op.AccountAddress) != owner || infos[link.TxID].Fee != 1_000_000 {
					t.Fatal("wrong explicit account creation")
				}
			case *core.DelegateResourceContract:
				if j != 1 || hex.EncodeToString(op.ReceiverAddress) != owner || op.Balance != []int64{28_401_000_000, 30_436_881_227}[n] || positions[link.TxID] != []int{66, 52}[n] || op.Resource != core.ResourceCode_ENERGY {
					t.Fatal("wrong incoming delegation; principal is not available quota")
				}
				principals[owner] = op.Balance
			case *core.TriggerSmartContract:
				if j != last || len(tx.Signature) != 1 || !crypto.VerifyTransactionSignature(actuator.TxID(tx), tx.Signature[0], op.OwnerAddress) || hex.EncodeToString(op.OwnerAddress) != owner || hex.EncodeToString(op.ContractAddress) != historicalUSDT || len(op.Data) != 68 || hex.EncodeToString(op.Data[:4]) != "095ea7b3" || !bytes.Equal(op.Data[4:16], make([]byte, 12)) || op.CallValue != 0 || op.CallTokenValue != 0 || op.TokenId != 0 {
					t.Fatal("not the holder's signed zero-value approve")
				}
				signedCall = op
			default:
				t.Fatalf("unmodeled account activity: %s", entry.Type)
			}
		}
		if signedCall == nil {
			t.Fatal("expected a signed approve")
		}
		historicalHeader(t, a.BalanceAnchor)
		if a.Query.Account.Address != owner || a.Query.Block != (historyID{f.ParentHeader.Number, f.ParentHeader.BlockID}) || len(a.Balances) != 2 || !reflect.DeepEqual(a.Balances[0], a.Balances[1]) || a.Balances[0].Balance == nil || a.Balances[0].Block != (historyID{a.BalanceAnchor.Number, a.BalanceAnchor.BlockID}) || blockByHeight[a.BalanceAnchor.Number].BlockID != a.BalanceAnchor.BlockID {
			t.Fatal("unbound parent liquid funding")
		}
		for _, tr := range resources.Trace.Txs {
			if positions[tr.ID] > a.Index {
				continue
			}
			for _, op := range tr.Operation {
				if op.Address == owner {
					t.Fatal("historical balance changed before/within approval")
				}
			}
		}
		liquid := *a.Balances[0].Balance
		cap := min(liquid, byID[id].RawData.FeeLimit) / price
		if cap != []int64{100_000, 8118}[n] || slices.Contains(f.Scope.ContractTxIDs, id) != (n == 0) {
			t.Fatalf("scope must follow independent funding, not the receipt: %d", a.Index)
		}
		if n == 0 && f.PreState.Accounts[owner].Balance != liquid {
			t.Fatal("fixture does not use historical balance")
		}
	}
	return approvalInterval{f, windows, ah.Accounts, principals, price}
}

func TestMainnetContractBlockApprovalHistory(t *testing.T) {
	interval := verifiedApprovalInterval(t)
	f := interval.fixture
	for n, a := range interval.accounts {
		row := interval.windows[len(interval.windows)-1].Infos[a.Index]
		id, owner := f.Block.Transactions[a.Index].TxID, a.Owner
		_, tx, e := signedContractBlockWorld(f, id)
		if e != nil {
			t.Fatal(e)
		}
		data, e := hex.DecodeString(tx.Data)
		if e != nil || len(data) != 68 {
			t.Fatal("malformed approval")
		}
		approvalTopic := fmt.Sprintf("%x", crypto.Keccak256([]byte("Approval(address,address,uint256)")))
		wantTopics := []string{approvalTopic, fmt.Sprintf("%064s", owner[2:]), hex.EncodeToString(data[4:36])}
		amount := hex.EncodeToString(data[36:])
		if len(row.Log) != 1 || row.Log[0].Address != historicalUSDT[2:] || !slices.Equal(row.Log[0].Topics, wantTopics) || row.Log[0].Data != amount || !slices.Equal(row.ContractResult, []string{fmt.Sprintf("%064x", 1)}) {
			t.Fatal("independent target Approval event/return disagrees with signed intent")
		}
		if n == 0 {
			verifyApprovalSlot(t, f, id, owner, hex.EncodeToString(data[16:36]), amount, *a.Balances[0].Balance/interval.price)
		}
	}
	t.Log("2,592 prior receipt identities and 556 target rows; direct history and initial allowances for both holders")
}

// Solidity allowed[owner][spender], mapping at seed 1. Bind both key order and
// the write to observable behavior of the actual deployed runtime on disposable worlds.
func verifyApprovalSlot(t *testing.T, f *replay.ContractBlockFixture, id, owner, spender, amount string, cap int64) {
	t.Helper()
	word := func(addr string) []byte { return approvalAddressWord(t, addr) }
	key := approvalKey(t, owner, spender)
	zero := fmt.Sprintf("%064x", 0)
	w, tx, r, e := contractBlockOracleInputFor(f, id)
	if e != nil {
		t.Fatal(e)
	}
	acc := w.Accounts[tx.Contract]
	start, ok := acc.Storage[key]
	if !ok || start != zero || len(r.StorageWrites) != 1 || !maps.Equal(r.StorageWrites[tx.Contract], map[string]string{key: amount}) {
		t.Fatal("fixture allowance does not follow creation history and signed amount")
	}
	read := func(a, b, want string) {
		q := tx
		q.Data = "dd62ed3e" + hex.EncodeToString(word(a)) + hex.EncodeToString(word(b))
		v, e := Execute(w, q)
		if e != nil || v.Result != "SUCCESS" || v.Return != want || storageSlotCount(v.StorageWrites) != 0 || len(v.Logs) != 0 {
			t.Fatalf("allowance getter(%s,%s): %s %s %v", a, b, v.Result, v.Return, e)
		}
	}
	read(owner[2:], spender, zero)
	// Hold the factor fixed by the disjoint calibration test, not the approval receipt.
	meterWorld(&w, tx.Contract, 34_000)
	steps := 0
	run, e := executeTraced(w, tx, func(depth, pc int, op tvm.OpCode, _ uint64) {
		steps++
		switch op {
		case tvm.GAS, tvm.CALL, tvm.CALLCODE, tvm.CALLTOKEN, tvm.DELEGATECALL, tvm.STATICCALL, tvm.CREATE, tvm.CREATE2, tvm.SELFDESTRUCT:
			t.Fatalf("result could depend on extra budget or external state at %d (%v)", pc, op)
		}
		if depth != 0 {
			t.Fatal("unexpected child frame")
		}
	})
	if e != nil || steps == 0 || run.Result != "SUCCESS" || run.EnergyLimit != cap || run.EnergyUsed != 99_764 || run.EnergyUsed >= cap || !equalOracleStorage(run.StorageWrites, r.StorageWrites) {
		t.Fatalf("independent liquid-only bound failed: limit=%d used=%d err=%v", run.EnergyLimit, run.EnergyUsed, e)
	}
	acc.Storage[key] = amount
	read(owner[2:], spender, amount)
	read(spender, owner[2:], zero)
	read(owner[2:], historicalUSDT[2:], zero)
	// This deployed TRON contract permits a nonzero allowance to be replaced;
	// do not import an Ethereum token's reset-to-zero rule. Equal-value approval
	// emits the event without a net delta; lowering and revoking change this key.
	again, e := Execute(w, tx)
	if e != nil || again.Result != "SUCCESS" || again.Return != fmt.Sprintf("%064x", 1) || len(again.Logs) != 1 || again.Logs[0].Data != amount || storageSlotCount(again.StorageWrites) != 0 {
		t.Fatalf("same-amount approval: %s, logs=%d writes=%d err=%v", again.Result, len(again.Logs), storageSlotCount(again.StorageWrites), e)
	}
	for _, replacement := range []string{fmt.Sprintf("%064x", 7), zero} {
		q := tx
		q.Data = tx.Data[:72] + replacement
		v, e := Execute(w, q)
		if e != nil || v.Result != "SUCCESS" || v.Return != again.Return || len(v.Logs) != 1 || v.Logs[0].Data != replacement || !slices.Equal(v.Logs[0].Topics, again.Logs[0].Topics) || len(v.StorageWrites) != 1 || !maps.Equal(v.StorageWrites[tx.Contract], map[string]string{key: replacement}) {
			t.Fatalf("replacement control failed %s: result=%s writes=%v err=%v", replacement, v.Result, v.StorageWrites, e)
		}
		acc.Storage[key] = replacement
		read(owner[2:], spender, replacement)
	}
}

func approvalAddressWord(t *testing.T, addr string) []byte {
	t.Helper()
	b, e := hex.DecodeString(addr)
	if e != nil || len(b) != 20 {
		t.Fatal("not a 20-byte address")
	}
	return append(make([]byte, 12), b...)
}

func approvalKey(t *testing.T, owner, spender string) string {
	t.Helper()
	seed := make([]byte, 32)
	seed[31] = 1
	inner := crypto.Keccak256(append(approvalAddressWord(t, owner[2:]), seed...))
	return hex.EncodeToString(crypto.Keccak256(append(approvalAddressWord(t, spender), inner...)))
}
