package actuator

import (
	"slices"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// ApplyProposalParameters applies an approved governance proposal's parameter map
// to PropertyStore, matching java-tron ProposalService.process (including GreatVoyage
// v4.8.3 parameter codes through #104).
func ApplyProposalParameters(st *state.State, p *core.Proposal) error {
	params := p.GetParameters()
	if len(params) == 0 {
		return nil
	}
	keys := make([]int64, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	props := st.Properties
	put := func(name string, v int64) error {
		return props.PutInt64([]byte(name), v)
	}
	putIfZero := func(name string, v int64) error {
		cur, ok, err := props.GetInt64([]byte(name))
		if err != nil {
			return err
		}
		if !ok || cur == 0 {
			return put(name, v)
		}
		return nil
	}

	for _, code := range keys {
		val := params[code]
		var err error
		switch code {
		case 0:
			err = put("MAINTENANCE_TIME_INTERVAL", val)
		case 1:
			err = put("ACCOUNT_UPGRADE_COST", val)
		case 2:
			err = put("CREATE_ACCOUNT_FEE", val)
		case 3:
			if err = put("TRANSACTION_FEE", val); err == nil {
				err = props.AppendPriceHistory([]byte("BANDWIDTH_PRICE_HISTORY"), p.GetExpirationTime(), val)
			}
		case 4:
			err = put("ASSET_ISSUE_FEE", val)
		case 5:
			err = put("WITNESS_PAY_PER_BLOCK", val)
		case 6:
			err = put("WITNESS_STANDBY_ALLOWANCE", val)
		case 7:
			err = put("CREATE_NEW_ACCOUNT_FEE_IN_SYSTEM_CONTRACT", val)
		case 8:
			err = put("CREATE_NEW_ACCOUNT_BANDWIDTH_RATE", val)
		case 9:
			err = put("ALLOW_CREATION_OF_CONTRACTS", val)
		case 10:
			err = putIfZero("REMOVE_THE_POWER_OF_THE_GR", val)
		case 11:
			if err = put("ENERGY_FEE", val); err == nil {
				err = props.AppendPriceHistory([]byte("ENERGY_PRICE_HISTORY"), p.GetExpirationTime(), val)
			}
		case 12:
			err = put("EXCHANGE_CREATE_FEE", val)
		case 13:
			err = put("MAX_CPU_TIME_OF_ONE_TX", val)
		case 14:
			err = put("ALLOW_UPDATE_ACCOUNT_NAME", val)
		case 15:
			err = put("ALLOW_SAME_TOKEN_NAME", val)
		case 16:
			err = put("ALLOW_DELEGATE_RESOURCE", val)
		case 17:
			err = put("TOTAL_ENERGY_LIMIT", val)
		case 18:
			err = put("ALLOW_TVM_TRANSFER_TRC10", val)
		case 19:
			// java-tron saveTotalEnergyLimit2: writes TOTAL_ENERGY_LIMIT, updates
			// TOTAL_ENERGY_TARGET_LIMIT = limit/ratio, and updates TOTAL_ENERGY_CURRENT_LIMIT
			// when adaptive energy is off.
			if err = put("TOTAL_ENERGY_LIMIT", val); err == nil {
				ratio, ok, rerr := props.GetInt64([]byte("ADAPTIVE_RESOURCE_LIMIT_TARGET_RATIO"))
				if rerr != nil {
					return rerr
				}
				if !ok || ratio <= 0 {
					ratio = 10
				}
				if err = put("TOTAL_ENERGY_TARGET_LIMIT", val/ratio); err == nil {
					adaptive, _, aerr := props.GetInt64([]byte("ALLOW_ADAPTIVE_ENERGY"))
					if aerr != nil {
						return aerr
					}
					if adaptive == 0 {
						err = put("TOTAL_ENERGY_CURRENT_LIMIT", val)
					}
				}
			}
		case 20:
			err = putIfZero("ALLOW_MULTI_SIGN", val)
		case 21:
			err = putIfZero("ALLOW_ADAPTIVE_ENERGY", val)
		case 22:
			err = put("UPDATE_ACCOUNT_PERMISSION_FEE", val)
		case 23:
			err = put("MULTI_SIGN_FEE", val)
		case 24:
			err = put("ALLOW_PROTO_FILTER_NUM", val)
		case 25:
			err = put("ALLOW_ACCOUNT_STATE_ROOT", val)
		case 26:
			err = put("ALLOW_TVM_CONSTANTINOPLE", val)
		case 29:
			err = put("ADAPTIVE_RESOURCE_LIMIT_MULTIPLIER", val)
		case 30:
			err = put("CHANGE_DELEGATION", val)
		case 31:
			err = put("WITNESS_127_PAY_PER_BLOCK", val)
		case 32:
			err = put("ALLOW_TVM_SOLIDITY_059", val)
		case 33:
			ratio := 24 * 60 * val
			if err = put("ADAPTIVE_RESOURCE_LIMIT_TARGET_RATIO", ratio); err == nil && ratio > 0 {
				limit, ok, lerr := props.GetInt64([]byte("TOTAL_ENERGY_LIMIT"))
				if lerr != nil {
					return lerr
				}
				if !ok {
					limit = state.DefaultTotalEnergyLimit
				}
				err = put("TOTAL_ENERGY_TARGET_LIMIT", limit/ratio)
			}
		case 35:
			err = put("FORBID_TRANSFER_TO_CONTRACT", val)
		case 39:
			err = put("ALLOW_SHIELDED_TRC20_TRANSACTION", val)
		case 40:
			err = put("ALLOW_PBFT", val)
		case 41:
			err = put("ALLOW_TVM_ISTANBUL", val)
		case 44:
			err = putIfZero("ALLOW_MARKET_TRANSACTION", val)
		case 45:
			err = put("MARKET_SELL_FEE", val)
		case 46:
			err = put("MARKET_CANCEL_FEE", val)
		case 47:
			err = put("MAX_FEE_LIMIT", val)
		case 48:
			err = put("ALLOW_TRANSACTION_FEE_POOL", val)
		case 49:
			err = put("ALLOW_BLACKHOLE_OPTIMIZATION", val)
		case 51:
			err = put("ALLOW_NEW_RESOURCE_MODEL", val)
		case 52:
			err = put("ALLOW_TVM_FREEZE", val)
		case 53:
			err = put("ALLOW_ACCOUNT_ASSET_OPTIMIZATION", val)
		case 59:
			if err = props.EnableNewRewardAlgorithmEffectiveCycle(); err == nil {
				err = put("ALLOW_TVM_VOTE", val)
			}
		case 60:
			err = put("ALLOW_TVM_COMPATIBLE_EVM", val)
		case 61:
			err = put("FREE_NET_LIMIT", val)
		case 62:
			err = put("TOTAL_NET_LIMIT", val)
		case 63:
			err = put("ALLOW_TVM_LONDON", val)
		case 65:
			err = put("ALLOW_HIGHER_LIMIT_FOR_MAX_CPU_TIME_OF_ONE_TX", val)
		case 66:
			err = put("ALLOW_ASSET_OPTIMIZATION", val)
		case 67:
			if err = props.EnableNewRewardAlgorithmEffectiveCycle(); err == nil {
				err = put("ALLOW_NEW_REWARD", val)
			}
		case 68:
			if err = put("MEMO_FEE", val); err == nil {
				err = props.AppendPriceHistory([]byte("MEMO_FEE_HISTORY"), p.GetExpirationTime(), val)
			}
		case 69:
			err = put("ALLOW_DELEGATE_OPTIMIZATION", val)
		case 70:
			err = put("UNFREEZE_DELAY_DAYS", val)
		case 71:
			err = put("ALLOW_OPTIMIZED_RETURN_VALUE_OF_CHAIN_ID", val)
		case 72:
			err = put("ALLOW_DYNAMIC_ENERGY", val)
		case 73:
			err = put("DYNAMIC_ENERGY_THRESHOLD", val)
		case 74:
			err = put("DYNAMIC_ENERGY_INCREASE_FACTOR", val)
		case 75:
			err = put("DYNAMIC_ENERGY_MAX_FACTOR", val)
		case 76:
			err = put("ALLOW_TVM_SHANGHAI", val)
		case 77:
			err = putIfZero("ALLOW_CANCEL_ALL_UNFREEZE_V2", val)
		case 78:
			err = put("MAX_DELEGATE_LOCK_PERIOD", val)
		case 79:
			err = put("ALLOW_OLD_REWARD_OPT", val)
		case 81:
			err = put("ALLOW_ENERGY_ADJUSTMENT", val)
		case 82:
			err = put("MAX_CREATE_ACCOUNT_TX_SIZE", val)
		case 83:
			err = put("ALLOW_TVM_CANCUN", val)
		case 87:
			err = put("ALLOW_STRICT_MATH", val)
		case 88:
			err = put("CONSENSUS_LOGIC_OPTIMIZATION", val)
		case 89:
			err = put("ALLOW_TVM_BLOB", val)
		case 92:
			err = put("PROPOSAL_EXPIRE_TIME", val)
		case 94:
			err = put("ALLOW_TVM_SELFDESTRUCT_RESTRICTION", val)
		case 95:
			err = put("ALLOW_TVM_PRAGUE", val)
		case 96:
			err = put("ALLOW_TVM_OSAKA", val)
		case 97:
			err = put("ALLOW_HARDEN_RESOURCE_CALCULATION", val)
		case 98:
			err = put("ALLOW_HARDEN_EXCHANGE_CALCULATION", val)
		case 99:
			err = put("ALLOW_OPTIMIZE_TVM_STORAGE", val)
		case 100:
			err = put("ALLOW_STRICT_ECDSA_VALIDATION", val)
		case 101:
			// ProposalService narrows the level to int before saveCloseExchange.
			err = put("CLOSE_EXCHANGE", int64(int32(val)))
		case 102:
			err = put("ALLOW_OPTIMIZE_TVM_STORAGE_KEY", val)
		case 103:
			err = put("ALLOW_TVM_VOTE_POWER_OPTIMIZATION", val)
		case 104:
			err = put("ALLOW_TVM_RESOURCE_OPTIMIZATION", val)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
