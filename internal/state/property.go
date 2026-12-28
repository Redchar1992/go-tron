package state

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/db"
)

// javaSerializedLongHeader is the immutable 74-byte Java ObjectOutputStream
// descriptor for java.lang.Long (followed by the 8-byte big-endian int64).
// TRON Mainnet genesis (2018) persisted MAINTENANCE_TIME_INTERVAL in this
// legacy format; java-tron's ByteArray.toLong reads the trailing 8 bytes via
// new BigInteger(1, b).longValue().
var javaSerializedLongHeader = mustDecodeHex("aced00057372000e6a6176612e6c616e672e4c6f6e673b8be490cc8f23df0200014a000576616c7565787200106a6176612e6c616e672e4e756d62657286ac951d0b94e08b0200007870")

func mustDecodeHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// PropertyStore is go-tron's analog of java-tron's DynamicPropertiesStore: a flat namespace
// of named scalar chain properties. Each value is an int64 serialized big-endian over 8
// bytes, matching java-tron's ByteArray.fromLong / ByteArray.toLong, so a go-tron property
// value is byte-identical to the one java-tron stores under the same key.
//
// It surfaces the network-global resource parameters the staked-energy derivation reads
// (internal/actuator/energy.go): TOTAL_ENERGY_WEIGHT, TOTAL_ENERGY_CURRENT_LIMIT, and the
// UNFREEZE_DELAY_DAYS / ALLOW_NEW_REWARD gate flags. GetInt64/PutInt64 accept any string
// key, so further properties are added without a schema change — exactly as
// DynamicPropertiesStore grows one key at a time.
type PropertyStore struct{ db *db.Database }

// Property keys — kept byte-identical to java-tron DynamicPropertiesStore's string keys
// (DynamicResourceProperties.* / DynamicProperties.*) so a go-tron property DB is legible
// against a java-tron one.
var (
	propTotalEnergyWeight           = []byte("TOTAL_ENERGY_WEIGHT")
	propTotalEnergyLimit            = []byte("TOTAL_ENERGY_LIMIT")
	propTotalEnergyCurrentLimit     = []byte("TOTAL_ENERGY_CURRENT_LIMIT")
	propTotalNetLimit               = []byte("TOTAL_NET_LIMIT")
	propTotalNetWeight              = []byte("TOTAL_NET_WEIGHT")
	propFreeNetLimit                = []byte("FREE_NET_LIMIT")
	propTransactionFee              = []byte("TRANSACTION_FEE")
	propCreateAccountFee            = []byte("CREATE_ACCOUNT_FEE")
	propUpdateAccountPermissionFee  = []byte("UPDATE_ACCOUNT_PERMISSION_FEE")
	propMultiSignFee                = []byte("MULTI_SIGN_FEE")
	propMemoFee                     = []byte("MEMO_FEE")
	propTotalSignNum                = []byte("TOTAL_SIGN_NUM")
	propUnfreezeDelayDays           = []byte("UNFREEZE_DELAY_DAYS")
	propAllowNewReward              = []byte("ALLOW_NEW_REWARD")
	propAllowDelegateResource       = []byte("ALLOW_DELEGATE_RESOURCE")
	propMinFrozenTime               = []byte("MIN_FROZEN_TIME")
	propMaxFrozenTime               = []byte("MAX_FROZEN_TIME")
	propLatestBlockHeaderTimestamp  = []byte("LATEST_BLOCK_HEADER_TIMESTAMP")
	propAllowMultiSign              = []byte("ALLOW_MULTI_SIGN")
	propAllowTvmConstantinople      = []byte("ALLOW_TVM_CONSTANTINOPLE")
	propAllowTvmSolidity059         = []byte("ALLOW_TVM_SOLIDITY_059")
	propAllowDelegateOptimization   = []byte("ALLOW_DELEGATE_OPTIMIZATION")
	propEnergyFee                   = []byte("ENERGY_FEE")
	propMaintenanceTimeInterval     = []byte("MAINTENANCE_TIME_INTERVAL")
	propNextMaintenanceTime         = []byte("NEXT_MAINTENANCE_TIME")
	propCurrentCycleNumber          = []byte("CURRENT_CYCLE_NUMBER")
	propChangeDelegation            = []byte("CHANGE_DELEGATION")
	propNewRewardAlgoEffectiveCycle = []byte("NEW_REWARD_ALGORITHM_EFFECTIVE_CYCLE")
	propWitnessPayPerBlock          = []byte("WITNESS_PAY_PER_BLOCK")
	propWitnessAllowanceFrozenTime  = []byte("WITNESS_ALLOWANCE_FROZEN_TIME")
	propLatestProposalNum           = []byte("LATEST_PROPOSAL_NUM")
	propProposalExpireTime          = []byte("PROPOSAL_EXPIRE_TIME")
	propLatestExchangeNum           = []byte("LATEST_EXCHANGE_NUM")
	propExchangeCreateFee           = []byte("EXCHANGE_CREATE_FEE")
	propExchangeBalanceLimit        = []byte("EXCHANGE_BALANCE_LIMIT")
	propAllowMarketTransaction      = []byte("ALLOW_MARKET_TRANSACTION")
	propMarketSellFee               = []byte("MARKET_SELL_FEE")
	propMarketCancelFee             = []byte("MARKET_CANCEL_FEE")
	propMarketQuantityLimit         = []byte("MARKET_QUANTITY_LIMIT")
	propAllowBlackHoleOptimization  = []byte("ALLOW_BLACKHOLE_OPTIMIZATION")
	propBurnTrxAmount               = []byte("BURN_TRX_AMOUNT")
)

// DefaultMarketQuantityLimit is java-tron's default max order quantity for MarketSellAssetContract (10^15).
const DefaultMarketQuantityLimit int64 = 1_000_000_000_000_000

// DefaultExchangeCreateFee is java-tron's default ExchangeCreateContract fee (1024 TRX in sun).
const DefaultExchangeCreateFee int64 = 1_024_000_000

// DefaultExchangeBalanceLimit is java-tron's default max token balance per Bancor exchange pool (10^15).
const DefaultExchangeBalanceLimit int64 = 1_000_000_000_000_000

// DefaultProposalExpireTime is java-tron's default proposal lifetime (3 days in ms).
const DefaultProposalExpireTime int64 = 259_200_000

// DefaultWitnessPayPerBlock is java-tron's genesis WITNESS_PAY_PER_BLOCK: 32 TRX (sun) minted
// to the block-producing SR each block, split brokerage/voters by the new reward algorithm.
const DefaultWitnessPayPerBlock int64 = 32_000_000

// NewRewardAlgoDisabled is the NEW_REWARD_ALGORITHM_EFFECTIVE_CYCLE sentinel for "never" —
// java-tron seeds Long.MAX_VALUE from-genesis, so useNewRewardAlgorithm() is false until a
// proposal activates it. math.MaxInt64 is byte-identical to Java's Long.MAX_VALUE.
const NewRewardAlgoDisabled int64 = math.MaxInt64

// DefaultMaintenanceInterval is java-tron's MAINTENANCE_TIME_INTERVAL default: 6 hours (ms) —
// the DPoS maintenance/vote-tally cadence.
const DefaultMaintenanceInterval int64 = 21_600_000

// DefaultTotalEnergyLimit is java-tron's genesis TOTAL_ENERGY_LIMIT — the value the
// DynamicPropertiesStore constructor persists on a fresh DB, before any on-chain proposal
// raises it (mainnet later moved it to 90e9 via proposal, which go-tron does not process
// yet). TOTAL_ENERGY_CURRENT_LIMIT seeds to the same value.
const DefaultTotalEnergyLimit int64 = 50_000_000_000

// DefaultTotalNetLimit is java-tron's genesis TOTAL_NET_LIMIT in bandwidth points.
const DefaultTotalNetLimit int64 = 43_200_000_000

// DefaultFreeNetLimit is the per-account free bandwidth allowance at genesis.
const DefaultFreeNetLimit int64 = 5_000

// DefaultTransactionFee is the bandwidth burn rate in sun per uncovered byte.
const DefaultTransactionFee int64 = 10

// DefaultCreateAccountFee is the fixed bandwidth burn for an uncovered activation.
// It is distinct from CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT.
const DefaultCreateAccountFee int64 = 100_000

// DefaultUpdateAccountPermissionFee is java-tron's permission-layout update fee.
const DefaultUpdateAccountPermissionFee int64 = 100_000_000

// DefaultMultiSignFee is charged once when a transaction carries more than one
// signature (not once per additional signature), matching Manager.consumeMultiSignFee.
const DefaultMultiSignFee int64 = 1_000_000

// DefaultMemoFee is the unconfigured local/genesis value, not a historical fee rate.
const DefaultMemoFee int64 = 0

// DefaultTotalSignNum bounds the number of permission keys and signatures accepted by
// a transaction at genesis. java-tron seeds this dynamic property to five.
const DefaultTotalSignNum int64 = 5

// PutInt64 stores v under key as an 8-byte big-endian value (java-tron ByteArray.fromLong).
func (s *PropertyStore) PutInt64(key []byte, v int64) error {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(v))
	return s.db.Put(nsKey(propertyPrefix, key), b[:])
}

// GetInt64 returns (value, true) for a set property, or (0, false) when it is absent —
// mirroring the way DynamicPropertiesStore falls back to a genesis default for a key its
// constructor has not written.
func (s *PropertyStore) GetInt64(key []byte) (int64, bool, error) {
	b, err := s.db.Get(nsKey(propertyPrefix, key))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if len(b) == 4 {
		switch string(key) {
		case "WITNESS_ALLOWANCE_FROZEN_TIME", "VERSION_NUMBER",
			"MAX_FROZEN_TIME", "MIN_FROZEN_TIME",
			"MAX_FROZEN_SUPPLY_NUMBER", "MAX_FROZEN_SUPPLY_TIME", "MIN_FROZEN_SUPPLY_TIME",
			"BLOCK_FILLED_SLOTS_NUMBER", "MAX_FROZEN_NUMBER", "MAX_VOTE_NUMBER", "SINGLE_REPEAT":
			return int64(int32(binary.BigEndian.Uint32(b))), true, nil
		}
	}
	if len(b) == len(javaSerializedLongHeader)+8 && bytes.Equal(b[:len(javaSerializedLongHeader)], javaSerializedLongHeader) {
		return int64(binary.BigEndian.Uint64(b[len(javaSerializedLongHeader):])), true, nil
	}
	if len(b) != 8 {
		return 0, false, fmt.Errorf("property %q: want 8 bytes, got %d", key, len(b))
	}
	return int64(binary.BigEndian.Uint64(b)), true, nil
}

// RequireInt64 reads historical state without using a genesis default.
func (s *PropertyStore) RequireInt64(name string) (int64, error) {
	n, ok, err := s.GetInt64([]byte(name))
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("checkpoint: missing %s", name)
	}
	return n, nil
}

// getOr returns the property's stored value, or def when it is unset.
func (s *PropertyStore) getOr(key []byte, def int64) (int64, error) {
	v, ok, err := s.GetInt64(key)
	if err != nil {
		return 0, err
	}
	if !ok {
		return def, nil
	}
	return v, nil
}

// TotalEnergyWeight returns TOTAL_ENERGY_WEIGHT: the whole-TRX weight of all energy stake on
// the network (getTotalEnergyWeight). Genesis default 0.
func (s *PropertyStore) TotalEnergyWeight() (int64, error) {
	return s.getOr(propTotalEnergyWeight, 0)
}

// TotalEnergyCurrentLimit returns TOTAL_ENERGY_CURRENT_LIMIT (getTotalEnergyCurrentLimit).
// Genesis default = TOTAL_ENERGY_LIMIT.
func (s *PropertyStore) TotalEnergyCurrentLimit() (int64, error) {
	return s.getOr(propTotalEnergyCurrentLimit, DefaultTotalEnergyLimit)
}

// EnergyFee returns ENERGY_FEE: the dynamic sun-per-energy price (getEnergyFee). Raw stored
// value (0 when unset → the 100-sun floor via resource.EnergyPrice); mainnet history is
// 100→140→280→420. Seeded per replay height (M3.5e §4.1) so a real block's burn matches.
func (s *PropertyStore) EnergyFee() (int64, error) {
	return s.getOr(propEnergyFee, 0)
}

// SupportUnfreezeDelay reports getUnfreezeDelayDays() > 0 — i.e. Stake2.0 is active and the
// V2 global-energy-limit formula applies. Genesis default false.
func (s *PropertyStore) SupportUnfreezeDelay() (bool, error) {
	d, err := s.getOr(propUnfreezeDelayDays, 0)
	return d > 0, err
}

// UnfreezeDelayDays returns UNFREEZE_DELAY_DAYS: the Stake2.0 unfreeze maturation delay in
// days (getUnfreezeDelayDays). Genesis default 0.
func (s *PropertyStore) UnfreezeDelayDays() (int64, error) {
	return s.getOr(propUnfreezeDelayDays, 0)
}

// AllowNewReward reports getAllowNewReward() == 1, which gates the V1 totalEnergyWeight<=0
// -> 0 branch in calculateGlobalEnergyLimit. Genesis default false.
func (s *PropertyStore) AllowNewReward() (bool, error) {
	v, err := s.getOr(propAllowNewReward, 0)
	return v == 1, err
}

// TotalNetWeight returns TOTAL_NET_WEIGHT: the whole-TRX weight of all bandwidth stake on
// the network (getTotalNetWeight). Genesis default 0.
func (s *PropertyStore) TotalNetWeight() (int64, error) {
	return s.getOr(propTotalNetWeight, 0)
}

// TotalNetLimit returns TOTAL_NET_LIMIT, the network-wide bandwidth allowance.
func (s *PropertyStore) TotalNetLimit() (int64, error) {
	return s.getOr(propTotalNetLimit, DefaultTotalNetLimit)
}

// FreeNetLimit returns FREE_NET_LIMIT, the per-account free bandwidth allowance.
func (s *PropertyStore) FreeNetLimit() (int64, error) {
	return s.getOr(propFreeNetLimit, DefaultFreeNetLimit)
}

// TransactionFee returns TRANSACTION_FEE, the sun burned per uncovered bandwidth byte.
func (s *PropertyStore) TransactionFee() (int64, error) {
	return s.getOr(propTransactionFee, DefaultTransactionFee)
}

// CreateAccountFee returns CREATE_ACCOUNT_FEE, the native account-creation charge.
func (s *PropertyStore) CreateAccountFee() (int64, error) {
	return s.getOr(propCreateAccountFee, DefaultCreateAccountFee)
}

// UpdateAccountPermissionFee returns UPDATE_ACCOUNT_PERMISSION_FEE.
func (s *PropertyStore) UpdateAccountPermissionFee() (int64, error) {
	return s.getOr(propUpdateAccountPermissionFee, DefaultUpdateAccountPermissionFee)
}

// MultiSignFee returns MULTI_SIGN_FEE, charged once for a transaction with multiple
// signatures.
func (s *PropertyStore) MultiSignFee() (int64, error) {
	return s.getOr(propMultiSignFee, DefaultMultiSignFee)
}

// MemoFee returns the per-transaction surcharge for non-empty raw_data.data.
// Strict checkpoint replay requires the native parent property; its absence
// (or absence from a portable read set) never means the zero genesis default.
func (s *PropertyStore) MemoFee(strict bool) (int64, error) {
	v, present, err := s.GetInt64(propMemoFee)
	if err != nil {
		return 0, err
	}
	if !present {
		if strict {
			return 0, fmt.Errorf("checkpoint: missing %s", propMemoFee)
		}
		return DefaultMemoFee, nil
	}
	if v < 0 {
		return 0, fmt.Errorf("negative %s: %d", propMemoFee, v)
	}
	return v, nil
}

// TotalSignNum returns TOTAL_SIGN_NUM, the protocol-wide key/signature bound.
func (s *PropertyStore) TotalSignNum() (int64, error) {
	return s.getOr(propTotalSignNum, DefaultTotalSignNum)
}

// SupportDR reports getAllowDelegateResource() == 1 — V1 resource delegation (proposal #15)
// is active. Genesis default false.
func (s *PropertyStore) SupportDR() (bool, error) {
	v, err := s.getOr(propAllowDelegateResource, 0)
	return v == 1, err
}

// SupportAllowDelegateOptimization reports getAllowDelegateOptimization() == 1: the
// optimized per-edge DelegatedResourceAccountIndex layout is active. Genesis default false.
func (s *PropertyStore) SupportAllowDelegateOptimization() (bool, error) {
	v, err := s.getOr(propAllowDelegateOptimization, 0)
	return v == 1, err
}

// AllowMultiSign reports getAllowMultiSign() == 1 (proposal #16). Genesis default false.
// Its consensus-relevant side effect here: while OFF, a delegated-ENERGY unfreeze's expiry
// check reads the BANDWIDTH expire time (DelegatedResourceCapsule.getExpireTimeForEnergy) —
// a preserved historical bug.
func (s *PropertyStore) AllowMultiSign() (bool, error) {
	v, err := s.getOr(propAllowMultiSign, 0)
	return v == 1, err
}

// AllowTvmConstantinople reports the ALLOW_TVM_CONSTANTINOPLE chain parameter (#30) as the
// ACTUATOR-side gate (contract-receiver checks in V1 delegation). Genesis default 0. Note
// this is the proposal-store view; the TVM's own opcode gating is derived from the block
// header version (tvm.VMConfigForVersion) — java-tron likewise reads the property here.
func (s *PropertyStore) AllowTvmConstantinople() (bool, error) {
	v, err := s.getOr(propAllowTvmConstantinople, 0)
	return v == 1, err
}

// AllowTvmSolidity059 reports ALLOW_TVM_SOLIDITY_059 (#32) as the actuator-side gate (the
// under-acquired clamp in delegated unfreeze). Genesis default 0.
func (s *PropertyStore) AllowTvmSolidity059() (bool, error) {
	v, err := s.getOr(propAllowTvmSolidity059, 0)
	return v == 1, err
}

// AllowMarketTransaction reports ALLOW_MARKET_TRANSACTION == 1 (proposal #44).
func (s *PropertyStore) AllowMarketTransaction() (bool, error) {
	v, err := s.getOr(propAllowMarketTransaction, 0)
	return v == 1, err
}

// MarketSellFee returns MARKET_SELL_FEE (proposal #45; default 0).
func (s *PropertyStore) MarketSellFee() (int64, error) {
	return s.getOr(propMarketSellFee, 0)
}

// MarketCancelFee returns MARKET_CANCEL_FEE (proposal #46; default 0).
func (s *PropertyStore) MarketCancelFee() (int64, error) {
	return s.getOr(propMarketCancelFee, 0)
}

// MarketQuantityLimit returns MARKET_QUANTITY_LIMIT (default 10^15).
func (s *PropertyStore) MarketQuantityLimit() (int64, error) {
	return s.getOr(propMarketQuantityLimit, DefaultMarketQuantityLimit)
}

// SupportBlackHoleOptimization reports ALLOW_BLACKHOLE_OPTIMIZATION == 1 (proposal #49).
func (s *PropertyStore) SupportBlackHoleOptimization() (bool, error) {
	v, err := s.getOr(propAllowBlackHoleOptimization, 0)
	return v == 1, err
}

// BurnTrx adds amount (sun) to BURN_TRX_AMOUNT when blackhole optimization is active.
func (s *PropertyStore) BurnTrx(amount int64) error {
	if amount == 0 {
		return nil
	}
	cur, err := s.getOr(propBurnTrxAmount, 0)
	if err != nil {
		return err
	}
	return s.PutInt64(propBurnTrxAmount, cur+amount)
}

// AppendPriceHistory appends ",<expirationTime>:<value>" to a string price-history
// property (ENERGY_PRICE_HISTORY, BANDWIDTH_PRICE_HISTORY, MEMO_FEE_HISTORY) matching
// java-tron ProposalService.
func (s *PropertyStore) AppendPriceHistory(key []byte, expirationTime, value int64) error {
	cur, err := s.db.Get(nsKey(propertyPrefix, key))
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return err
	}
	entry := fmt.Sprintf("%d:%d", expirationTime, value)
	var next string
	if len(cur) > 0 {
		next = string(cur) + "," + entry
	} else {
		next = "0:0," + entry
	}
	return s.db.Put(nsKey(propertyPrefix, key), []byte(next))
}

// EnableNewRewardAlgorithmEffectiveCycle mirrors java-tron DynamicPropertiesStore.saveNewRewardAlgorithmEffectiveCycle():
// if NEW_REWARD_ALGORITHM_EFFECTIVE_CYCLE is still disabled (MaxInt64), sets it to currentCycle + 1.
func (s *PropertyStore) EnableNewRewardAlgorithmEffectiveCycle() error {
	eff, err := s.getOr(propNewRewardAlgoEffectiveCycle, NewRewardAlgoDisabled)
	if err != nil {
		return err
	}
	if eff != NewRewardAlgoDisabled {
		return nil
	}
	cur, err := s.CurrentCycleNumber()
	if err != nil {
		return err
	}
	return s.SaveNewRewardAlgorithmEffectiveCycle(cur + 1)
}

// MinFrozenTime / MaxFrozenTime are the V1 freeze duration bounds in days
// (getMinFrozenTime/getMaxFrozenTime). Genesis default 3/3 — mainnet never changed them.
func (s *PropertyStore) MinFrozenTime() (int64, error) { return s.getOr(propMinFrozenTime, 3) }

// MaxFrozenTime — see MinFrozenTime.
func (s *PropertyStore) MaxFrozenTime() (int64, error) { return s.getOr(propMaxFrozenTime, 3) }

// LatestBlockHeaderTimestamp returns LATEST_BLOCK_HEADER_TIMESTAMP (ms): java-tron's
// getLatestBlockHeaderTimestamp. CONSENSUS-CRITICAL ordering note: java-tron saves it in
// updateDynamicProperties AFTER a block's transactions are processed, so during block-N
// execution actuators read block N-1's timestamp as "now" (freeze expire times, unfreeze
// eligibility, resource-usage slots). The Manager mirrors that ordering. Default 0 when a
// chain root was never installed (bare unit tests).
func (s *PropertyStore) LatestBlockHeaderTimestamp() (int64, error) {
	return s.getOr(propLatestBlockHeaderTimestamp, 0)
}

// SaveLatestBlockHeaderTimestamp persists the header-timestamp property (ms).
func (s *PropertyStore) SaveLatestBlockHeaderTimestamp(ms int64) error {
	return s.PutInt64(propLatestBlockHeaderTimestamp, ms)
}

// MaintenanceTimeInterval returns MAINTENANCE_TIME_INTERVAL (ms). Genesis default 6h.
func (s *PropertyStore) MaintenanceTimeInterval() (int64, error) {
	return s.getOr(propMaintenanceTimeInterval, DefaultMaintenanceInterval)
}

// NextMaintenanceTime returns NEXT_MAINTENANCE_TIME (ms): the block time at/after which the
// next maintenance (vote tally) runs.
func (s *PropertyStore) NextMaintenanceTime() (int64, error) {
	return s.getOr(propNextMaintenanceTime, 0)
}

// SaveNextMaintenanceTime persists NEXT_MAINTENANCE_TIME.
func (s *PropertyStore) SaveNextMaintenanceTime(ms int64) error {
	return s.PutInt64(propNextMaintenanceTime, ms)
}

// UpdateNextMaintenanceTime advances NEXT_MAINTENANCE_TIME past blockTime by whole intervals,
// matching java-tron DynamicPropertiesStore.updateNextMaintenanceTime.
func (s *PropertyStore) UpdateNextMaintenanceTime(blockTime int64) error {
	interval, err := s.MaintenanceTimeInterval()
	if err != nil {
		return err
	}
	cur, err := s.NextMaintenanceTime()
	if err != nil {
		return err
	}
	round := (blockTime - cur) / interval
	return s.SaveNextMaintenanceTime(cur + (round+1)*interval)
}

// CurrentCycleNumber returns CURRENT_CYCLE_NUMBER (getCurrentCycleNumber). Genesis default 0.
// The DPoS reward cycle advances by one each maintenance window while allowChangeDelegation.
func (s *PropertyStore) CurrentCycleNumber() (int64, error) {
	return s.getOr(propCurrentCycleNumber, 0)
}

// SaveCurrentCycleNumber persists CURRENT_CYCLE_NUMBER.
func (s *PropertyStore) SaveCurrentCycleNumber(n int64) error {
	return s.PutInt64(propCurrentCycleNumber, n)
}

// LatestProposalNum returns LATEST_PROPOSAL_NUM (default 0).
func (s *PropertyStore) LatestProposalNum() (int64, error) {
	return s.getOr(propLatestProposalNum, 0)
}

// SaveLatestProposalNum persists LATEST_PROPOSAL_NUM.
func (s *PropertyStore) SaveLatestProposalNum(n int64) error {
	return s.PutInt64(propLatestProposalNum, n)
}

// ProposalExpireTime returns PROPOSAL_EXPIRE_TIME in ms (default 3 days).
func (s *PropertyStore) ProposalExpireTime() (int64, error) {
	v, err := s.getOr(propProposalExpireTime, DefaultProposalExpireTime)
	if err != nil || v <= 0 {
		return DefaultProposalExpireTime, err
	}
	return v, nil
}

// LatestExchangeNum returns LATEST_EXCHANGE_NUM (default 0).
func (s *PropertyStore) LatestExchangeNum() (int64, error) {
	return s.getOr(propLatestExchangeNum, 0)
}

// SaveLatestExchangeNum persists LATEST_EXCHANGE_NUM.
func (s *PropertyStore) SaveLatestExchangeNum(n int64) error {
	return s.PutInt64(propLatestExchangeNum, n)
}

// ExchangeCreateFee returns EXCHANGE_CREATE_FEE in sun (default 1024 TRX).
func (s *PropertyStore) ExchangeCreateFee() (int64, error) {
	v, err := s.getOr(propExchangeCreateFee, DefaultExchangeCreateFee)
	if err != nil || v < 0 {
		return DefaultExchangeCreateFee, err
	}
	return v, nil
}

// ExchangeBalanceLimit returns EXCHANGE_BALANCE_LIMIT (default 10^15).
func (s *PropertyStore) ExchangeBalanceLimit() (int64, error) {
	v, err := s.getOr(propExchangeBalanceLimit, DefaultExchangeBalanceLimit)
	if err != nil || v <= 0 {
		return DefaultExchangeBalanceLimit, err
	}
	return v, nil
}

// SaveChangeDelegation persists CHANGE_DELEGATION (proposal #34 activation: 1 = on).
func (s *PropertyStore) SaveChangeDelegation(v int64) error {
	return s.PutInt64(propChangeDelegation, v)
}

// SaveNewRewardAlgorithmEffectiveCycle persists NEW_REWARD_ALGORITHM_EFFECTIVE_CYCLE — the cycle
// from which per-cycle Vi accumulation applies (java-tron sets it on proposal activation).
func (s *PropertyStore) SaveNewRewardAlgorithmEffectiveCycle(c int64) error {
	return s.PutInt64(propNewRewardAlgoEffectiveCycle, c)
}

// AllowChangeDelegation reports getChangeDelegation() == 1 (proposal #34). This is the master
// gate for the whole Vi-based reward subsystem: while OFF, block rewards are not minted per
// cycle, cycles do not advance, and WithdrawBalance pays only the pre-accrued allowance.
// Genesis default false.
func (s *PropertyStore) AllowChangeDelegation() (bool, error) {
	v, err := s.getOr(propChangeDelegation, 0)
	return v == 1, err
}

// NewRewardAlgorithmEffectiveCycle returns NEW_REWARD_ALGORITHM_EFFECTIVE_CYCLE
// (getNewRewardAlgorithmEffectiveCycle). Genesis default = NewRewardAlgoDisabled (Long.MAX).
func (s *PropertyStore) NewRewardAlgorithmEffectiveCycle() (int64, error) {
	return s.getOr(propNewRewardAlgoEffectiveCycle, NewRewardAlgoDisabled)
}

// UseNewRewardAlgorithm reports NEW_REWARD_ALGORITHM_EFFECTIVE_CYCLE != Long.MAX
// (useNewRewardAlgorithm) — whether the per-cycle Vi accumulation runs at maintenance.
func (s *PropertyStore) UseNewRewardAlgorithm() (bool, error) {
	c, err := s.NewRewardAlgorithmEffectiveCycle()
	return c != NewRewardAlgoDisabled, err
}

// WitnessPayPerBlock returns WITNESS_PAY_PER_BLOCK (getWitnessPayPerBlock). Genesis default
// 32e6 sun.
func (s *PropertyStore) WitnessPayPerBlock() (int64, error) {
	return s.getOr(propWitnessPayPerBlock, DefaultWitnessPayPerBlock)
}

// WitnessAllowanceFrozenTime returns WITNESS_ALLOWANCE_FROZEN_TIME in days
// (getWitnessAllowanceFrozenTime): the minimum interval between an account's reward withdrawals.
// Genesis default 1.
func (s *PropertyStore) WitnessAllowanceFrozenTime() (int64, error) {
	return s.getOr(propWitnessAllowanceFrozenTime, 1)
}

// addWeight implements DynamicPropertiesStore.addTotalNetWeight/addTotalEnergyWeight: add
// amount to the property, clamping at 0 only once allowNewReward is active. A zero amount
// is a no-op (java-tron early-returns without touching the store).
func (s *PropertyStore) addWeight(key []byte, amount int64) error {
	if amount == 0 {
		return nil
	}
	w, err := s.getOr(key, 0)
	if err != nil {
		return err
	}
	w += amount
	newReward, err := s.AllowNewReward()
	if err != nil {
		return err
	}
	if newReward && w < 0 {
		w = 0
	}
	return s.PutInt64(key, w)
}

// AddTotalNetWeight adds amount (whole TRX, may be negative) to TOTAL_NET_WEIGHT.
func (s *PropertyStore) AddTotalNetWeight(amount int64) error {
	return s.addWeight(propTotalNetWeight, amount)
}

// AddTotalEnergyWeight adds amount (whole TRX, may be negative) to TOTAL_ENERGY_WEIGHT.
func (s *PropertyStore) AddTotalEnergyWeight(amount int64) error {
	return s.addWeight(propTotalEnergyWeight, amount)
}

// SeedGenesisDefaults persists the fresh-chain resource-property defaults java-tron's
// DynamicPropertiesStore constructor writes at DB init (pre-proposal mainnet config):
// TOTAL_ENERGY_WEIGHT=0, TOTAL_ENERGY_LIMIT=TOTAL_ENERGY_CURRENT_LIMIT=DefaultTotalEnergyLimit,
// TOTAL_NET_WEIGHT=0, TOTAL_NET_LIMIT=DefaultTotalNetLimit, FREE_NET_LIMIT=DefaultFreeNetLimit,
// TRANSACTION_FEE=DefaultTransactionFee, CREATE_ACCOUNT_FEE=DefaultCreateAccountFee,
// UNFREEZE_DELAY_DAYS=0, ALLOW_NEW_REWARD=0. Genesis loading calls this so the properties are
// materialized in state (revocable with the rest of the stores) rather than only implied by
// the getOr fallbacks.
func (s *PropertyStore) SeedGenesisDefaults() error {
	for _, kv := range []struct {
		k []byte
		v int64
	}{
		{propTotalEnergyWeight, 0},
		{propTotalEnergyLimit, DefaultTotalEnergyLimit},
		{propTotalEnergyCurrentLimit, DefaultTotalEnergyLimit},
		{propTotalNetLimit, DefaultTotalNetLimit},
		{propTotalNetWeight, 0},
		{propFreeNetLimit, DefaultFreeNetLimit},
		{propPublicNetLimit, bandwidth.DefaultPublicNetLimit},
		{propPublicNetUsage, 0},
		{propPublicNetTime, 0},
		{propCancelAllUnfreezeV2, 0},
		{propTransactionFee, DefaultTransactionFee},
		{propCreateAccountFee, DefaultCreateAccountFee},
		{propUpdateAccountPermissionFee, DefaultUpdateAccountPermissionFee},
		{propMultiSignFee, DefaultMultiSignFee},
		{propMemoFee, DefaultMemoFee},
		{propTotalSignNum, DefaultTotalSignNum},
		{propUnfreezeDelayDays, 0},
		{propAllowNewReward, 0},
		{propAllowDelegateResource, 0},
		{propMinFrozenTime, 3},
		{propMaxFrozenTime, 3},
		{propAllowMultiSign, 0},
		{propAllowTvmConstantinople, 0},
		{propAllowTvmSolidity059, 0},
		{propAllowDelegateOptimization, 0},
		{propCurrentCycleNumber, 0},
		{propChangeDelegation, 0},
		{propNewRewardAlgoEffectiveCycle, NewRewardAlgoDisabled},
		{propWitnessPayPerBlock, DefaultWitnessPayPerBlock},
		{propWitnessAllowanceFrozenTime, 1},
	} {
		if err := s.PutInt64(kv.k, kv.v); err != nil {
			return err
		}
	}
	return nil
}
