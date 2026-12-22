package node

import (
	"bytes"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"google.golang.org/protobuf/proto"
)

// Real signed transfer and parent header; deliberately controlled stocks and
// one-transaction child. Exercise native tables and the actual Manager session,
// independently of both the historical exclusion audit and the fee plan oracle.
func TestMainnetContractBlockAssetSponsorCheckpoint(t *testing.T) {
	f, err := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	p, pb := parentControl(t)
	var tx *core.Transaction
	var op core.TransferAssetContract
	for _, v := range f.Block.Transactions {
		x, err := v.BuildTx()
		if err != nil {
			t.Fatal(err)
		}
		c := x.RawData.Contract[0]
		if c.Type == core.Transaction_Contract_TransferAssetContract {
			if err = c.Parameter.UnmarshalTo(&op); err != nil {
				t.Fatal(err)
			}
			tx = x
			break
		}
	}
	if tx == nil || len(tx.Signature) != 1 {
		t.Fatal("missing signed TRC10 body")
	}
	n := int64(proto.Size(&core.Transaction{RawData: tx.RawData, Signature: tx.Signature}) + 64)
	id := string(op.AssetName)
	parentHash, _ := block.ID(pb)
	child := mkBlock(t, p.Number+1, parentHash, p.Timestamp+3000, tx)
	childID, _ := block.ID(child)
	issuer := signoffAddr(86)
	if bytes.Equal(issuer, op.OwnerAddress) || bytes.Equal(issuer, op.ToAddress) {
		t.Fatal("control requires a separate issuer")
	}
	issue := &core.AssetIssueContract{OwnerAddress: issuer, Id: id, Name: []byte("controlled asset"), PublicFreeAssetNetLimit: n, FreeAssetNetLimit: n}
	slot := p.Timestamp / 3000
	for _, tc := range []string{"accepted", "insufficient token balance", "missing issue"} {
		t.Run(tc, func(t *testing.T) {
			s := nativeStores{"account": {}, "asset-issue-v2": {}}
			storeAnchor(t, s, pb)
			seedFeeControl(s, 73, 41, 29) // controlled parent, not historical fee stocks
			for k, v := range map[string]int64{"ALLOW_CREATION_OF_CONTRACTS": 1, " ALLOW_SAME_TOKEN_NAME": 1, "TRANSACTION_FEE": 1000, "FREE_NET_LIMIT": 600, "TOTAL_NET_WEIGHT": 1, "TOTAL_NET_LIMIT": n, "UNFREEZE_DELAY_DAYS": 0, "CHANGE_DELEGATION": 0, "WITNESS_PAY_PER_BLOCK": 0, "NEXT_MAINTENANCE_TIME": p.Timestamp + 86400000} {
				s.add("properties", []byte(k), n64(v))
			}
			// No public-free pool exists in this input: it must not be read on a
			// successful issuer charge, nor substituted for missing issuance metadata.
			payer := &core.Account{Address: op.OwnerAddress, Balance: 2000000, AssetV2: map[string]int64{id: op.Amount + 1}}
			if tc == "insufficient token balance" {
				payer.AssetV2[id] = op.Amount - 1
			}
			receiver := &core.Account{Address: op.ToAddress}
			sponsor := &core.Account{Address: issuer, LatestOprationTime: 17, Frozen: []*core.Account_Frozen{{FrozenBalance: 1000000}}}
			for _, a := range []*core.Account{payer, receiver, sponsor} {
				s.add("account", a.Address, enc(t, a))
			}
			if tc != "missing issue" {
				s.add("asset-issue-v2", op.AssetName, enc(t, issue))
			}
			parentDir := filepath.Join(t.TempDir(), "parent")
			saveStores(t, parentDir, s)
			base, err := checkpoint.Open(parentDir, checkpoint.Anchor{Number: p.Number, ID: p.BlockID, Timestamp: p.Timestamp})
			if err != nil {
				t.Fatal(err)
			}
			defer base.Close()
			overlay := &checkpointOverlay{Snapshot: base, read: map[string]bool{}, writes: map[string]db.Mutation{}}
			m := NewManager(db.NewDatabase(overlay), 0)
			if err = m.khaos.Start(pb); err != nil {
				t.Fatal(err)
			}
			var bills []bandwidth.Receipt
			m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { bills = rs })
			err = m.PushBlock(child)
			if base.Fault() != nil {
				t.Fatal(base.Fault())
			}
			if tc != "accepted" {
				reason := "insufficient asset"
				if tc == "missing issue" {
					reason = "load TRC10 issue"
				}
				if err == nil || !strings.Contains(err.Error(), reason) || m.Head().Num != p.Number || len(bills) != 0 {
					t.Fatalf("rejection: %v head=%d bills=%v", err, m.Head().Num, bills)
				}
				for _, a := range []*core.Account{payer, receiver, sponsor} {
					got, err := m.State().Accounts.Get(a.Address)
					if err != nil || !proto.Equal(a, got) {
						t.Fatalf("rejected transaction changed account: %v %v", got, err)
					}
				}
				got, err := m.State().AssetIssues.Get(op.AssetName, true)
				if tc == "missing issue" && (err == nil || got != nil) || tc != "missing issue" && (err != nil || !proto.Equal(got, issue)) {
					t.Fatalf("issue after rollback: %v %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(bills) != 1 || bills[0].NetUsage != n || bills[0].FreeNetUsage != 0 || bills[0].Fee != 0 || bills[0].NetFee != 0 ||
				!bytes.Equal(bills[0].NetPayer, issuer) || !bytes.Equal(bills[0].Owner, op.OwnerAddress) {
				t.Fatalf("sponsor bill: %+v", bills)
			}
			if err = m.db.CommitAllAtomic(nil); err != nil {
				t.Fatal(err)
			}
			storeAnchor(t, s, child)
			// Derive full expected post-state directly, not by calling PlanAsset.
			payer.AssetV2[id] = 1
			payer.FreeAssetNetUsageV2 = map[string]int64{id: n}
			payer.LatestAssetOperationTimeV2 = map[string]int64{id: slot}
			payer.LatestOprationTime = p.Timestamp
			receiver.AssetV2 = map[string]int64{id: op.Amount}
			sponsor.NetUsage = n
			sponsor.LatestConsumeTime = slot
			expected := proto.Clone(issue).(*core.AssetIssueContract)
			expected.PublicFreeAssetNetUsage = n
			expected.PublicLatestFreeNetTime = slot
			for _, a := range []*core.Account{payer, receiver, sponsor} {
				s.add("account", a.Address, enc(t, a))
			}
			s.add("asset-issue-v2", op.AssetName, enc(t, expected))
			for _, wrong := range []bool{false, true} {
				if wrong {
					expected.PublicLatestFreeNetTime--
					s.add("asset-issue-v2", op.AssetName, enc(t, expected))
				}
				dir := filepath.Join(t.TempDir(), "child")
				saveStores(t, dir, s)
				post, err := checkpoint.Open(dir, checkpoint.Anchor{Number: p.Number + 1, ID: hex.EncodeToString(childID), Timestamp: p.Timestamp + 3000})
				if err != nil {
					t.Fatal(err)
				}
				r := new(CheckpointReport)
				err = compareChild(r, overlay, post, nil)
				post.Close()
				if err != nil {
					t.Fatal(err)
				}
				if !wrong && (len(r.Divergences) != 0 || r.ChildKeysChecked < 4 || r.ChildKeysMatched != r.ChildKeysChecked) || wrong && (len(r.Divergences) != 1 || r.ChildKeysMatched+1 != r.ChildKeysChecked) {
					t.Fatalf("wrong-sponsor=%t: checked=%d matched=%d differences=%+v", wrong, r.ChildKeysChecked, r.ChildKeysMatched, r.Divergences)
				}
			}
		})
	}
}
