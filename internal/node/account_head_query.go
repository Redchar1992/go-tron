package node

import (
	"errors"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
	"github.com/Redchar1992/go-tron/internal/state"
)

// LocalAccountAtHead reads an account and its local ledger evidence under
// one chain read lock. The returned header and account are detached. A valid
// header is returned even when the account read fails (including ErrNotFound);
// a nil header never attests that an account is absent.
func (m *Manager) LocalAccountAtHead(addr []byte) (account *core.Account, header *core.BlockHeaderRaw, headID, genesisID [block.HashLen]byte, err error) {
	if m == nil {
		return nil, nil, headID, genesisID, nil
	}
	m.chainMu.RLock()
	defer m.chainMu.RUnlock()

	head, err := m.localLedgerHeadLocked()
	if err != nil || head == nil {
		return nil, nil, headID, genesisID, err
	}
	if m.state.Accounts == nil {
		return nil, nil, headID, genesisID, nil
	}
	raw := head.Block.GetBlockHeader().GetRawData()
	a, err := walletAccount(m.state, addr, raw)
	return a, proto.CloneOf(raw), [block.HashLen]byte(head.ID), m.vmGenesisID, err
}

// walletAccount mirrors Wallet.getAccount on a detached account. The caller
// pins the header and the property store to the same session under chainMu.
func walletAccount(st *state.State, addr []byte, header *core.BlockHeaderRaw) (*core.Account, error) {
	row, err := st.Accounts.Get(addr)
	if err != nil {
		return nil, err
	}
	a := proto.CloneOf(row)
	normalizeWalletFrozenV2(a)
	ar := a.GetAccountResource()
	if header == nil || (a.NetUsage == 0 && a.FreeNetUsage == 0 && ar.GetEnergyUsage() == 0 &&
		a.LatestConsumeTime == 0 && a.LatestConsumeFreeTime == 0 && ar.GetLatestConsumeTimeForEnergy() == 0) {
		return a, nil
	}
	epoch, err := st.Properties.ResourceGenesisTimestamp()
	if err != nil || epoch < 0 || epoch > header.Timestamp {
		return nil, errors.New("invalid wallet resource epoch")
	}
	policy, err := st.Properties.ResourceWindowPolicy()
	if err != nil {
		return nil, errors.New("cannot read wallet resource policy")
	}
	now := resource.HeadSlot(header.Timestamp, epoch)
	// Use the same increase(usage, 0, ...) and windows as AccountResource,
	// without requiring asset metadata or stake limits for an account read.
	project := func(usage, consumed *int64, window int64) error {
		last := *consumed
		if last > now && last >= epoch && last <= header.Timestamp {
			// Already in milliseconds. Only convert back for recovery.
			last = resource.HeadSlot(last, epoch)
		} else if last > 0 && last <= now {
			*consumed = epoch + last*resource.BlockProducedIntervalMs
		}
		if *usage < 0 || last < 0 || last > now {
			return errors.New("invalid wallet resource usage or consume time")
		}
		used, err := policy.IncreaseUsage(*usage, 0, last, now, window)
		if err != nil {
			return err
		}
		*usage = used
		return nil
	}
	if err := project(&a.FreeNetUsage, &a.LatestConsumeFreeTime, resource.DefaultWindowSlots); err != nil {
		return nil, err
	}
	if err := project(&a.NetUsage, &a.LatestConsumeTime, resource.DecodedWindowSlots(a.NetWindowSize, a.NetWindowOptimized)); err != nil {
		return nil, err
	}
	if ar != nil {
		if err := project(&ar.EnergyUsage, &ar.LatestConsumeTimeForEnergy, resource.DecodedWindowSlots(ar.EnergyWindowSize, ar.EnergyWindowOptimized)); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// Wallet.sortFrozenV2List keeps the first entry per resource and fills
// missing types with zero. Leave accounts without any V2 stake list alone.
func normalizeWalletFrozenV2(a *core.Account) {
	if len(a.FrozenV2) == 0 {
		return
	}
	old := a.FrozenV2
	a.FrozenV2 = nil
	for _, code := range []core.ResourceCode{core.ResourceCode_BANDWIDTH, core.ResourceCode_ENERGY, core.ResourceCode_TRON_POWER} {
		entry := &core.Account_FreezeV2{Type: code}
		for _, v := range old {
			if v != nil && v.Type == code {
				entry = v
				break
			}
		}
		a.FrozenV2 = append(a.FrozenV2, entry)
	}
}
