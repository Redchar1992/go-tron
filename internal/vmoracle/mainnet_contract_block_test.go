package vmoracle

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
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
	if _, err := client.Ping(); err != nil {
		t.Fatal(err)
	}
	javaResult, err := client.Execute(world, tx)
	if err != nil {
		t.Fatalf("java contract execution: %v", err)
	}
	if differences := Diff(goResult, javaResult); len(differences) != 0 {
		t.Fatalf("mainnet contract diverged between Go and java-tron: %+v\ngo=%+v\njava=%+v",
			differences, goResult, javaResult)
	}
	base, err := receipt.BaseEnergy()
	if err != nil || !f.Scope.CompareBaseEnergy {
		t.Fatalf("missing on-chain base energy comparison: %v", err)
	}
	if javaResult.EnergyUsed != base || goResult.EnergyUsed != base {
		t.Fatalf("base energy: java=%d Go=%d chain(total - penalty)=%d", javaResult.EnergyUsed, goResult.EnergyUsed, base)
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

func contractBlockOracleInput(f *replay.ContractBlockFixture) (World, Tx, replay.Receipt, error) {
	if f.PreState == nil {
		return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("contract fixture has no prestate")
	}
	if len(f.Scope.ContractTxIDs) != 1 {
		return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("want exactly one scoped contract tx, got %d", len(f.Scope.ContractTxIDs))
	}
	target := strings.TrimPrefix(strings.TrimPrefix(f.Scope.ContractTxIDs[0], "0x"), "0X")
	var fixtureTx replay.TxFixture
	found := false
	for _, candidate := range f.Block.Transactions {
		if strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(candidate.TxID, "0x"), "0X"), target) {
			fixtureTx, found = candidate, true
			break
		}
	}
	if !found {
		return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("scoped tx %s is not in block", target)
	}
	full, err := fixtureTx.BuildTx()
	if err != nil {
		return World{}, Tx{}, replay.Receipt{}, err
	}
	var trigger *core.TriggerSmartContract
	for _, contract := range full.GetRawData().GetContract() {
		if contract.GetType() != core.Transaction_Contract_TriggerSmartContract {
			continue
		}
		trigger = new(core.TriggerSmartContract)
		if err := proto.Unmarshal(contract.GetParameter().GetValue(), trigger); err != nil {
			return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("decode trigger: %w", err)
		}
		break
	}
	if trigger == nil {
		return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("scoped tx %s is not TriggerSmartContract", target)
	}
	accounts := make(map[string]Account, len(f.PreState.Accounts))
	for address, account := range f.PreState.Accounts {
		storage := make(map[string]string, len(account.Storage))
		for slot, value := range account.Storage {
			storage[slot] = value
		}
		accounts[address] = Account{Balance: account.Balance, Code: account.Code, Storage: storage}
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
	if f.ChainState != nil {
		world.DynamicProps.TotalEnergyWeight = f.ChainState.DynamicProps.TotalEnergyWeight
		world.DynamicProps.TotalEnergyCurrentLimit = f.ChainState.DynamicProps.TotalEnergyCurrentLimit
		world.DynamicProps.EnergyFee = f.ChainState.DynamicProps.EnergyFee
		world.DynamicProps.AllowNewReward = f.ChainState.DynamicProps.AllowNewReward != 0
		for address, resource := range f.ChainState.Accounts {
			account := world.Accounts[address]
			account.EnergyStake = resource.FrozenBalanceForEnergy + resource.FrozenV2Energy
			world.Accounts[address] = account
		}
	}
	feeLimit := full.GetRawData().GetFeeLimit()
	tx := Tx{
		Type:     "TriggerSmartContract",
		Owner:    hex.EncodeToString(trigger.GetOwnerAddress()),
		Contract: hex.EncodeToString(trigger.GetContractAddress()),
		Data:     hex.EncodeToString(trigger.GetData()),
		FeeLimit: feeLimit,
		TxID:     target,
	}
	receipt, ok := receiptForContractID(f.Receipts, target)
	if !ok {
		return World{}, Tx{}, replay.Receipt{}, fmt.Errorf("no receipt for scoped tx %s", target)
	}
	return world, tx, receipt, nil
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
