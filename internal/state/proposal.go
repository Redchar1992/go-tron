package state

import (
	"encoding/binary"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var proposalPrefix = []byte("pr/")

// ProposalStore persists governance core.Proposal capsules keyed by big-endian
// 8-byte proposal_id (matching java-tron ProposalStore / ByteArray.fromLong).
type ProposalStore struct{ db *db.Database }

func proposalKey(id int64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(id))
	return nsKey(proposalPrefix, buf[:])
}

// Get returns the proposal with id, or db.ErrNotFound.
func (s *ProposalStore) Get(id int64) (*core.Proposal, error) {
	b, err := s.db.Get(proposalKey(id))
	if err != nil {
		return nil, err
	}
	p := new(core.Proposal)
	if err := proto.Unmarshal(b, p); err != nil {
		return nil, err
	}
	return p, nil
}

// Put stores p under its ProposalId.
func (s *ProposalStore) Put(p *core.Proposal) error {
	b, err := marshal.Marshal(p)
	if err != nil {
		return err
	}
	return s.db.Put(proposalKey(p.GetProposalId()), b)
}
