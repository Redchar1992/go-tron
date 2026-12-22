package node

import (
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/khaos"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const shortFixtureExpirationMS int64 = 60_000

// Set an explicit window on a newly constructed synthetic transaction whose
// ordinary test chain uses small millisecond timestamps. Do not use this to
// edit a built block, an existing signature, or a historical fixture.
func timedFixture(tx *core.Transaction) *core.Transaction {
	if tx.GetRawData() == nil || tx.GetRawData().GetExpiration() != 0 || len(tx.GetSignature()) != 0 {
		panic("timedFixture requires a new unsigned fixture with no specified expiration")
	}
	tx.RawData.Expiration = shortFixtureExpirationMS
	return tx
}

func timedTransfer(t *testing.T, from, to []byte, amount int64) *core.Transaction {
	t.Helper()
	return timedFixture(transfer(t, from, to, amount))
}

// Some account/resource tests deliberately use a nonzero genesis clock to
// observe the parent time. Keep the clock and actual synthetic header aligned.
func fixtureGenesisTime(t *testing.T, m *Manager, ms int64) []byte {
	t.Helper()
	root := m.HeadBlock()
	if root == nil || block.Number(root) != 0 || m.db.Depth() != 0 {
		t.Fatal("expected only an unexecuted fixture genesis")
	}
	root.BlockHeader.RawData.Timestamp = ms
	m.khaos = khaos.New(0)
	if err := m.Start(root); err != nil {
		t.Fatal(err)
	}
	return m.Head().ID
}
