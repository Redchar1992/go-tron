package node

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Independent v37 control: the producer is also in standby. A 1:2 vote
// split leaves exactly 1 SUN unallocated, and commission is rounded twice.
func seedSettlementControl(t *testing.T, s nativeStores, b *core.Block, wit *core.Account, other []byte) {
	t.Helper()
	h := b.BlockHeader.RawData
	for k, v := range map[string]int64{"CHANGE_DELEGATION": 1, "WITNESS_PAY_PER_BLOCK": 8_000_000, "WITNESS_127_PAY_PER_BLOCK": 128_000_000, "CURRENT_CYCLE_NUMBER": 42, "LATEST_SOLIDIFIED_BLOCK_NUM": h.Number} {
		s.add("properties", []byte(k), n64(v))
	}
	s.add("properties", []byte("BLOCK_FILLED_SLOTS"), bytes.Repeat([]byte{'0'}, 128))
	s.add("properties", []byte("BLOCK_FILLED_SLOTS_INDEX"), binary.BigEndian.AppendUint32(nil, 127))
	wit.Allowance = 31
	s.add("account", wit.Address, enc(t, wit))
	s.add("witness", wit.Address, enc(t, &core.Witness{Address: wit.Address, VoteCount: 1, TotalProduced: 7, LatestBlockNum: h.Number, LatestSlotNum: h.Timestamp / 3000}))
	s.add("witness", other, enc(t, &core.Witness{Address: other, VoteCount: 2}))
	zero := signoffAddr(38)
	s.add("witness", zero, enc(t, &core.Witness{Address: zero}))
	s.add("delegation", []byte(fmt.Sprintf("42-%x-reward", wit.Address)), n64(13))
	s.add("delegation", []byte(fmt.Sprintf("-1-%x-brokerage", wit.Address)), binary.BigEndian.AppendUint32(nil, 96))
	s.add("delegation", []byte(fmt.Sprintf("42-%x-brokerage", other)), binary.BigEndian.AppendUint32(nil, 17))
}
func finishSettlementControl(t *testing.T, s nativeStores, b *core.Block, wit *core.Account, other []byte) {
	t.Helper()
	h := b.BlockHeader.RawData
	s.add("properties", []byte("LATEST_SOLIDIFIED_BLOCK_NUM"), n64(h.Number))
	s.add("properties", []byte("BLOCK_FILLED_SLOTS"), append(bytes.Repeat([]byte{'0'}, 127), '1'))
	s.add("properties", []byte("BLOCK_FILLED_SLOTS_INDEX"), binary.BigEndian.AppendUint32(nil, 0))
	wit.Allowance = 10_133_364
	s.add("account", wit.Address, enc(t, wit))
	s.add("account", other, enc(t, &core.Account{Address: other, Allowance: 14_506_666}))
	s.add("witness", wit.Address, enc(t, &core.Witness{Address: wit.Address, VoteCount: 1, TotalProduced: 8, LatestBlockNum: h.Number, LatestSlotNum: h.Timestamp / 3000}))
	s.add("delegation", []byte(fmt.Sprintf("42-%x-reward", wit.Address)), n64(40_533_346))
	s.add("delegation", []byte(fmt.Sprintf("42-%x-reward", other)), n64(70_826_667))
}

// A failure after all payouts and production updates must revoke the entire block.
func checkSettlementRollback(t *testing.T, p replay.BlockFixture, pb, cb *core.Block, parent nativeStores) {
	t.Helper()
	t.Run("late slot rejection revokes payouts and indexes", func(t *testing.T) {
		cut := maps.Clone(parent)
		cut["properties"] = maps.Clone(parent["properties"])
		cut.add("properties", []byte("BLOCK_FILLED_SLOTS_INDEX"), binary.BigEndian.AppendUint32(nil, 128))
		dir := t.TempDir()
		saveStores(t, dir, cut)
		src, e := checkpoint.Open(dir, checkpoint.Anchor{Number: p.Number, ID: p.BlockID, Timestamp: p.Timestamp})
		if e != nil {
			t.Fatal(e)
		}
		defer src.Close()
		o := &checkpointOverlay{Snapshot: src, read: map[string]bool{}, writes: map[string]db.Mutation{}}
		m := NewManager(db.NewDatabase(o), 0)
		m.checkpointAdmission = true
		m.settlementSink = func(*CheckpointSettlement) { t.Fatal("published rejected settlement") }
		if e = m.khaos.Start(pb); e != nil {
			t.Fatal(e)
		}
		if e = m.PushBlock(cb); e == nil || !strings.Contains(e.Error(), "BLOCK_FILLED_SLOTS_INDEX 128") || !o.scannedWitnesses || m.Head().Num != p.Number || len(o.writes) != 0 || m.db.Depth() != 0 {
			t.Fatalf("late failure not revoked: %v", e)
		}
		historyAddr, _ := hex.DecodeString("410000f90827f1c53a10cb7a02335b175320002935")
		var slot [32]byte
		binary.BigEndian.PutUint64(slot[24:], 6438)
		if old, ok, e := m.state.Storage.Get(historyAddr, slot); e != nil || !ok || !bytes.Equal(old[:], bytes.Repeat([]byte{0xa5}, 32)) {
			t.Fatalf("system hash write survived rejection: %x %v", old, e)
		}
		addr := pb.BlockHeader.RawData.WitnessAddress
		a, e := m.state.Accounts.Get(addr)
		if e != nil || a.Allowance != 31 {
			t.Fatalf("allowance leaked: %v", e)
		}
		if v, e := m.state.Delegation.GetReward(42, addr); e != nil || v != 13 {
			t.Fatalf("reward leaked: %d %v", v, e)
		}
		if v, e := m.state.Witnesses.Get(addr); e != nil || v.TotalProduced != 7 {
			t.Fatalf("production leaked: %v", e)
		}
	})
}

func checkSettlementControl(t *testing.T, fixture string, r *CheckpointReport, child nativeStores) {
	t.Helper()
	if r.Settlement == nil || r.Settlement.Rewards == nil || r.Settlement.Stats == nil {
		t.Fatal("missing post-transaction settlement")
	}
	pay, stats := r.Settlement.Rewards, r.Settlement.Stats
	if pay.Cycle != 42 || pay.Standby != 2 || pay.Candidates != 3 || pay.Votes != 3 || pay.StandbyPaidSun != 127_999_999 || pay.AllowanceSun != 24_639_999 || pay.VoterSun != 111_360_000 || stats.MissedSlots != 0 || stats.NextFilledIndex != 0 || stats.SolidHeight != 86495208 {
		t.Fatalf("incorrect post-transaction settlement: %+v %+v", pay, stats)
	}
	policy := replay.WirePolicy{WitnessPayPerBlock: 8_000_000, Witness127PayPerBlock: 128_000_000, ChangeDelegation: 1, ConsensusLogicOptimization: 1}
	if !r.Settlement.matches(policy) {
		t.Fatal("wrong reward policy")
	}
	policy.Witness127PayPerBlock--
	if r.Settlement.matches(policy) {
		t.Fatal("accepted a different standby budget")
	}
	for _, extra := range []bool{false, true} {
		t.Run(fmt.Sprintf("child candidate added=%v", extra), func(t *testing.T) {
			cut := maps.Clone(child)
			cut["witness"] = maps.Clone(child["witness"])
			addr := signoffAddr(38)
			if extra {
				addr = signoffAddr(39)
				cut.add("witness", addr, enc(t, &core.Witness{Address: addr}))
			} else {
				delete(cut["witness"], string(addr))
			}
			dir := t.TempDir()
			saveStores(t, dir, cut)
			bad, e := CheckpointReplayFile(fixture, r.ParentReadSet, dir)
			want := "postState:" + hex.EncodeToString(append([]byte("w/"), addr...))
			if e == nil || bad.BillsMatched != 2 || len(bad.Divergences) != 1 || bad.Divergences[0].Field != want {
				t.Fatalf("undetected changed candidate range: %v", e)
			}
		})
	}
}

func checkRewardReadSet(t *testing.T, fixture string, pack, points map[string]json.RawMessage) {
	t.Helper()
	zero := "witness:" + hex.EncodeToString(signoffAddr(38))
	if _, ok := points[zero]; !ok {
		t.Fatal("zero vote witness omitted")
	}
	for _, tc := range []struct{ name, want string }{
		{"no manifest", "missing complete native witness range"},
		{"invalid rate", "invalid brokerage 101"},
		{"overflowing rewards", "invalid reward stock"},
		{"unpaid candidate omitted", "incomplete or modified native witness range"},
		{"mismatched witness address", "invalid native witness key or capsule"},
		{"unknown standby budget", "WITNESS_127_PAY_PER_BLOCK"},
		{"long slot index", "BLOCK_FILLED_SLOTS_INDEX is not a 4-byte int"},
		{"nonbinary slot", "invalid native BLOCK_FILLED_SLOTS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, rows := maps.Clone(pack), maps.Clone(points)
			property := func(key string) string { return "properties:" + hex.EncodeToString([]byte(key)) }
			switch tc.name {
			case "invalid rate", "overflowing rewards":
				for k := range rows {
					if !strings.HasPrefix(k, "delegation:") {
						continue
					}
					raw, err := hex.DecodeString(strings.TrimPrefix(k, "delegation:"))
					if err != nil {
						t.Fatal(err)
					}
					if tc.name == "invalid rate" && strings.HasSuffix(string(raw), "-brokerage") {
						rows[k], _ = json.Marshal(binary.BigEndian.AppendUint32(nil, 101))
					}
					if tc.name == "overflowing rewards" && strings.HasSuffix(string(raw), "-reward") {
						rows[k], _ = json.Marshal(n64(1<<63 - 1))
					}
				}
			case "no manifest":
				delete(data, "completeWitnessRange")
			case "unpaid candidate omitted":
				delete(rows, zero)
			case "mismatched witness address":
				rows[zero], _ = json.Marshal(enc(t, &core.Witness{Address: signoffAddr(39)}))
			case "unknown standby budget":
				delete(rows, property("WITNESS_127_PAY_PER_BLOCK"))
			case "long slot index":
				rows[property("BLOCK_FILLED_SLOTS_INDEX")], _ = json.Marshal(n64(127))
			case "nonbinary slot":
				rows[property("BLOCK_FILLED_SLOTS")], _ = json.Marshal(bytes.Repeat([]byte{'2'}, 128))
			}
			data["points"], _ = json.Marshal(rows)
			path := writeControlReadSet(t, data)
			r, e := CheckpointReplayExport(fixture, path, "", t.TempDir())
			// A valid int64 stock that overflows during execution is a reproducible
			// rejection. Unknown or malformed source rows cannot certify even a prefix.
			prefix := tc.name == "overflowing rewards"
			if e == nil || !strings.Contains(e.Error(), tc.want) || r.AcceptedTransactions != 0 || r.Settlement != nil || (r.ParentReadSet != "") != prefix {
				t.Fatalf("bad input was certified: %v", e)
			}
		})
	}
}

func writeControlReadSet(t *testing.T, data map[string]json.RawMessage) string {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if _, err = z.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), fmt.Sprintf("%x.readset.json.gz", sha256.Sum256(raw)))
	if err = os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMainnetContractBlockProductionWindow(t *testing.T) {
	f, e := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.SignedBlock()
	if e != nil {
		t.Fatal(e)
	}
	a, e := f.AuditHeaderAdmission(b)
	if e != nil || a == nil || a.Rotation == nil || a.Rotation.ParentProduction == nil {
		t.Fatalf("missing production evidence: %v", e)
	}
	w := a.Rotation.ParentProduction
	st := state.New(db.NewDatabase(db.NewMemKV()))
	if e = st.Properties.PutInt64([]byte("LATEST_SOLIDIFIED_BLOCK_NUM"), 86495189); e != nil {
		t.Fatal(e)
	}
	if e = st.DB.Put([]byte("p/BLOCK_FILLED_SLOTS"), bytes.Repeat([]byte{'1'}, 128)); e != nil {
		t.Fatal(e)
	}
	if e = verifyProductionWindow(st, w); e == nil {
		t.Fatal("inferred missing production state")
	}
	for k, v := range w.Latest {
		addr, err := hex.DecodeString(k)
		if err != nil {
			t.Fatal(err)
		}
		if e = st.Witnesses.Put(&core.Witness{Address: addr, LatestBlockNum: v.Height, LatestSlotNum: v.Slot}); e != nil {
			t.Fatal(e)
		}
	}
	if e = verifyProductionWindow(st, w); e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{"height", "slot", "filled", "solid"} {
		t.Run(key, func(t *testing.T) {
			st.DB.BuildSession()
			defer st.DB.Revoke()
			switch key {
			case "height", "slot":
				row, err := st.Witnesses.Get(b.BlockHeader.RawData.WitnessAddress)
				if err != nil {
					t.Fatal(err)
				}
				if key == "height" {
					row.LatestBlockNum--
				} else {
					row.LatestSlotNum++
				}
				e = st.Witnesses.Put(row)
			case "filled":
				e = st.DB.Put([]byte("p/BLOCK_FILLED_SLOTS"), append(bytes.Repeat([]byte{'1'}, 127), '0'))
			case "solid":
				e = st.Properties.PutInt64([]byte("LATEST_SOLIDIFIED_BLOCK_NUM"), 86495190)
			}
			if e != nil {
				t.Fatal(e)
			}
			if e = verifyProductionWindow(st, w); e == nil {
				t.Fatal("accepted inconsistent " + key)
			}
		})
	}
}
