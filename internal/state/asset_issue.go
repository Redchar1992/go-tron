package state

import (
	"bytes"
	"fmt"
	"strconv"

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
	return DecodeAssetIssue(raw, key, v2)
}

// DecodeAssetIssue binds the native issuance row to the requested table key.
// The checkpoint adapter uses the same checks before certifying a read set.
func DecodeAssetIssue(raw, key []byte, v2 bool) (*core.AssetIssueContract, error) {
	issue := new(core.AssetIssueContract)
	if err := proto.Unmarshal(raw, issue); err != nil {
		return nil, fmt.Errorf("asset issue %x (v2=%t): %w", key, v2, err)
	}
	// AssetIssueActuator assigns Long.toString(tokenIdNum) to both capsules.
	// In name mode this ID is the destination key of BOTH balance mirrors;
	// an absent or ambiguous ID cannot be replaced with the name.
	id, err := strconv.ParseInt(issue.Id, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != issue.Id ||
		len(issue.Name) == 0 || len(issue.OwnerAddress) != 21 || issue.OwnerAddress[0] != 0x41 ||
		v2 && string(key) != issue.Id || !v2 && !bytes.Equal(key, issue.Name) {
		return nil, fmt.Errorf("asset issue: invalid native capsule for %x (v2=%t)", key, v2)
	}
	return issue, nil
}

// TransferIssue resolves the signed key against the selected historical table.
// Activation bypasses bandwidth sponsorship, not the issuance prerequisite.
func (s *State) TransferIssue(key []byte) (*core.AssetIssueContract, bool, error) {
	byID, err := s.Properties.AssetIDsEnabled()
	if err != nil {
		return nil, false, err
	}
	issue, err := s.AssetIssues.Get(key, byID)
	if err != nil {
		return nil, false, fmt.Errorf("load TRC10 issue %q (v2=%t): %w", key, byID, err)
	}
	return issue, byID, nil
}

// RequireAssetCoverage is for an optimized capsule missing the requested ID.
// Inline balances win. Otherwise AssetUtil may import a split balance, so
// only a disabled import or a complete logical account proves absence.
func (s *State) RequireAssetCoverage(addr []byte) error {
	flag, err := s.Properties.RequireInt64("ALLOW_ASSET_OPTIMIZATION")
	if err != nil {
		return err
	}
	switch flag {
	case 0:
		return nil
	case 1:
		if !s.DB.BaseMaterialized(nsKey([]byte("account-asset/"), addr)) {
			return fmt.Errorf("unverified account-asset prefix %x", addr)
		}
		return nil
	default:
		return fmt.Errorf("invalid ALLOW_ASSET_OPTIMIZATION %d", flag)
	}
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
