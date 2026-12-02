package vmoracle

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
)

type historyID struct {
	Number int64
	Hash   string
}
type historyBalance struct {
	Balance int64
	Block   historyID `json:"block_identifier"`
}
type historyInfo struct {
	ID                               string
	Fee, BlockNumber, BlockTimeStamp int64
	ContractAddress                  string `json:"contract_address"`
	ContractResult                   []string
	Log                              []replay.ReceiptLog
	Receipt                          struct {
		Result string
		Total  int64 `json:"energy_usage_total"`
		Fee    int64 `json:"energy_fee"`
		Origin int64 `json:"origin_energy_usage"`
		Stake  int64 `json:"energy_usage"`
		Net    int64 `json:"net_usage"`
		NetFee int64 `json:"net_fee"`
	}
}
type historyCase struct {
	Block, Parent, BalanceAnchor replay.BlockFixture
	Index                        int
	TxID                         string
	Info                         historyInfo
	ParentBalances               []historyBalance
	Trace                        struct {
		Block     historyID `json:"block_identifier"`
		Timestamp int64
		Txs       []struct {
			ID        string `json:"transaction_identifier"`
			Operation []struct {
				Address string
				Amount  int64
			}
		} `json:"transaction_balance_trace"`
	}
}
type adminEvent struct {
	Name    string `json:"event_name"`
	Address string `json:"contract_address"`
	Height  int64  `json:"block_number"`
	Time    int64  `json:"block_timestamp"`
	ID      string `json:"transaction_id"`
	Result  map[string]string
}
type historyWindow struct {
	Block replay.BlockFixture
	Infos []historyInfo
}

type historyData struct {
	Prior         []historyWindow
	SchemaVersion int
	Through       replay.BlockFixture
	Prices        []struct{ Base, Energy, Bandwidth string }
	Cases         map[string]historyCase
	Events        []struct {
		Name, Query string
		Rows        []adminEvent
		PageSize    *int
		HasNext     *bool
	}
	Blacklist []struct {
		Holder, Query string
		Response      struct {
			Total *int
			Data  []struct {
				BlackAddress, TransHash, ContractAddress string
				Time                                     int64
			}
		}
	}
	ControlReceipt historyInfo
}

func readContractHistory(t *testing.T) (*replay.ContractBlockFixture, historyData) {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test", "differential", "testdata")
	f, err := replay.LoadContractBlock(filepath.Join(dir, "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, "contract_block_history.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	raw, err := io.ReadAll(io.LimitReader(z, 4<<20))
	if err != nil || len(raw) == 4<<20 {
		t.Fatalf("invalid history capture: %v", err)
	}
	var meta struct {
		Source struct{ AdministrativeEvidence, HistorySHA256 string }
	}
	fixture, err := os.ReadFile(filepath.Join(dir, "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fixture, &meta); err != nil || meta.Source.AdministrativeEvidence != "contract_block_history.json.gz" || meta.Source.HistorySHA256 != fmt.Sprintf("%x", sha256.Sum256(raw)) {
		t.Fatal("history payload not pinned by target fixture")
	}
	var h historyData
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Fatal(err)
	}
	if h.SchemaVersion != 1 || h.Through.Number != f.Block.Number || h.Through.BlockID != f.Block.BlockID || h.Through.Timestamp != f.Block.Timestamp || len(h.Cases) != 2 || len(h.Prices) != 2 ||
		h.Prices[0].Base != "http://13.228.119.63:8090/wallet" || h.Prices[1].Base != "https://api.trongrid.io/walletsolidity" || h.Prices[0].Energy != h.Prices[1].Energy || h.Prices[0].Bandwidth != h.Prices[1].Bandwidth {
		t.Fatal("missing independent price histories or wrong branch")
	}
	return f, h
}

func historicalHeader(t *testing.T, b replay.BlockFixture) {
	t.Helper()
	header, err := b.CapturedHeader()
	if err != nil {
		t.Fatal(err)
	}
	id, err := block.IDFromHeaderRaw(header.RawData)
	if err != nil || hex.EncodeToString(id) != b.BlockID {
		t.Fatalf("wrong historical header at %d: %v", b.Number, err)
	}
}

// Validate source identity and the native balance independently of the VM result.
// getblockbalance omits transactions with no TRX operations: use IDs, not its array index.
func bindHistory(t *testing.T, c historyCase, owner string, netPrice int64) (*core.Transaction, int64) {
	t.Helper()
	b, err := c.Block.Build()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Block.Check(b); err != nil {
		t.Fatal(err)
	}
	historicalHeader(t, c.Parent)
	historicalHeader(t, c.BalanceAnchor)
	if c.Parent.Number+1 != c.Block.Number || c.Parent.BlockID != c.Block.ParentHash || c.Index < 0 || c.Index >= len(b.Transactions) ||
		c.TxID != c.Block.Transactions[c.Index].TxID || c.TxID != hex.EncodeToString(actuator.TxID(b.Transactions[c.Index])) ||
		c.Info.ID != c.TxID || c.Info.BlockNumber != c.Block.Number || c.Info.BlockTimeStamp != c.Block.Timestamp ||
		len(c.ParentBalances) != 2 || c.ParentBalances[0] != c.ParentBalances[1] || c.ParentBalances[0].Balance <= 0 ||
		c.ParentBalances[0].Block != (historyID{c.BalanceAnchor.Number, c.BalanceAnchor.BlockID}) || c.BalanceAnchor.Number > c.Parent.Number ||
		c.Trace.Block != (historyID{c.Block.Number, c.Block.BlockID}) || c.Trace.Timestamp != c.Block.Timestamp {
		t.Fatal("unbound historical transaction or native state")
	}
	tx := b.Transactions[c.Index]
	if len(tx.Signature) == 0 || len(tx.Ret) != 1 || tx.Ret[0].GetContractRet().String() != c.Info.Receipt.Result || len(c.Info.ContractResult) != 1 {
		t.Fatal("missing committed receipt or signed payload")
	}
	ord := map[string]int{}
	for i, tf := range c.Block.Transactions {
		ord[tf.TxID] = i
	}
	balance := c.ParentBalances[0].Balance
	var debits []int64
	last := -1
	for _, tr := range c.Trace.Txs {
		i, ok := ord[tr.ID]
		if !ok || i <= last {
			t.Fatal("out of order balance trace")
		}
		last = i
		for _, op := range tr.Operation {
			if op.Address != owner {
				continue
			}
			if i < c.Index {
				balance += op.Amount
			}
			if i == c.Index {
				debits = append(debits, op.Amount)
			}
		}
	}
	// Once the TVM was enabled, BandwidthProcessor serializes WITHOUT ret
	// and reserves 64 bytes for one result. Identify the pre-VM bandwidth burn
	// from native operations, not from the energy receipt being tested.
	body := proto.Clone(tx).(*core.Transaction)
	body.Ret = nil
	size := int64(proto.Size(body) + 64)
	r := c.Info.Receipt
	switch {
	case len(debits) == 1 && r.NetFee == 0 && r.Net == size:
		// Covered by bandwidth: no balance debit before VM execution.
	case len(debits) == 2 && debits[0] == -size*netPrice && r.Net == 0 && r.NetFee == -debits[0]:
		balance += debits[0]
	default:
		t.Fatalf("%d: size=%d, price=%d, net=%d fee=%d debits=%v", c.Block.Number, size, netPrice, r.Net, r.NetFee, debits)
	}
	if balance < 0 || debits[len(debits)-1] != -r.Fee {
		t.Fatalf("unexpected native energy debit: %v", debits)
	}
	if r.Fee+r.NetFee != c.Info.Fee {
		t.Fatal("unexpected total fee")
	}
	return tx, balance
}

func TestMainnetContractBlockAdministrativeHistory(t *testing.T) { checkContractHistory(t, nil) }
func TestJavaOracleMainnetContractBlockAdministrativeHistory(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires pinned java-tron")
	}
	client, err := NewOracleClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	requireMainnetReference(t, client)
	checkContractHistory(t, client)
}

func checkContractHistory(t *testing.T, java *OracleClient) {
	t.Helper()
	f, h := readContractHistory(t)
	const token = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	const owner = "41517591d35d313bf6a5e33098284502b045e2bc08"
	origin, _ := hex.DecodeString(owner)
	contract, _ := hex.DecodeString(token)
	st := state.New(db.NewDatabase(db.NewMemKV()))
	goState, javaState := map[string]string{}, map[string]string{}
	var code string
	var measures []map[string]any
	targetEnergy, energyErr := replay.PriceAt(h.Prices[0].Energy, f.Block.Timestamp)
	targetBandwidth, netErr := replay.PriceAt(h.Prices[0].Bandwidth, f.Block.Timestamp)
	if energyErr != nil || netErr != nil || targetEnergy != 100 || targetBandwidth != 1000 {
		t.Fatalf("unexpected target prices: %d/%d sun (%v, %v)", targetEnergy, targetBandwidth, energyErr, netErr)
	}
	for _, name := range []string{"deploy", "ownership"} {
		c := h.Cases[name]
		price, err := replay.PriceAt(h.Prices[0].Energy, c.Block.Timestamp)
		if err != nil {
			t.Fatal(err)
		}
		netPrice, err := replay.PriceAt(h.Prices[0].Bandwidth, c.Block.Timestamp)
		if err != nil {
			t.Fatal(err)
		}
		signed, balance := bindHistory(t, c, owner, netPrice)
		if err := st.Properties.PutInt64([]byte("ENERGY_FEE"), price); err != nil {
			t.Fatal(err)
		}
		if err := st.Properties.SaveLatestBlockHeaderTimestamp(c.Parent.Timestamp); err != nil {
			t.Fatal(err)
		}
		if err := st.Accounts.Put(&core.Account{Address: origin, Balance: balance}); err != nil {
			t.Fatal(err)
		}
		witness, err := hex.DecodeString(c.Block.WitnessAddress)
		if err != nil {
			t.Fatal(err)
		}
		ctx := actuator.BlockContext{Number: c.Block.Number, Timestamp: c.Block.Timestamp, Witness: witness, Version: c.Block.Version}
		res, err := actuator.Apply(st, signed, ctx)
		if err != nil || len(res.Receipts) != 1 {
			t.Fatalf("%s production actuator: %v, %+v", name, err, res)
		}
		ar, oracle := res.Receipts[0], c.Info.Receipt
		after, err := st.Accounts.Get(origin)
		if err != nil || after.GetBalance() != balance-oracle.Fee {
			t.Fatalf("%s: Go post-execution native balance=%d, want %d (%v)", name, after.GetBalance(), balance-oracle.Fee, err)
		}
		if ar.Result != oracle.Result || ar.Energy.EnergyUsageTotal != oracle.Total || ar.Energy.EnergyFee != oracle.Fee || ar.Energy.EnergyUsage != oracle.Stake || ar.Energy.OriginEnergyUsage != oracle.Origin || hex.EncodeToString(ar.Return) != c.Info.ContractResult[0] || hex.EncodeToString(ar.ContractAddress) != c.Info.ContractAddress {
			t.Fatalf("%s: actor result/energy/sun/returnLen=%s/%d/%d/%d, confirmed %s/%d/%d/%d (historical price=%d)", name, ar.Result, ar.Energy.EnergyUsageTotal, ar.Energy.EnergyFee, len(ar.Return), oracle.Result, oracle.Total, oracle.Fee, len(c.Info.ContractResult[0])/2, price)
		}
		wire, err := proto.Marshal(signed)
		if err != nil {
			t.Fatal(err)
		}
		tx := Tx{SignedTransaction: hex.EncodeToString(wire), Owner: owner, Contract: token, FeeLimit: signed.GetRawData().GetFeeLimit(), TxID: c.TxID}
		entry := signed.RawData.Contract[0]
		if name == "deploy" {
			var d core.CreateSmartContract
			if entry.Parameter.UnmarshalTo(&d) != nil || !bytes.Equal(d.OwnerAddress, origin) || !bytes.Equal(d.NewContract.OriginAddress, origin) || d.NewContract.CallValue != 0 {
				t.Fatal("wrong historical constructor")
			}
			tx.Type, tx.Bytecode = "CreateSmartContract", hex.EncodeToString(d.NewContract.Bytecode)
		} else {
			var a core.TriggerSmartContract
			if entry.Parameter.UnmarshalTo(&a) != nil || !bytes.Equal(a.OwnerAddress, origin) || !bytes.Equal(a.ContractAddress, contract) || a.CallValue != 0 {
				t.Fatal("wrong ownership transaction")
			}
			tx.Type, tx.Data = "TriggerSmartContract", hex.EncodeToString(a.Data)
		}
		world := func(storage map[string]string) World {
			accounts := map[string]Account{owner: {Balance: balance}}
			if name != "deploy" {
				accounts[token] = Account{Code: code, Storage: storage}
			}
			return World{Version: c.Block.Version, Block: Block{Number: c.Block.Number, Timestamp: c.Block.Timestamp, Witness: c.Block.WitnessAddress}, DynamicProps: DynamicProps{EnergyFee: price}, Accounts: accounts}
		}
		got, err := Execute(world(goState), tx)
		if err != nil {
			t.Fatal(err)
		}
		if got.EnergyUsed != oracle.Total || got.EnergyFee != oracle.Fee || got.Return != c.Info.ContractResult[0] || !equalOracleStorage(got.StorageWrites, ar.StorageWrites) {
			t.Fatalf("%s: Go VM and production/chain differ", name)
		}
		var logs []LogEntry
		for _, l := range c.Info.Log {
			logs = append(logs, LogEntry{Address: "41" + l.Address, Topics: l.Topics, Data: l.Data})
		}
		var differences []Divergence
		diffLogs(&differences, got.Logs, logs)
		diffLogs(&differences, collectLogs(ar.Logs), logs)
		if len(differences) != 0 {
			t.Fatalf("%s: event mismatch %+v", name, differences)
		}
		var ref Execution
		if java != nil {
			ref, err = java.Execute(world(javaState), tx)
			if err != nil {
				t.Fatal(err)
			}
			if diffs := Diff(got, ref); len(diffs) != 0 {
				t.Fatalf("%s java-tron: %+v", name, diffs)
			}
			for slot, v := range ref.StorageWrites[token] {
				javaState[slot] = v
			}
		}
		for slot, v := range got.StorageWrites[token] {
			goState[slot] = v
		}
		if name == "deploy" {
			checkDepositBudgets(t, java, world(nil), tx, signed, ctx, price)
			b, err := st.Contracts.GetCode(contract)
			if err != nil {
				t.Fatal(err)
			}
			code = hex.EncodeToString(b)
			if code != f.PreState.Accounts[token].Code || len(b) != 14945 || len(ar.Return) != 14689 {
				t.Fatalf("legacy stored code=%d; returned=%d", len(b), len(ar.Return))
			}
		}
		if java != nil {
			measures = append(measures, map[string]any{"case": name, "blockNumber": c.Block.Number, "txID": tx.TxID, "index": c.Index,
				"energyPriceSun": price, "bandwidthPriceSun": netPrice, "callerBalanceAtVMEntrySun": balance, "goCallerAfterEnergySun": after.GetBalance(), "goBaseEnergy": ar.BaseEnergy, "goVMEnergy": got.EnergyUsed, "javaVMEnergy": ref.EnergyUsed, "javaEnergyFeeSun": ref.EnergyFee, "onChainEnergy": oracle.Total, "goEnergyFeeSun": ar.Energy.EnergyFee,
				"confirmedEnergyFeeSun": oracle.Fee, "confirmedNetFeeSun": oracle.NetFee, "returnBytes": len(ar.Return), "storedRuntimeBytes": len(code) / 2})
		}
		t.Logf("%s #%d: signed tx index %d; confirmed energy=%d, price=%d, native burn=%d sun, net fee=%d", name, c.Block.Number, c.Index, oracle.Total, price, oracle.Fee, oracle.NetFee)
	}
	if goState[fmt.Sprintf("%064x", 2)] != f.PreState.Accounts[token].Storage[fmt.Sprintf("%064x", 2)] {
		t.Fatal("ownership history does not produce the token owner in the target")
	}
	checkPrecedingTransfer(t, f, h, code)
	checkAdminStorage(t, f, h, code, goState)
	if file := os.Getenv("GOTRON_HISTORY_REPORT"); java != nil && file != "" && !t.Failed() {
		count := 0
		for _, p := range h.Prior {
			count += len(p.Infos)
		}
		out := map[string]any{"targetBlock": f.Block.Number, "targetBlockID": f.Block.BlockID, "parentBlock": f.ParentHeader.Number, "javaTronRevision": mainnetOracleRevision, "measurements": measures, "precedingReceiptRows": count, "precedingBlocks": len(h.Prior),
			"targetEnergyPriceSun": targetEnergy, "targetBandwidthPriceSun": targetBandwidth, "observedStorageWords": len(f.PreState.Accounts[token].Storage), "storageProvenance": "reconstructed from deployment, admin events, closed holder ledger and approval history since activation; not raw archive state",
			"notVerified": []string{"raw parent resource accounts and dynamic ContractState", "target caller/origin split and bandwidth bill", "whole-block execution"}}
		if err := writeMeteringReport(file, out); err != nil {
			t.Fatal(err)
		}
	}
}
