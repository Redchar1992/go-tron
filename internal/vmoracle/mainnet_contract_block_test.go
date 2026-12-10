package vmoracle

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// TestJavaOracleMainnetContractBlock is the independent state-delta check for the first
// real-mainnet contract fixture. It is gated because starting the pinned java-tron oracle
// requires the local JDK/Gradle toolchain. The ordinary differential test remains fully offline;
// this test proves that its pinned storage map is not merely a second copy of Go's output.
func TestJavaOracleMainnetContractBlock(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("set JTRON_ORACLE_INTEGRATION=1 to compare the mainnet contract against java-tron")
	}
	f, err := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test", "differential", "testdata", "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	world, tx, receipt, err := contractBlockOracleInput(f)
	if err != nil {
		t.Fatal(err)
	}
	goResult, err := Execute(world, tx)
	if err != nil {
		t.Fatalf("go contract execution: %v", err)
	}
	client, err := NewOracleClientFromEnv()
	if err != nil {
		t.Fatalf("start java oracle: %v", err)
	}
	defer func() { _ = client.Close() }()
	requireMainnetReference(t, client)
	javaResult, err := client.Execute(world, tx)
	if err != nil {
		t.Fatalf("java contract execution: %v", err)
	}
	if differences := Diff(goResult, javaResult); len(differences) != 0 {
		t.Fatalf("mainnet contract diverged between Go and java-tron: %+v\ngo=%+v\njava=%+v",
			differences, goResult, javaResult)
	}
	base, err := receipt.BaseEnergy()
	if err != nil || !(f.Scope.CompareBaseEnergy || f.Scope.CompareVMEnergy || f.Scope.CompareEnergy) {
		t.Fatalf("missing on-chain base energy comparison: %v", err)
	}
	if javaResult.EnergyUsed-javaResult.EnergyPenaltyTotal != base || goResult.EnergyUsed-goResult.EnergyPenaltyTotal != base {
		t.Fatalf("base energy: java=%d Go=%d chain(total - penalty)=%d", javaResult.EnergyUsed-javaResult.EnergyPenaltyTotal, goResult.EnergyUsed-goResult.EnergyPenaltyTotal, base)
	}
	if (f.Scope.CompareVMEnergy || f.Scope.CompareEnergy) && (javaResult.EnergyUsed != receipt.EnergyUsageTotal || javaResult.EnergyPenaltyTotal != *receipt.EnergyPenaltyTotal) {
		t.Fatalf("raw checkpoint VM energy: computed total=%d penalty=%d; chain=%d/%d", javaResult.EnergyUsed, javaResult.EnergyPenaltyTotal, receipt.EnergyUsageTotal, *receipt.EnergyPenaltyTotal)
	}
	if goResult.StorageWrites == nil || len(goResult.StorageWrites) == 0 {
		t.Fatal("mainnet contract oracle produced no storage delta")
	}
	if !equalOracleStorage(goResult.StorageWrites, receipt.StorageWrites) {
		t.Fatalf("storage delta does not match pinned fixture oracle: got=%v want=%v",
			goResult.StorageWrites, receipt.StorageWrites)
	}
	t.Logf("java-tron and Go agree on captured execution; on-chain base energy=%d, storage slots=%d (full energy bill not asserted)", base, storageSlotCount(goResult.StorageWrites))
}

const mainnetOracleRevision = "a79693e4508c05650cc474f23e7f97451d2861ec"
const historicalV37Revision = "d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071"

// Do not sign off against a constant version label or a locally patched VM.
func requireMainnetReference(t testing.TB, client *OracleClient) {
	t.Helper()
	requireReferenceRevision(t, client, mainnetOracleRevision)
}
func requireReferenceRevision(t testing.TB, client *OracleClient, revision string) {
	t.Helper()
	pong, err := client.Ping()
	if err != nil {
		t.Fatal(err)
	}
	if got := pong["javaTronRevision"]; got != revision {
		t.Fatalf("mainnet oracle revision %q; require clean %s", got, revision)
	}
}

func contractBlockOracleInput(f *replay.ContractBlockFixture) (World, Tx, replay.Receipt, error) {
	if len(f.Scope.ContractTxIDs) == 0 {
		return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("no scoped transaction")
	}
	return contractBlockOracleInputFor(f, f.Scope.ContractTxIDs[0])
}

func contractBlockOracleInputFor(f *replay.ContractBlockFixture, target string) (World, Tx, replay.Receipt, error) {
	world, tx, err := signedContractBlockWorld(f, target)
	if err != nil {
		return World{}, Tx{}, replay.Receipt{}, err
	}
	receipts, _, err := f.ResolvedReceipts()
	if err != nil {
		return World{}, Tx{}, replay.Receipt{}, err
	}
	receipt, ok := receiptForContractID(receipts, tx.TxID)
	if !ok {
		return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("no receipt for scoped tx %s", target)
	}
	return world, tx, receipt, nil
}

// Construct execution inputs without looking up the transaction's expected receipt.
func signedContractBlockWorld(f *replay.ContractBlockFixture, target string) (World, Tx, error) {
	if f.PreState == nil {
		return World{}, Tx{}, fmt.Errorf("contract fixture has no prestate")
	}
	target = strings.TrimPrefix(strings.TrimPrefix(target, "0x"), "0X")
	var fixtureTx replay.TxFixture
	found := false
	for _, candidate := range f.Block.Transactions {
		if strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(candidate.TxID, "0x"), "0X"), target) {
			fixtureTx, found = candidate, true
			break
		}
	}
	if !found {
		return World{}, Tx{}, fmt.Errorf("scoped tx %s is not in block", target)
	}
	full, err := fixtureTx.BuildTx()
	if err != nil {
		return World{}, Tx{}, err
	}
	var trigger *core.TriggerSmartContract
	for _, contract := range full.GetRawData().GetContract() {
		if contract.GetType() != core.Transaction_Contract_TriggerSmartContract {
			continue
		}
		trigger = new(core.TriggerSmartContract)
		if err := proto.Unmarshal(contract.GetParameter().GetValue(), trigger); err != nil {
			return World{}, Tx{}, fmt.Errorf("decode trigger: %w", err)
		}
		break
	}
	if trigger == nil {
		return World{}, Tx{}, fmt.Errorf("scoped tx %s is not TriggerSmartContract", target)
	}
	accounts := make(map[string]Account, len(f.PreState.Accounts))
	for address, account := range f.PreState.Accounts {
		storage := make(map[string]string, len(account.Storage))
		for slot, value := range account.Storage {
			storage[slot] = value
		}
		accounts[address] = Account{Balance: account.Balance, Code: account.Code, Storage: storage, Contract: account.Contract}
	}
	// A modeled zero-stake sponsor supplies a lower bound, not a historical payer bill.
	for _, a := range f.PreState.Accounts {
		if a.Contract != nil {
			if _, present := accounts[a.Contract.OriginAddress]; !present {
				accounts[a.Contract.OriginAddress] = Account{}
			}
		}
	}
	world := World{
		Version:      f.Block.Version,
		DynamicProps: DynamicProps{EnergyFee: 100},
		Block: Block{
			Number: f.Block.Number, Timestamp: f.Block.Timestamp,
			Witness: f.Block.WitnessAddress,
		},
		Accounts: accounts,
	}
	if checkpoint := f.DynamicEnergy; checkpoint != nil {
		if err := checkpoint.Validate(); err != nil {
			return World{}, Tx{}, err
		}
		if f.ParentHeader == nil || checkpoint.Number != f.ParentHeader.Number || !strings.EqualFold(strings.TrimPrefix(checkpoint.BlockID, "0x"), f.ParentHeader.BlockID) {
			return World{}, Tx{}, fmt.Errorf("dynamic energy checkpoint is not at the captured parent")
		}
		if _, ok := checkpoint.Contracts[hex.EncodeToString(trigger.GetContractAddress())]; !ok {
			return World{}, Tx{}, fmt.Errorf("dynamic energy checkpoint missing the triggered contract")
		}
		world.DynamicEnergy = checkpoint.Params
		world.ContractEnergy = checkpoint.Contracts
	}
	if s := f.ChainState; s != nil {
		if f.Network != "mainnet" || f.ParentHeader == nil || s.Number != f.ParentHeader.Number || !strings.EqualFold(strings.TrimPrefix(s.BlockID, "0x"), f.ParentHeader.BlockID) || s.BlockID == "" {
			return World{}, Tx{}, fmt.Errorf("resource snapshot is not at the captured mainnet parent")
		}
		parent, err := f.ParentHeader.CapturedHeader()
		if err != nil {
			return World{}, Tx{}, err
		}
		parentID, err := block.IDFromHeaderRaw(parent.RawData)
		if err != nil || hex.EncodeToString(parentID) != f.ParentHeader.BlockID || f.ParentHeader.BlockID != f.Block.ParentHash || f.ParentHeader.Number+1 != f.Block.Number || f.ParentHeader.Timestamp < 0 {
			return World{}, Tx{}, fmt.Errorf("resource clock not bound to the signed parent header")
		}
		world.Block.ResourceParentTimestamp = &f.ParentHeader.Timestamp
		world.DynamicProps = DynamicProps{TotalEnergyWeight: s.DynamicProps.TotalEnergyWeight, TotalEnergyCurrentLimit: s.DynamicProps.TotalEnergyCurrentLimit, EnergyFee: s.DynamicProps.EnergyFee,
			SupportUnfreezeDelay: s.DynamicProps.UnfreezeDelayDays > 0, AllowNewReward: s.DynamicProps.AllowNewReward == 1}
		for address, res := range s.Accounts {
			account := world.Accounts[address]
			if pre, exists := f.PreState.Accounts[address]; exists && pre.Balance != res.Balance {
				return World{}, Tx{}, fmt.Errorf("conflicting snapshot balances for %s", address)
			}
			account.Balance, account.EnergyStake, account.FrozenV2Energy = res.Balance, res.FrozenBalanceForEnergy, res.FrozenV2Energy
			account.AcquiredDelegatedEnergy, account.AcquiredDelegatedV2Energy = res.AcquiredDelegatedEnergy, res.AcquiredDelegatedV2Energy
			account.EnergyUsage, account.LatestConsumeSlot = res.EnergyUsage, res.LatestConsumeTimeForEnergy
			account.EnergyWindowSize, account.EnergyWindowOptimized = res.EnergyWindowSize, res.EnergyWindowOptimized
			if _, err := account.frozenEnergySun(); err != nil || account.EnergyUsage < 0 || account.LatestConsumeSlot < 0 || account.LatestConsumeSlot > resource.HeadSlot(f.ParentHeader.Timestamp, 0) || account.EnergyWindowSize < 0 {
				return World{}, Tx{}, fmt.Errorf("invalid resource state for %s", address)
			}
			world.Accounts[address] = account
		}
	}
	feeLimit := full.GetRawData().GetFeeLimit()
	tx := Tx{
		Type:      "TriggerSmartContract",
		Owner:     hex.EncodeToString(trigger.GetOwnerAddress()),
		Contract:  hex.EncodeToString(trigger.GetContractAddress()),
		CallValue: trigger.GetCallValue(),
		Data:      hex.EncodeToString(trigger.GetData()),
		FeeLimit:  feeLimit,
		TxID:      target,
	}
	return world, tx, nil
}

// A subsequent archive fixture must not silently take the old base-only oracle path.
func TestContractBlockOracleConsumesDynamicCheckpoint(t *testing.T) {
	f, err := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test", "differential", "testdata", "contract_block.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, tx, _, err := contractBlockOracleInput(f)
	if err != nil {
		t.Fatal(err)
	}
	f.DynamicEnergy = &replay.DynamicEnergyCheckpoint{Number: f.ParentHeader.Number, BlockID: f.ParentHeader.BlockID,
		Params: &resource.DynamicEnergyParams{CurrentCycle: 17}, Contracts: map[string]resource.ContractEnergyState{tx.Contract: {EnergyFactor: 10000, UpdateCycle: 17}}}
	w, tx, _, err := contractBlockOracleInput(f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Execute(w, tx)
	if err != nil || got.EnergyPenaltyTotal != 14650 || got.EnergyUsed != 29300 {
		t.Fatalf("checkpoint not used: result=%+v err=%v", got, err)
	}
	f.DynamicEnergy.Number--
	if _, _, _, err := contractBlockOracleInput(f); err == nil {
		t.Fatal("accepted checkpoint from a different height")
	}
}

func receiptForContractID(receipts map[string]replay.Receipt, target string) (replay.Receipt, bool) {
	for id, receipt := range receipts {
		id = strings.TrimPrefix(strings.TrimPrefix(id, "0x"), "0X")
		if strings.EqualFold(id, target) {
			return receipt, true
		}
	}
	return replay.Receipt{}, false
}

func equalOracleStorage(got, want map[string]map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for address, slots := range got {
		other, ok := want[address]
		if !ok || len(slots) != len(other) {
			return false
		}
		for slot, value := range slots {
			if !strings.EqualFold(value, other[slot]) {
				return false
			}
		}
	}
	return true
}

func storageSlotCount(storage map[string]map[string]string) int {
	count := 0
	for _, slots := range storage {
		count += len(slots)
	}
	return count
}
