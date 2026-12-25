package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"maps"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// proposalCreateActuator implements ProposalCreateContract (java-tron ProposalCreateActuator).
type proposalCreateActuator struct{}

func (proposalCreateActuator) Validate(ctx *Context) error {
	c := new(core.ProposalCreateContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack ProposalCreateContract: %w", err)
	}
	owner := c.GetOwnerAddress()
	if _, err := address.FromBytes(owner); err != nil {
		return fmt.Errorf("actuator: ProposalCreateContract owner: %w", err)
	}
	if ok, err := ctx.State.Accounts.Has(owner); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("actuator: ProposalCreateContract owner %x does not exist", owner)
	}
	if ok, err := ctx.State.Witnesses.Has(owner); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("actuator: ProposalCreateContract witness %x does not exist", owner)
	}
	if len(c.GetParameters()) == 0 {
		return errors.New("actuator: ProposalCreateContract has no parameters")
	}
	return nil
}

func (proposalCreateActuator) Execute(ctx *Context) error {
	c := new(core.ProposalCreateContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	latest, err := ctx.State.Properties.LatestProposalNum()
	if err != nil {
		return err
	}
	id := latest + 1

	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	maintInterval, err := ctx.State.Properties.MaintenanceTimeInterval()
	if err != nil {
		return err
	}
	nextMaint, err := ctx.State.Properties.NextMaintenanceTime()
	if err != nil {
		return err
	}
	expireDur, err := ctx.State.Properties.ProposalExpireTime()
	if err != nil {
		return err
	}
	var expirationTime int64
	if maintInterval > 0 {
		round := (now + expireDur - nextMaint) / maintInterval
		expirationTime = nextMaint + (round+1)*maintInterval
	} else {
		expirationTime = now + expireDur
	}

	p := &core.Proposal{
		ProposalId:      id,
		ProposerAddress: append([]byte(nil), c.GetOwnerAddress()...),
		Parameters:      maps.Clone(c.GetParameters()),
		CreateTime:      now,
		ExpirationTime:  expirationTime,
		State:           core.Proposal_PENDING,
	}
	if err := ctx.State.Proposals.Put(p); err != nil {
		return err
	}
	return ctx.State.Properties.SaveLatestProposalNum(id)
}

// proposalApproveActuator implements ProposalApproveContract (java-tron ProposalApproveActuator).
type proposalApproveActuator struct{}

func (proposalApproveActuator) Validate(ctx *Context) error {
	c := new(core.ProposalApproveContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack ProposalApproveContract: %w", err)
	}
	owner := c.GetOwnerAddress()
	if _, err := address.FromBytes(owner); err != nil {
		return fmt.Errorf("actuator: ProposalApproveContract owner: %w", err)
	}
	if ok, err := ctx.State.Accounts.Has(owner); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("actuator: ProposalApproveContract owner %x does not exist", owner)
	}
	if ok, err := ctx.State.Witnesses.Has(owner); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("actuator: ProposalApproveContract witness %x does not exist", owner)
	}
	latest, err := ctx.State.Properties.LatestProposalNum()
	if err != nil {
		return err
	}
	if c.GetProposalId() > latest {
		return fmt.Errorf("actuator: ProposalApproveContract proposal %d does not exist", c.GetProposalId())
	}
	p, err := ctx.State.Proposals.Get(c.GetProposalId())
	if errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("actuator: ProposalApproveContract proposal %d does not exist", c.GetProposalId())
	}
	if err != nil {
		return err
	}
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	if now >= p.GetExpirationTime() {
		return fmt.Errorf("actuator: ProposalApproveContract proposal %d expired", c.GetProposalId())
	}
	if p.GetState() == core.Proposal_CANCELED {
		return fmt.Errorf("actuator: ProposalApproveContract proposal %d canceled", c.GetProposalId())
	}
	approved := proposalHasApproval(p, owner)
	if c.GetIsAddApproval() && approved {
		return fmt.Errorf("actuator: ProposalApproveContract witness %x already approved proposal %d", owner, c.GetProposalId())
	}
	if !c.GetIsAddApproval() && !approved {
		return fmt.Errorf("actuator: ProposalApproveContract witness %x has not approved proposal %d", owner, c.GetProposalId())
	}
	return nil
}

func (proposalApproveActuator) Execute(ctx *Context) error {
	c := new(core.ProposalApproveContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	p, err := ctx.State.Proposals.Get(c.GetProposalId())
	if err != nil {
		return err
	}
	owner := c.GetOwnerAddress()
	if c.GetIsAddApproval() {
		p.Approvals = append(p.Approvals, append([]byte(nil), owner...))
	} else {
		filtered := make([][]byte, 0, len(p.Approvals))
		for _, a := range p.Approvals {
			if !bytes.Equal(a, owner) {
				filtered = append(filtered, a)
			}
		}
		p.Approvals = filtered
	}
	return ctx.State.Proposals.Put(p)
}

// proposalDeleteActuator implements ProposalDeleteContract (java-tron ProposalDeleteActuator).
type proposalDeleteActuator struct{}

func (proposalDeleteActuator) Validate(ctx *Context) error {
	c := new(core.ProposalDeleteContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return fmt.Errorf("unpack ProposalDeleteContract: %w", err)
	}
	owner := c.GetOwnerAddress()
	if _, err := address.FromBytes(owner); err != nil {
		return fmt.Errorf("actuator: ProposalDeleteContract owner: %w", err)
	}
	if ok, err := ctx.State.Accounts.Has(owner); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("actuator: ProposalDeleteContract owner %x does not exist", owner)
	}
	latest, err := ctx.State.Properties.LatestProposalNum()
	if err != nil {
		return err
	}
	if c.GetProposalId() > latest {
		return fmt.Errorf("actuator: ProposalDeleteContract proposal %d does not exist", c.GetProposalId())
	}
	p, err := ctx.State.Proposals.Get(c.GetProposalId())
	if errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("actuator: ProposalDeleteContract proposal %d does not exist", c.GetProposalId())
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(p.GetProposerAddress(), owner) {
		return fmt.Errorf("actuator: ProposalDeleteContract proposal %d not owned by %x", c.GetProposalId(), owner)
	}
	now, err := ctx.State.Properties.LatestBlockHeaderTimestamp()
	if err != nil {
		return err
	}
	if now >= p.GetExpirationTime() {
		return fmt.Errorf("actuator: ProposalDeleteContract proposal %d expired", c.GetProposalId())
	}
	if p.GetState() == core.Proposal_CANCELED {
		return fmt.Errorf("actuator: ProposalDeleteContract proposal %d already canceled", c.GetProposalId())
	}
	return nil
}

func (proposalDeleteActuator) Execute(ctx *Context) error {
	c := new(core.ProposalDeleteContract)
	if err := ctx.Contract.GetParameter().UnmarshalTo(c); err != nil {
		return err
	}
	p, err := ctx.State.Proposals.Get(c.GetProposalId())
	if err != nil {
		return err
	}
	p.State = core.Proposal_CANCELED
	return ctx.State.Proposals.Put(p)
}

func proposalHasApproval(p *core.Proposal, addr []byte) bool {
	for _, a := range p.GetApprovals() {
		if bytes.Equal(a, addr) {
			return true
		}
	}
	return false
}
