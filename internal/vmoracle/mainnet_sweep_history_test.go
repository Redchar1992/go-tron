package vmoracle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

const (
	sweepRecipient       = "417452f02038a6039b730c7ec929a3380ff1b4a6e7"
	sweepSource          = "41208227e02dfe6742caa77d0e42eb96141e8c9913"
	sweepPrincipal int64 = 7_593_000_000
	sweepControl         = 538
)

type sweepCall struct {
	index int
	tx    Tx
}
type sweepHistory struct {
	SchemaVersion int
	Block         replay.BlockFixture
	Actions       indexedBlock
	Births        []struct {
		Source, Address string
		Created         int64
	}
	Guards []struct {
		Holder, Query string
		Response      struct {
			Total *int
			Data  []struct {
				TransHash, BlackAddress, ContractAddress string
				Time                                     int64
			}
		}
	}
}

type sweepBatch struct {
	fixture *replay.ContractBlockFixture
	calls   []sweepCall
	// Kept outside PreState: this is a separate experiment, not a permission
	// to add modeled stocks to the normal replay.
	words    map[string]string
	capacity int64
}

// The control's stake charge rules out <= 19/2 Energy per whole TRX.
// Allow a unit for rounding and never round up the recipient's stake.
// This is GROSS capacity, not recovered quota or proof of fee attribution.
func sweepCapacity(controlSUN, used, grantSUN int64) (int64, error) {
	if controlSUN <= 0 || controlSUN > math.MaxInt64/19 || grantSUN < 1_000_000 || grantSUN > math.MaxInt64/19 ||
		used <= controlSUN*19/2_000_000+1 {
		return 0, fmt.Errorf("unproven energy density")
	}
	return (grantSUN / 1_000_000) * 19 / 2, nil
}

func sweepSlot(who string) string {
	var data [64]byte
	b, _ := hex.DecodeString(who)
	copy(data[12:32], b[1:])
	return hex.EncodeToString(crypto.Keccak256(data[:]))
}

// Discover against parsed protobuf, not the capture script's JSON decoding.
// No target result, log, fee or ret is an input to selection or capacity.
func signedSweeps(f *replay.ContractBlockFixture) ([]sweepCall, error) {
	var calls []sweepCall
	seen := map[string]bool{}
	for i, tf := range f.Block.Transactions {
		full, e := tf.BuildTx()
		if e != nil || len(full.GetRawData().GetContract()) != 1 {
			return nil, fmt.Errorf("invalid transaction at %d", i)
		}
		c := full.RawData.Contract[0]
		if c.GetType() != core.Transaction_Contract_TriggerSmartContract {
			continue
		}
		var call core.TriggerSmartContract
		if e = c.Parameter.UnmarshalTo(&call); e != nil {
			return nil, e
		}
		if hex.EncodeToString(call.ContractAddress) != historicalUSDT || len(call.Data) != 68 || hex.EncodeToString(call.Data[16:36]) != sweepRecipient[2:] || hex.EncodeToString(call.Data[:4]) != "a9059cbb" {
			continue
		}
		owner := hex.EncodeToString(call.OwnerAddress)
		if owner == sweepRecipient || seen[owner] || len(call.OwnerAddress) != 21 || call.OwnerAddress[0] != 65 ||
			!bytes.Equal(call.Data[4:16], make([]byte, 12)) || new(big.Int).SetBytes(call.Data[36:]).Sign() <= 0 ||
			call.CallValue != 0 || call.CallTokenValue != 0 || call.TokenId != 0 || full.RawData.FeeLimit != 50_000_000 || len(full.RawData.Data) != 0 ||
			!transferSignaturesMatch(full, call.OwnerAddress, false) || hex.EncodeToString(actuator.TxID(full)) != tf.TxID ||
			slices.Contains(f.Scope.ContractTxIDs, tf.TxID) || i == sweepControl {
			return nil, fmt.Errorf("non-independent signed call at %d", i)
		}
		seen[owner] = true
		calls = append(calls, sweepCall{i, Tx{Type: "TriggerSmartContract", Owner: owner, Contract: historicalUSDT,
			Data: hex.EncodeToString(call.Data), TxID: tf.TxID, FeeLimit: full.RawData.FeeLimit}})
	}
	if len(calls) != 62 || calls[0].index != 217 || calls[len(calls)-1].index != 416 {
		return nil, fmt.Errorf("incomplete 62-sender sequence")
	}
	return calls, nil
}

func readSweeps(t *testing.T) (sweepHistory, map[string]string) {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "test/differential/testdata")
	var m struct {
		Source struct{ SweepHolderEvidence, SweepHolderSHA256, SweepEvidence, SweepSHA256 string }
	}
	raw, err := os.ReadFile(filepath.Join(dir, "contract_block.json"))
	if err != nil || json.Unmarshal(raw, &m) != nil || m.Source.SweepEvidence != "contract_block_sweeps.json.gz" || m.Source.SweepHolderEvidence != "contract_block_sweeps_holders.json" {
		t.Fatal("missing sweep history")
	}
	var ev sweepHistory
	readApprovalInput(t, filepath.Join(dir, m.Source.SweepEvidence), m.Source.SweepSHA256, &ev)
	var ledger struct {
		Token   string
		Holders []struct{ Hex, Parent string }
	}
	raw, err = os.ReadFile(filepath.Join(dir, m.Source.SweepHolderEvidence))
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != m.Source.SweepHolderSHA256 || json.Unmarshal(raw, &ledger) != nil || ledger.Token != tether58 || len(ledger.Holders) != 63 {
		t.Fatal("unbound sweep ledger")
	}
	parents := map[string]string{}
	for _, x := range ledger.Holders {
		raw, e := hex.DecodeString(x.Hex)
		if e != nil {
			t.Fatal(e)
		}
		a, e := address.FromBytes(raw)
		n, ok := new(big.Int).SetString(x.Parent, 10)
		if e != nil || a.Hex() != x.Hex || !ok || n.Sign() < 0 || n.BitLen() > 256 || n.String() != x.Parent || parents[x.Hex] != "" {
			t.Fatal("invalid parent balance")
		}
		parents[x.Hex] = fmt.Sprintf("%064x", n)
	}
	return ev, parents
}

// Only recorded empty, address-specific responses count. Reproduce an
// event with a known receipt from the same publisher and the same filter.
func sweepWords(calls []sweepCall, ev sweepHistory, parents map[string]string, h historyData) (map[string]string, error) {
	if len(ev.Guards) != len(calls)+1 || len(parents) != len(calls)+1 || parents[sweepRecipient] == "" || len(h.Blacklist) != 2 {
		return nil, fmt.Errorf("incomplete guard set")
	}
	words := map[string]string{sweepSlot(sweepRecipient): parents[sweepRecipient]}
	for n, g := range ev.Guards {
		u := "https://apilist.tronscanapi.com/api/stableCoin/blackList?tokenAddress=" + tether58 + "&blackAddress=" + g.Holder + "&sort=2&direction=1&start=0&limit=20"
		if g.Query != u || g.Response.Data == nil || g.Response.Total == nil || *g.Response.Total != len(g.Response.Data) {
			return nil, fmt.Errorf("unclosed guard at %d", n)
		}
		if n == 0 {
			if g.Holder != blacklistPositive || len(g.Response.Data) != 1 {
				return nil, fmt.Errorf("no blacklist control")
			}
			r := g.Response.Data[0]
			if r.BlackAddress != g.Holder || r.ContractAddress != tether58 || r.TransHash != h.ControlReceipt.ID || r.Time*1000 != h.ControlReceipt.BlockTimeStamp {
				return nil, fmt.Errorf("unbound guard control")
			}
			continue
		}
		a, e := address.FromBase58(g.Holder)
		if e != nil || a.Hex() != calls[n-1].tx.Owner || len(g.Response.Data) != 0 || parents[a.Hex()] == "" {
			return nil, fmt.Errorf("missing payer or guard at %d", n)
		}
		words[sweepSlot(a.Hex())] = parents[a.Hex()]
		words[blacklistSlot(a)] = word256(0)
	}
	if len(words) != 125 {
		return nil, fmt.Errorf("duplicate payer slot")
	}
	return words, nil
}

// Bind all known internal actions once. A native grant is not a quota
// observation if a subsequent action can revoke or replace it.
func stableSweepInterval(f *replay.ContractBlockFixture, start int, watch func(string) bool, more, actions map[string]indexedAction) error {
	// An unclassified action might change the network weight, or provide
	// hidden funding. Between first sweep and control the only non-USDT
	// trigger has twelve ordinary CALLs, none involving these addresses.
	roots := map[string]int{}
	for i := start; i <= sweepControl; i++ {
		roots[f.Block.Transactions[i].TxID] = i
	}
	ordinary := 0
	for _, set := range []map[string]indexedAction{more, actions} {
		for _, a := range set {
			if watch(a.From) || watch(a.To) {
				return fmt.Errorf("indexed action touches resource party")
			}
			if at, ok := roots[a.Root]; ok {
				if at != 443 || a.Note != "call" {
					return fmt.Errorf("unexplained weight change at %d", at)
				}
				ordinary++
			}
		}
	}
	if ordinary != 12 {
		return fmt.Errorf("incomplete nested-call interval")
	}

	return nil
}

type sweepCredits struct {
	energy, bandwidth map[string]bool
}

func (s sweepCredits) add(credit *core.DelegateResourceContract) error {
	if credit.Lock || hex.EncodeToString(credit.OwnerAddress) != sweepSource || len(credit.ReceiverAddress) != 21 {
		return fmt.Errorf("wrong grant identity or lock")
	}
	a := hex.EncodeToString(credit.ReceiverAddress)
	switch credit.Resource {
	case core.ResourceCode_ENERGY:
		if s.energy[a] || credit.Balance != sweepPrincipal {
			return fmt.Errorf("wrong or duplicate energy grant")
		}
		s.energy[a] = true
	case core.ResourceCode_BANDWIDTH:
		if s.bandwidth[a] || credit.Balance != 238_000_000 {
			return fmt.Errorf("wrong or duplicate bandwidth grant")
		}
		s.bandwidth[a] = true
	default:
		return fmt.Errorf("unknown resource")
	}
	return nil
}

// Each grant is a successful signed transaction in one earlier block.
// Scan the full seven successors for unmodeled direct touches, not only
// the subset with independent storage deltas. Check #538's whole lifetime.
func sweepGrants(x approvalInterval, calls []sweepCall, ev sweepHistory, actions map[string]indexedAction) (int64, error) {
	f := x.fixture
	if len(calls) != 62 || len(x.windows) != 7 || len(f.Block.Transactions) != 556 || len(x.windows[6].Infos) != 556 {
		return 0, fmt.Errorf("incomplete grant window")
	}
	b, err := ev.Block.Build()
	if err != nil || ev.Block.Check(b) != nil || len(b.Transactions) != 528 || ev.SchemaVersion != 1 ||
		ev.Block.BlockID != x.windows[0].Block.ParentHash || ev.Block.Number != f.Block.Number-7 || ev.Actions.ControlBlock != nil {
		return 0, fmt.Errorf("invalid signed grant block")
	}
	more, err := reconcileActions(ev.Block, ev.Actions)
	if err != nil || len(more) != 13 || len(actions) != 217 {
		return 0, fmt.Errorf("incomplete internal actions")
	}
	payers := map[string]int{}
	for _, c := range calls {
		payers[c.tx.Owner] = c.index
	}
	if len(payers) != 62 {
		return 0, fmt.Errorf("wrong payer set")
	}
	controlTx, err := f.Block.Transactions[sweepControl].BuildTx()
	if err != nil {
		return 0, err
	}
	owner, err := actuator.TransactionOwner(controlTx)
	if err != nil || !transferSignaturesMatch(controlTx, owner, false) {
		return 0, fmt.Errorf("invalid control identity")
	}
	control := hex.EncodeToString(owner)
	if _, hit := payers[control]; hit || len(ev.Births) != 2 || slices.Contains(f.Scope.ContractTxIDs, f.Block.Transactions[sweepControl].TxID) {
		return 0, fmt.Errorf("not a separate control")
	}
	for i, url := range []string{"http://13.228.119.63:8090/wallet", "http://18.139.193.235:8090/wallet"} {
		v := ev.Births[i]
		if v.Source != url || v.Address != control || v.Created != x.windows[4].Block.Timestamp {
			return 0, fmt.Errorf("wrong calibration birth")
		}
	}
	watch := func(a string) bool { _, ok := payers[a]; return ok || a == control }
	if err = stableSweepInterval(f, calls[0].index, watch, more, actions); err != nil {
		return 0, err
	}
	credits := sweepCredits{map[string]bool{}, map[string]bool{}}
	var activation, calibration bool
	var principal int64
	for _, window := range append([]historyWindow{{Block: ev.Block}}, x.windows...) {
		block := window.Block
		for i, tf := range block.Transactions {
			tx, e := tf.BuildTx()
			if e != nil || len(tx.GetRawData().GetContract()) != 1 {
				return 0, fmt.Errorf("foreign block operation")
			}
			op := tx.RawData.Contract[0]
			msg, e := op.Parameter.UnmarshalNew()
			if e != nil || string(msg.ProtoReflect().Descriptor().Name()) != op.Type.String() {
				return 0, fmt.Errorf("wrong op type")
			}
			target := block.Number == f.Block.Number
			if target && i >= calls[0].index && i <= sweepControl {
				switch m := msg.(type) {
				case *core.TransferContract, *core.TransferAssetContract, *core.DelegateResourceContract, *core.UnDelegateResourceContract:
				case *core.TriggerSmartContract:
					if i != 443 && hex.EncodeToString(m.ContractAddress) != historicalUSDT {
						return 0, fmt.Errorf("unexplained trigger at %d", i)
					}
				default:
					return 0, fmt.Errorf("unmodeled operation in density interval")
				}
			}
			rm := msg.ProtoReflect()
			for _, field := range []protoreflect.Name{"owner_address", "receiver_address", "to_address", "account_address"} {
				fd := rm.Descriptor().Fields().ByName(field)
				if fd == nil {
					continue
				}
				a := hex.EncodeToString(rm.Get(fd).Bytes())
				if !watch(a) {
					continue
				}
				if target && field == "owner_address" && ((a == control && i == sweepControl) || (a != control && payers[a] == i)) {
					continue
				}
				if len(tx.Signature) != 1 || len(tx.Signature[0]) != 65 || len(tf.Ret) != 1 || tf.Ret[0].ContractRet != "SUCCESS" {
					return 0, fmt.Errorf("unconfirmed funding")
				}
				if a == control {
					switch m := msg.(type) {
					case *core.TransferContract:
						if i >= len(window.Infos) {
							return 0, fmt.Errorf("unconfirmed activation")
						}
						r := window.Infos[i]
						if block.BlockID != f.Block.ParentHash || i != 330 || field != "to_address" || activation || m.Amount <= 0 || r.Fee-r.Receipt.NetFee != 1_000_000 {
							return 0, fmt.Errorf("control was not newly activated")
						}
						activation = true
					case *core.DelegateResourceContract:
						if !activation || calibration || !target || i != 418 || field != "receiver_address" || m.Resource != core.ResourceCode_ENERGY || m.Balance != 6_752_000_000 || op.PermissionId != 3 {
							return 0, fmt.Errorf("control grant changed")
						}
						calibration, principal = true, m.Balance
					default:
						return 0, fmt.Errorf("another control action")
					}
					continue
				}
				grant, ok := msg.(*core.DelegateResourceContract)
				if !ok || field != "receiver_address" || block.Number != ev.Block.Number || !transferSignaturesMatch(tx, grant.OwnerAddress, false) {
					return 0, fmt.Errorf("unexpected payer touch at %d/%d", block.Number, i)
				}
				if err := credits.add(grant); err != nil {
					return 0, err
				}
			}
		}
	}
	ref := x.windows[6].Infos[sweepControl].Receipt
	if !calibration || len(credits.energy) != 62 || len(credits.bandwidth) != 8 || ref.Result != "SUCCESS" || ref.Total != ref.Stake || ref.Origin != 0 || ref.Fee != 0 || ref.Stake != 64285 {
		return 0, fmt.Errorf("incomplete grants or non-stake control")
	}
	return sweepCapacity(principal, ref.Stake, sweepPrincipal)
}

func verifiedSweepBatch(t *testing.T) sweepBatch {
	t.Helper()
	x := verifiedApprovalInterval(t)
	f := x.fixture
	_, h := readContractHistory(t)
	ev, parents := readSweeps(t)
	calls, err := signedSweeps(f)
	if err != nil {
		t.Fatal(err)
	}
	words, err := sweepWords(calls, ev, parents, h)
	if err != nil {
		t.Fatal(err)
	}
	capacity, err := sweepGrants(x, calls, ev, verifyApprovalActions(t, x))
	if err != nil || capacity != 72_133 {
		t.Fatalf("gross stake capacity=%d: %v", capacity, err)
	}
	t.Logf("62 distinct payers, 62 signed grants of 7593 TRX, eight separate bandwidth grants; control #538: >9.5 Energy/TRX, gross floor=%d; recovered usage unknown", capacity)
	return sweepBatch{f, calls, words, capacity}
}

func TestMainnetContractBlockSweepWitness(t *testing.T) { verifiedSweepBatch(t) }
