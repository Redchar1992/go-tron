package actuator

import (
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func TestProposalCreateApproveDeleteLifecycle(t *testing.T) {
	st := state.New(db.NewDatabase(db.NewMemKV()))
	owner := addr21(0x88)
	voter := addr21(0x89)
	for _, a := range [][]byte{owner, voter} {
		if err := st.Accounts.Put(&core.Account{Address: a, Balance: 10_000_000}); err != nil {
			t.Fatal(err)
		}
		if err := st.Witnesses.Put(&core.Witness{Address: a}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Properties.SaveLatestBlockHeaderTimestamp(1_000_000); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.SaveNextMaintenanceTime(1_800_000); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("MAINTENANCE_TIME_INTERVAL"), 1_800_000); err != nil {
		t.Fatal(err)
	}
	if err := st.Properties.PutInt64([]byte("PROPOSAL_EXPIRE_TIME"), 600_000); err != nil {
		t.Fatal(err)
	}

	makeTx := func(kind core.Transaction_Contract_ContractType, msg any) *core.Transaction {
		t.Helper()
		var p *anypb.Any
		var err error
		switch v := msg.(type) {
		case *core.ProposalCreateContract:
			p, err = anypb.New(v)
		case *core.ProposalApproveContract:
			p, err = anypb.New(v)
		case *core.ProposalDeleteContract:
			p, err = anypb.New(v)
		}
		if err != nil {
			t.Fatal(err)
		}
		return &core.Transaction{RawData: &core.TransactionRaw{
			Contract: []*core.Transaction_Contract{{Type: kind, Parameter: p}},
		}}
	}

	// 1. Create proposal #1.
	txCreate := makeTx(core.Transaction_Contract_ProposalCreateContract, &core.ProposalCreateContract{
		OwnerAddress: owner,
		Parameters:   map[int64]int64{1: 1_000_000},
	})
	if res, err := Apply(st, txCreate, BlockContext{Number: 1, Timestamp: 1_003_000}); err != nil || res.Unhandled != 0 {
		t.Fatalf("create proposal: res=%+v err=%v", res, err)
	}
	if n, _ := st.Properties.LatestProposalNum(); n != 1 {
		t.Fatalf("LatestProposalNum = %d, want 1", n)
	}
	p, err := st.Proposals.Get(1)
	if err != nil || p.GetExpirationTime() != 3_600_000 || p.GetParameters()[1] != 1_000_000 {
		t.Fatalf("proposal 1 = %+v, err=%v", p, err)
	}

	// 2. Approve and revoke approval.
	txApprove := makeTx(core.Transaction_Contract_ProposalApproveContract, &core.ProposalApproveContract{
		OwnerAddress:  voter,
		ProposalId:    1,
		IsAddApproval: true,
	})
	if _, err := Apply(st, txApprove, BlockContext{Number: 2, Timestamp: 1_006_000}); err != nil {
		t.Fatalf("approve proposal: %v", err)
	}
	if p, _ := st.Proposals.Get(1); len(p.GetApprovals()) != 1 {
		t.Fatalf("approvals = %d, want 1", len(p.GetApprovals()))
	}
	txUnapprove := makeTx(core.Transaction_Contract_ProposalApproveContract, &core.ProposalApproveContract{
		OwnerAddress:  voter,
		ProposalId:    1,
		IsAddApproval: false,
	})
	if _, err := Apply(st, txUnapprove, BlockContext{Number: 3, Timestamp: 1_009_000}); err != nil {
		t.Fatalf("unapprove proposal: %v", err)
	}
	if p, _ := st.Proposals.Get(1); len(p.GetApprovals()) != 0 {
		t.Fatalf("approvals after revoke = %d, want 0", len(p.GetApprovals()))
	}

	// 3. Delete proposal.
	txDel := makeTx(core.Transaction_Contract_ProposalDeleteContract, &core.ProposalDeleteContract{
		OwnerAddress: owner,
		ProposalId:   1,
	})
	if _, err := Apply(st, txDel, BlockContext{Number: 4, Timestamp: 1_012_000}); err != nil {
		t.Fatalf("delete proposal: %v", err)
	}
	if p, _ := st.Proposals.Get(1); p.GetState() != core.Proposal_CANCELED {
		t.Fatalf("state = %v, want CANCELED", p.GetState())
	}
}
