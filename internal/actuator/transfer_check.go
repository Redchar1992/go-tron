package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/Redchar1992/go-tron/internal/state"
)

// ErrTransferPostState requires rollback. Retrying an actuator on top of
// the first attempt's writes can debit the same sender twice.
var ErrTransferPostState = errors.New("invalid transfer post-state")

// A successful transaction and a valid txTrieRoot say nothing about the
// amounts actually written. Keep only the two preimages from validation,
// then re-read the account rows while the block can still be revoked.
type transferCheck struct {
	owner, recipient             []byte
	ownerBefore, recipientBefore int64
	amount                       int64
	assetID, assetName           string
}

func (c *transferCheck) verify(st *state.State) error {
	if c == nil || c.amount <= 0 || c.ownerBefore < c.amount || c.recipientBefore > math.MaxInt64-c.amount {
		return errors.New("missing or invalid transfer pre-state")
	}
	if err := c.checkAccount(st, c.owner, c.ownerBefore-c.amount); err != nil {
		return fmt.Errorf("sender: %w", err)
	}
	if err := c.checkAccount(st, c.recipient, c.recipientBefore+c.amount); err != nil {
		return fmt.Errorf("recipient: %w", err)
	}
	return nil
}

func (c *transferCheck) checkAccount(st *state.State, addr []byte, want int64) error {
	a, err := st.Accounts.Get(addr)
	if err != nil {
		return fmt.Errorf("read account %x: %w", addr, err)
	}
	if !bytes.Equal(a.Address, addr) {
		return fmt.Errorf("account %x has wrong address", addr)
	}
	if c.assetID == "" {
		if a.Balance != want {
			return fmt.Errorf("account %x TRX balance %d SUN, want %d", addr, a.Balance, want)
		}
		return nil
	}
	if got, ok := a.AssetV2[c.assetID]; !ok || got != want {
		return fmt.Errorf("account %x TRC10 %s balance %d (present=%t), want %d", addr, c.assetID, got, ok, want)
	}
	if c.assetName != "" {
		if got, ok := a.Asset[c.assetName]; !ok || got != want {
			return fmt.Errorf("account %x TRC10 %q balance %d (present=%t), want %d", addr, c.assetName, got, ok, want)
		}
	}
	return nil
}
