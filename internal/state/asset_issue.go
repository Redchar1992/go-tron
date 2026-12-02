package state

import (
	"bytes"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
)

// AssetIssueStore keeps the independent name-keyed and ID-keyed native capsules.
// A missing issue is not a zero-limit issue.
type AssetIssueStore struct{ db *db.Database }

func issueKey(key []byte, v2 bool) []byte {
	if v2 {
		return nsKey([]byte("ai2/"), key)
	}
	return nsKey([]byte("ai/"), key)
}

func (s *AssetIssueStore) Get(key []byte, v2 bool) (*core.AssetIssueContract, error) {
	raw, err := s.db.Get(issueKey(key, v2))
	if err != nil {
		return nil, err
	}
	issue := new(core.AssetIssueContract)
	if err := proto.Unmarshal(raw, issue); err != nil {
		return nil, err
	}
	if len(key) == 0 || len(issue.OwnerAddress) != 21 || issue.OwnerAddress[0] != 0x41 ||
		v2 && string(key) != issue.Id || !v2 && !bytes.Equal(key, issue.Name) {
		return nil, fmt.Errorf("asset issue: invalid native capsule for %x (v2=%t)", key, v2)
	}
	return issue, nil
}

func (s *AssetIssueStore) Put(issue *core.AssetIssueContract, v2 bool) error {
	key := issue.GetName()
	if v2 {
		key = []byte(issue.GetId())
	}
	if len(key) == 0 || len(issue.GetOwnerAddress()) != 21 || issue.GetOwnerAddress()[0] != 0x41 {
		return fmt.Errorf("asset issue: missing key or issuer (v2=%t)", v2)
	}
	raw, err := marshal.Marshal(issue)
	if err != nil {
		return err
	}
	return s.db.Put(issueKey(key, v2), raw)
}

// Before the committee proposal, signed asset names use the legacy store.
// A strict native checkpoint reports missing properties as errors, not genesis defaults.
func (s *PropertyStore) AssetIDsEnabled() (bool, error) {
	flag, err := s.getOr([]byte("ALLOW_SAME_TOKEN_NAME"), 0)
	if err != nil {
		return false, err
	}
	if flag != 0 && flag != 1 {
		return false, fmt.Errorf("asset issue: invalid ALLOW_SAME_TOKEN_NAME %d", flag)
	}
	return flag == 1, nil
}
