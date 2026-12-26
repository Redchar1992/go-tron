package node

import (
	"bytes"
	"errors"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/khaos"
)

var (
	errInvalidHistoricalQueryParent = errors.New("manager: invalid historical parent link")
	errHistoricalQueryReadFailed    = errors.New("manager: historical parent read failed")
)

// historicalQueryParentUnsafe walks one checked edge for the two canonical
// read queries. The caller holds chainMu. A child returned by this helper is
// already bound to its canonical ID; a retained child must prove that binding
// before a callback can be used as evidence of ancestry.
func (m *Manager) historicalQueryParentUnsafe(current *khaos.KBlock, checkedChild bool) (*khaos.KBlock, error) {
	if m.historicalBlock == nil || current.Num <= 0 {
		return nil, nil
	}
	child := current.Block.GetBlockHeader().GetRawData()
	if child == nil || child.GetNumber() != current.Num || child.GetTimestamp() <= 0 {
		return nil, errInvalidHistoricalQueryParent
	}
	height, childTime := current.Num-1, child.GetTimestamp()
	link := child.GetParentHash()
	if len(link) != block.HashLen || block.NumberFromID(link) != height {
		return nil, errInvalidHistoricalQueryParent
	}
	if !checkedChild {
		id, err := block.IDFromHeaderRaw(child)
		if err != nil || !bytes.Equal(current.ID, id) {
			return nil, errInvalidHistoricalQueryParent
		}
	}

	// Do not pass an alias into the retained header, or let a reader's
	// scratch buffer change the ID used to verify its response.
	expected := [block.HashLen]byte(link)
	lookup := expected
	parent, err := m.historicalBlock(lookup[:])
	if err == db.ErrNotFound && parent == nil {
		return nil, nil // Keep the query's existing "not retained" contract.
	}
	if err != nil {
		return nil, errHistoricalQueryReadFailed
	}
	if parent == nil {
		return nil, nil
	}
	header := parent.GetBlockHeader().GetRawData()
	if header == nil || header.GetNumber() != height ||
		header.GetTimestamp() < 0 || header.GetTimestamp() >= childTime {
		return nil, errInvalidHistoricalQueryParent
	}
	id, err := block.IDFromHeaderRaw(header)
	if err != nil || !bytes.Equal(id, expected[:]) {
		return nil, errInvalidHistoricalQueryParent
	}
	return &khaos.KBlock{Block: parent, Num: height, ID: id, ParentID: bytes.Clone(header.GetParentHash())}, nil
}
