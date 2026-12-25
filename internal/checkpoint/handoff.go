package checkpoint

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// CheckHandoffStores requires the baseline physical stores for mainnet
// handoff, including stores a particular admission probe might never query.
// A valid empty table is different from a missing one. The conditional ABI
// dependency of a hash refresh is proved separately by Snapshot.Get when
// needed; portable probes cannot establish physical table availability.
func (s *Snapshot) CheckHandoffStores() ([]string, error) {
	if s.portable {
		return nil, errors.New("handoff requires native LevelDB stores")
	}
	names := []string{
		"properties", "block-index", "block", "account", "account-asset",
		"witness", "witness_schedule", "votes", "delegation",
		"recent-block", "trans", "recent-transaction",
		"contract", "code", "storage-row", "contract-state",
		"asset-issue", "asset-issue-v2", "DelegatedResource", "DelegatedResourceAccountIndex",
	}
	for _, name := range names {
		if _, err := s.t.open(name); err != nil {
			return nil, fmt.Errorf("handoff store %q: %w", name, err)
		}
	}
	return names, nil
}

// TipBlockBytes returns the exact signed capsule already validated by Open.
// Do not reserialize it or reread whatever happens to be at this height now.
func (s *Snapshot) TipBlockBytes() ([]byte, error) {
	id, _ := hex.DecodeString(s.anchor.ID)
	return s.data.point(rawKey("block", id))
}

// TipBlock returns a detached copy of the validated capsule.
func (s *Snapshot) TipBlock() (*core.Block, error) {
	raw, err := s.TipBlockBytes()
	if err != nil {
		return nil, err
	}
	var b core.Block
	if err := proto.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// CheckRetainedParent binds both the height index and the complete signed
// capsule in the child to the original parent. The block ID alone does not
// cover the witness signature.
func (s *Snapshot) CheckRetainedParent(parent *Snapshot) error {
	a := parent.anchor
	if s.anchor.Number-1 != a.Number || s.anchor.Timestamp <= a.Timestamp || s.tipParentID != a.ID {
		return errors.New("checkpoint tips do not form a parent/child pair")
	}
	id, err := s.raw("block-index", be(a.Number))
	if err != nil || hex.EncodeToString(id) != a.ID {
		return fmt.Errorf("child has wrong or missing parent index: %x (%v)", id, err)
	}
	want, err := parent.data.point(rawKey("block", id))
	if err != nil {
		return err
	}
	got, err := s.raw("block", id)
	if err != nil {
		return fmt.Errorf("child missing signed parent: %w", err)
	}
	if !bytes.Equal(got, want) {
		return errors.New("child retained a different signed parent capsule")
	}
	return nil
}
