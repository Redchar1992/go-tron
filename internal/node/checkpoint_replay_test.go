package node

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

type nativeStores map[string]map[string][]byte

func (s nativeStores) add(store string, k, v []byte) {
	if s[store] == nil {
		s[store] = map[string][]byte{}
	}
	s[store][string(k)] = v
}
func n64(n int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(n)) }
func enc(t *testing.T, m proto.Message) []byte {
	t.Helper()
	v, e := proto.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func saveStores(t *testing.T, dir string, s nativeStores) {
	t.Helper()
	for name, rows := range s {
		p := filepath.Join(dir, name)
		d, e := leveldb.OpenFile(p, nil)
		if e != nil {
			t.Fatal(e)
		}
		for k, v := range rows {
			if e = d.Put([]byte(k), v, nil); e != nil {
				t.Fatal(e)
			}
		}
		if e = d.Close(); e != nil {
			t.Fatal(e)
		}
		// Some exported snapshots omit LOCK. The reader must not create it (or LOG).
		if e = os.Remove(filepath.Join(p, "LOCK")); e != nil {
			t.Fatal(e)
		}
	}
}
func storeAnchor(t *testing.T, s nativeStores, b *core.Block) {
	t.Helper()
	h := b.BlockHeader.RawData
	id, e := block.ID(b)
	if e != nil {
		t.Fatal(e)
	}
	g, _ := hex.DecodeString(checkpoint.MainnetGenesis)
	s.add("block-index", n64(0), g)
	s.add("block-index", n64(h.Number), id)
	s.add("block", id, enc(t, b))
	s.add("properties", []byte("latest_block_header_hash"), id)
	s.add("properties", []byte("latest_block_header_number"), n64(h.Number))
	s.add("properties", []byte("latest_block_header_timestamp"), n64(h.Timestamp))
}
func fileTree(t *testing.T, path string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	e := filepath.WalkDir(path, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.IsDir() {
			b, e := os.ReadFile(p)
			if e != nil {
				return e
			}
			out[p] = sha256.Sum256(b)
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	return out
}
func parentControl(t *testing.T) (replay.BlockFixture, *core.Block) {
	t.Helper()
	f, e := os.Open("../../test/differential/testdata/contract_block_history.json.gz")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	z, e := gzip.NewReader(f)
	if e != nil {
		t.Fatal(e)
	}
	defer z.Close()
	var hist struct {
		Prior []struct{ Block replay.BlockFixture }
	}
	if e = json.NewDecoder(z).Decode(&hist); e != nil {
		t.Fatal(e)
	}
	for _, row := range hist.Prior {
		if row.Block.Number == 86495207 {
			b, e := row.Block.Build()
			if e != nil {
				t.Fatal(e)
			}
			if e = row.Block.Check(b); e != nil {
				t.Fatal(e)
			}
			return row.Block, b
		}
	}
	t.Fatal("no real parent")
	return replay.BlockFixture{}, nil
}
func storeJSON(t *testing.T, path string, v any) []byte {
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	return b
}

// The parent header/body is real. The two transaction child and its disk state
// are CONTROLS: this is not an execution of the actual 556-transaction child.
func TestMainnetContractBlockCheckpointStrictPath(t *testing.T) {
	p, pb := parentControl(t)
	a, b, c := checkpointTestKey(t, 11).Address(), signoffAddr(12), signoffAddr(13)
	word := make([]byte, 32)
	word[31] = 42
	transfers := []proto.Message{&core.TransferContract{OwnerAddress: a, ToAddress: b, Amount: 1_000_000}, &core.TriggerSmartContract{OwnerAddress: b, ContractAddress: c}}
	types := []core.Transaction_Contract_ContractType{core.Transaction_Contract_TransferContract, core.Transaction_Contract_TriggerSmartContract}
	child := replay.BlockFixture{Number: p.Number + 1, Timestamp: p.Timestamp + 9000, ParentHash: p.BlockID, WitnessAddress: p.WitnessAddress, Version: 37}
	pid, err := hex.DecodeString(p.BlockID)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := crypto.NewBlockSignerHex(strings.Repeat("0a", 32))
	if err != nil {
		t.Fatal(err)
	}
	var wireUnits []int64
	var rows []map[string]any
	for i, op := range transfers {
		param, e := anypb.New(op)
		if e != nil {
			t.Fatal(e)
		}
		raw := &core.TransactionRaw{Expiration: p.Timestamp + 60_000, RefBlockBytes: pid[6:8], RefBlockHash: pid[8:16], FeeLimit: 10_000_000, Contract: []*core.Transaction_Contract{{Type: types[i], Parameter: param}}}
		if i == 1 {
			raw.Contract[0].PermissionId = 2
		}
		rawBytes := enc(t, raw)
		sum := sha256.Sum256(rawBytes)
		id := hex.EncodeToString(sum[:])
		sig, e := checkpointTestKey(t, byte(11+i)).Sign(sum[:])
		if e != nil {
			t.Fatal(e)
		}
		tfx := replay.TxFixture{TxID: id, RawDataHex: hex.EncodeToString(rawBytes), Signatures: []string{hex.EncodeToString(sig)}, Ret: []replay.TxResultFixture{{ContractRet: "SUCCESS"}}}
		child.Transactions = append(child.Transactions, tfx)
		n := int64(proto.Size(&core.Transaction{RawData: raw, Signature: [][]byte{sig}}) + 64)
		wireUnits = append(wireUnits, n)
		bill := map[string]any{"net_usage": n}
		ret := ""
		var fee int64
		if i == 1 {
			// The first transaction already took the last global free units. Even
			// though the VM caller's personal free quota suffices, the whole fee burns.
			fee = n * 2
			bill = map[string]any{"net_fee": fee}
			bill["result"] = "SUCCESS"
			bill["energy_usage_total"] = 66
			bill["energy_penalty_total"] = 0
			bill["energy_fee"] = 6600
			ret = hex.EncodeToString(word)
			fee += 6600
		}
		rows = append(rows, map[string]any{"id": id, "blockNumber": child.Number, "blockTimeStamp": child.Timestamp, "fee": fee, "receipt": bill, "contractResult": []string{ret}})
	}
	cb, e := child.Build()
	if e != nil {
		t.Fatal(e)
	}
	id, _ := block.ID(cb)
	child.BlockID = hex.EncodeToString(id)
	child.TxTrieRoot = hex.EncodeToString(cb.BlockHeader.RawData.TxTrieRoot)
	dir := t.TempDir()
	parentDir := filepath.Join(dir, "parent")
	childDir := filepath.Join(dir, "child")
	fixture := filepath.Join(dir, "case.json")
	body, _ := json.Marshal(rows)
	sum := sha256.Sum256(body)
	fp, e := os.Create(filepath.Join(dir, "case.receipts.json.gz"))
	if e != nil {
		t.Fatal(e)
	}
	z := gzip.NewWriter(fp)
	_, e = z.Write(body)
	if e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	if e = fp.Close(); e != nil {
		t.Fatal(e)
	}
	// Deliberately poisoned diagnostic world and a one-transaction scope. The
	// checkpoint path must ignore all of them and execute the funding tx first.
	f := replay.ContractBlockFixture{SchemaVersion: 1, Network: "mainnet", ReceiptArchiveSHA256: fmt.Sprintf("%x", sum), ParentHeader: &p, Block: child, PreState: &replay.PreState{Accounts: map[string]replay.PreAccount{hex.EncodeToString(c): {Code: "fe"}}}, Scope: replay.ContractBlockScope{ContractTxIDs: []string{child.Transactions[1].TxID}}}
	digest, err := block.HeaderRawHash(cb.BlockHeader.RawData)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(digest)
	if err != nil {
		t.Fatal(err)
	}
	f.WitnessSignature = hex.EncodeToString(sig)
	cb.BlockHeader.WitnessSignature = sig
	storeJSON(t, fixture, f)
	s := nativeStores{"account": {}, "code": {}, "contract": {}, "storage-row": {}}
	storeAnchor(t, s, pb)
	seedFeeControl(s, 73, 41, 29)
	s.add("recent-block", pid[6:8], pid[8:16])
	s.add("witness_schedule", []byte("active_witnesses"), pb.BlockHeader.RawData.WitnessAddress) // controlled single active producer
	s.add("properties", []byte("ALLOW_MULTI_SIGN"), n64(1))
	s.add("properties", []byte("TOTAL_SIGN_NUM"), []byte{0, 0, 0, 5})
	s.add("properties", []byte("MAINTENANCE_TIME_INTERVAL"), n64(21_600_000))
	s.add("properties", []byte("FORK_VERSION_27"), bytes.Repeat([]byte{1}, 27))
	s.add("properties", []byte("state_flag"), []byte{0, 0, 0, 1})
	s.add("properties", []byte("CONSENSUS_LOGIC_OPTIMIZATION"), n64(1))
	wit := &core.Account{Address: pb.BlockHeader.RawData.WitnessAddress, WitnessPermission: &core.Permission{Keys: []*core.Key{{Address: signer.Address(), Weight: 1}}}}
	s.add("account", wit.Address, enc(t, wit))
	// For the real-target negative control, allow its declared signing key in
	// this synthetic parent, but never fill any missing TAPOS rows from the archive.
	mainnet, err := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	if err != nil {
		t.Fatal(err)
	}
	declared, err := hex.DecodeString(mainnet.Block.WitnessAddress)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(declared, wit.Address) {
		t.Fatal("control requires distinct producers")
	}
	s.add("account", declared, enc(t, &core.Account{Address: declared}))
	for k, v := range map[string]int64{"ALLOW_CREATION_OF_CONTRACTS": 1, "TRANSACTION_FEE": 2, "FREE_NET_LIMIT": 600, "PUBLIC_NET_LIMIT": 75 + wireUnits[0], "PUBLIC_NET_USAGE": 150, "PUBLIC_NET_TIME": p.Timestamp/3000 - 14_400, "TOTAL_NET_WEIGHT": 0, "TOTAL_NET_LIMIT": 0, "ENERGY_FEE": 100, "TOTAL_ENERGY_WEIGHT": 0, "TOTAL_ENERGY_CURRENT_LIMIT": 0, "UNFREEZE_DELAY_DAYS": 0, "ALLOW_NEW_REWARD": 0, "ALLOW_DYNAMIC_ENERGY": 0, "NEXT_MAINTENANCE_TIME": p.Timestamp + 86400000} {
		s.add("properties", []byte(k), n64(v))
	}
	seedSettlementControl(t, s, pb, wit, declared)
	historyControl(t, s, false, pid)
	for _, x := range []*core.Account{{Address: a, Balance: 2_000_000, FreeNetUsage: 80, LatestConsumeFreeTime: p.Timestamp/3000 - 14_400}, {Address: b, ActivePermission: checkpointActiveKey(t)}, {Address: c, Type: core.AccountType_Contract}} {
		s.add("account", x.Address, enc(t, x))
	}
	s.add("contract", c, enc(t, &core.SmartContract{ContractAddress: c, OriginAddress: b, ConsumeUserResourcePercent: 100, OriginEnergyLimit: 1}))
	s.add("code", c, []byte{0x60, 0, 0x54, 0x60, 0, 0x52, 0x60, 32, 0x60, 0, 0xf3})
	// Java's v0 row key: first 16 bytes of keccak(21-byte address), low 16 of slot.
	key := append(append([]byte{}, crypto.Keccak256(c)[:16]...), make([]byte, 16)...)
	s.add("storage-row", key, word)
	// A complete, empty native transaction table is different from missing input.
	s["trans"] = map[string][]byte{}
	s.add("recent-transaction", n64(child.Number)[6:], []byte(fmt.Sprintf(`{"num":%d,"transactionIds":[]}`, child.Number-65536)))
	t.Run("missing native trans table is not evidence of absence", func(t *testing.T) {
		cut := nativeStores{}
		for k, v := range s {
			if k != "trans" {
				cut[k] = v
			}
		}
		path := t.TempDir()
		saveStores(t, path, cut)
		r, e := CheckpointReplayExport(fixture, path, "", t.TempDir())
		if e == nil || !strings.Contains(e.Error(), `required java-tron store "trans"`) || r.ParentReadSet != "" || r.AcceptedTransactions != 0 {
			t.Fatalf("missing native index accepted or exported: %v", e)
		}
	})
	checkNativePermissionInputs(t, fixture, s, b)
	checkSettlementRollback(t, p, pb, cb, s)
	checkScheduleControls(t, fixture, s, declared)
	checkInclusionPropertyControls(t, fixture, s)
	checkFeeParentInputs(t, fixture, s)
	saveStores(t, parentDir, s)
	checkHistoryFirstCall(t, p, pb, cb, parentDir, signer)
	// Separate negative control: allow the authentic target's slot and producer,
	// but omit real payer permissions and TAPOS. Neither parent state is historical.
	realParent := maps.Clone(s)
	realParent["properties"] = maps.Clone(s["properties"])
	realParent["witness_schedule"] = maps.Clone(s["witness_schedule"])
	realParent.add("properties", []byte("state_flag"), []byte{0, 0, 0, 0})
	signed, e := mainnet.SignedBlock()
	if e != nil {
		t.Fatal(e)
	}
	hist, e := mainnet.AuditHeaderAdmission(signed)
	if e != nil || hist == nil || hist.Rotation == nil {
		t.Fatalf("missing rotation for negative control: %v", e)
	}
	inferred, e := hex.DecodeString(hist.Rotation.RawHex)
	if e != nil {
		t.Fatal(e)
	}
	// Another non-producing seat is wrong, even though the real target's own seat matches.
	wrong := bytes.Clone(inferred)
	copy(wrong[:21], inferred[21:42])
	copy(wrong[21:42], inferred[:21])
	realParent.add("witness_schedule", []byte("active_witnesses"), wrong)
	t.Run("native order must match all inferred seats", func(t *testing.T) {
		dir := t.TempDir()
		saveStores(t, dir, realParent)
		r, e := CheckpointReplayFile("../../test/differential/testdata/contract_block.json", dir, "")
		if e == nil || !strings.Contains(e.Error(), "held-out historical rotation") || r.ParentRotationRowMatched || r.AcceptedTransactions != 0 {
			t.Fatalf("unrelated seats escaped comparison: %v", e)
		}
	})
	realParent.add("witness_schedule", []byte("active_witnesses"), inferred)
	realParentDir := t.TempDir()
	saveStores(t, realParentDir, realParent)
	storeAnchor(t, s, cb)
	finishSettlementControl(t, s, cb, wit, declared)
	historyControl(t, s, true, pid)
	s.add("properties", []byte("state_flag"), []byte{0, 0, 0, 0}) // the child is not a maintenance block
	seedFeeControl(s, 73+2*wireUnits[1]+6600, 41+2*wireUnits[1], 29)
	s.add("recent-block", id[6:8], id[8:16])
	s.add("properties", []byte("PUBLIC_NET_USAGE"), n64(75+wireUnits[0]))
	s.add("properties", []byte("PUBLIC_NET_TIME"), n64(p.Timestamp/3000))
	s.add("account", a, enc(t, &core.Account{Address: a, Balance: 1_000_000, FreeNetUsage: 40 + wireUnits[0], LatestConsumeFreeTime: p.Timestamp / 3000, LatestOprationTime: p.Timestamp}))
	s.add("account", b, enc(t, &core.Account{Address: b, ActivePermission: checkpointActiveKey(t), Balance: 1_000_000 - 2*wireUnits[1] - 6600, LatestOprationTime: p.Timestamp, AccountResource: &core.Account_AccountResource{LatestConsumeTimeForEnergy: p.Timestamp / 3000}}))
	for _, tf := range child.Transactions {
		key, err := hex.DecodeString(tf.TxID)
		if err != nil {
			t.Fatal(err)
		}
		s.add("trans", key, n64(child.Number))
	}
	ring := []byte(fmt.Sprintf(`{"num":%d,"transactionIds":["%s","%s"]}`, child.Number, child.Transactions[0].TxID, child.Transactions[1].TxID))
	s.add("recent-transaction", n64(child.Number)[6:], ring)
	saveStores(t, childDir, s)
	before := fileTree(t, dir)
	export := t.TempDir()
	r, e := CheckpointReplayExport(fixture, parentDir, childDir, export)
	if e != nil {
		t.Fatalf("controlled disk replay: %v; report %+v", e, r)
	}
	if r.AcceptedTransactions != 2 || r.BillsMatched != 2 || r.Checked != 1 || r.Matched != 1 || !r.ParentLinked || r.ParentReadKeys == 0 || r.ChildKeysChecked == 0 || r.ChildKeysChecked != r.ChildKeysMatched || len(r.SkippedContractTxIDs) != 0 {
		t.Fatalf("wrong strict coverage %+v", r)
	}
	if q := r.Settlement.Permissions; q == nil || q.Transactions != 2 || q.Signatures != 2 || q.Active != 1 || q.Multisigned != 0 || !q.DuplicateByAddress || q.TotalSignNum != 5 {
		t.Fatalf("incomplete historical admission counts: %+v", q)
	}
	if r.TransactionIndex == nil || r.TransactionIndex.Posted != 2 || r.TransactionIndex.ChildRowsChecked != 3 || r.TransactionIndex.ChildRowsMatched != 3 || r.TransactionIndex.RecentSlot != hex.EncodeToString(n64(child.Number)[6:]) {
		t.Fatalf("missing confirmed native index checks: %+v", r.TransactionIndex)
	}
	t.Run("different child active schedule", func(t *testing.T) {
		cut := maps.Clone(s)
		cut["witness_schedule"] = maps.Clone(s["witness_schedule"])
		cut.add("witness_schedule", []byte("active_witnesses"), declared)
		dir := t.TempDir()
		saveStores(t, dir, cut)
		r, e := CheckpointReplayFile(fixture, parentDir, dir)
		want := "postState:" + hex.EncodeToString([]byte(activeScheduleKey))
		if e == nil || r == nil || r.BillsMatched != 2 || len(r.Divergences) != 1 || r.Divergences[0].Field != want {
			t.Fatalf("accepted changed child schedule: %v", e)
		}
	})
	checkSettlementControl(t, fixture, r, s)
	checkChildTxIndexControls(t, fixture, parentDir, s, child)
	checkPermissionChild(t, fixture, parentDir, s, b)
	checkIndexRollback(t, p, pb, cb, parentDir, signer)
	checkIndexReadSets(t, fixture, r.ParentReadSet, child.Transactions[0].TxID, cb.Transactions[0])
	if r.ParentReadSet == "" || r.ChildReadSet == "" {
		t.Fatal("missing portable disk reads")
	}
	wantFees := []NativeFeeComparison{
		{Property: "BURN_TRX_AMOUNT", ParentSun: 73, GoChildSun: 73 + 2*wireUnits[1] + 6600, NativeChildSun: 73 + 2*wireUnits[1] + 6600},
		{Property: "TOTAL_CREATE_ACCOUNT_COST", ParentSun: 29, GoChildSun: 29, NativeChildSun: 29},
		{Property: "TOTAL_TRANSACTION_COST", ParentSun: 41, GoChildSun: 41 + 2*wireUnits[1], NativeChildSun: 41 + 2*wireUnits[1]},
	}
	if !reflect.DeepEqual(r.NativeFeeCounters, wantFees) {
		t.Fatalf("fee stock evidence: %+v, want %+v", r.NativeFeeCounters, wantFees)
	}
	checkFeeControl(t, fixture, r.ParentReadSet, s)
	// The block ID does not commit the signature. Reject a different body of
	// signature bytes even when the native tip, parent link and Merkle root match.
	mismatchedBlock := proto.Clone(cb).(*core.Block)
	mismatchedBlock.BlockHeader.WitnessSignature[0] ^= 1
	keys := nativeStores{}
	storeAnchor(t, keys, mismatchedBlock)
	changedDir := t.TempDir()
	saveStores(t, changedDir, keys)
	if bad, e := CheckpointReplayFile(fixture, r.ParentReadSet, changedDir); e == nil || !strings.Contains(e.Error(), "child witness signature") || bad.AcceptedTransactions != 0 {
		t.Fatalf("accepted substituted native signature: %v", e)
	}
	standalone, err := CheckpointReplayFile(fixture, r.ParentReadSet, r.ChildReadSet)
	if err != nil || standalone.ParentReadKeys != r.ParentReadKeys || standalone.ChildKeysMatched != r.ChildKeysMatched || standalone.BillsMatched != 2 || standalone.Matched != 1 {
		t.Fatalf("portable replay differs: %+v %v", standalone, err)
	}
	if !reflect.DeepEqual(standalone.Settlement, r.Settlement) || !reflect.DeepEqual(standalone.NativeFeeCounters, wantFees) {
		t.Fatal("portable fee and reward evidence did not round trip")
	}
	// The file still has the correct parent and a valid content digest but one
	// raw account was not captured. It cannot be interpreted as an absent account.
	proof, err := os.Open(r.ParentReadSet)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(proof)
	if err != nil {
		t.Fatal(err)
	}
	var pack map[string]json.RawMessage
	if err = json.NewDecoder(reader).Decode(&pack); err != nil {
		t.Fatal(err)
	}
	reader.Close()
	proof.Close()
	var points map[string]json.RawMessage
	if err = json.Unmarshal(pack["points"], &points); err != nil {
		t.Fatal(err)
	}
	checkPermissionReadSet(t, fixture, pack, points, b)
	checkHistoryPortable(t, fixture, r, s, pack, points)
	checkRewardReadSet(t, fixture, pack, points)
	delete(points, "account:"+hex.EncodeToString(b))
	pack["points"], _ = json.Marshal(points)
	bad := writeControlReadSet(t, pack)
	if _, err = CheckpointReplayFile(fixture, bad, ""); err == nil || !strings.Contains(err.Error(), "unknown checkpoint point") {
		t.Fatalf("uncaptured account accepted: %v", err)
	}
	for _, src := range []string{parentDir, childDir} {
		if _, err = CheckpointReplayExport(fixture, parentDir, childDir, filepath.Join(src, "bad", "nested")); err == nil {
			t.Fatal("export allowed inside input")
		}
	}
	if !reflect.DeepEqual(before, fileTree(t, dir)) {
		t.Fatal("wrote to a checkpoint")
	}
	// Same authentic block header does not make these controlled balances
	// genuine parent state. The real target must fail, not use its inline scope.
	real, realErr := CheckpointReplayExport("../../test/differential/testdata/contract_block.json", realParentDir, "", export)
	if realErr == nil || real == nil || real.BlockID == r.BlockID || !real.PreStateAnchorMatched || real.AcceptedTransactions != 0 || real.Checked != 0 {
		t.Fatalf("missing actual parent state did not fail closed: %+v %v", real, realErr)
	}
	if !real.ParentRotationRowMatched || !strings.Contains(realErr.Error(), "tx 13: permission: missing permission 4") {
		t.Fatalf("real target did not stop at first missing non-default permission: %v", realErr)
	}
	if !r.NativeHeaderAdmission || real.NativeHeaderAdmission {
		t.Fatal("native header admission incorrectly reported")
	}
	if real.ParentReadSet == "" || !strings.Contains(real.ReadSetScope, "rejected") {
		t.Fatal("rejected path lost its input prefix")
	}
	again, againErr := CheckpointReplayFile("../../test/differential/testdata/contract_block.json", real.ParentReadSet, "")
	if againErr == nil || againErr.Error() != realErr.Error() || again.AcceptedTransactions != 0 {
		t.Fatalf("cannot reproduce exact rejection %v / %v", realErr, againErr)
	}
	t.Logf("controlled child: %d transactions, %d VM, %d complete fee bills, %d independently checked touched keys; real 556-tx target rejected with deliberately incomplete state", r.AcceptedTransactions, r.Matched, r.BillsMatched, r.ChildKeysMatched)
	if reportPath := os.Getenv("GOTRON_CHECKPOINT_CONTROL_REPORT"); reportPath != "" {
		// Describe fixtures honestly, and do not store dead temp paths in the report.
		cp := *r
		cp.ParentReadSet = filepath.Base(cp.ParentReadSet)
		cp.ChildReadSet = filepath.Base(cp.ChildReadSet)
		if err := os.MkdirAll(filepath.Dir(reportPath), 0700); err != nil {
			t.Fatal(err)
		}
		parentRaw, err := os.ReadFile(r.ParentReadSet)
		if err != nil {
			t.Fatal(err)
		}
		childRaw, err := os.ReadFile(r.ChildReadSet)
		if err != nil {
			t.Fatal(err)
		}
		fixtureRaw, err := os.ReadFile(fixture)
		if err != nil {
			t.Fatal(err)
		}
		receiptRaw, err := os.ReadFile(filepath.Join(dir, "case.receipts.json.gz"))
		if err != nil {
			t.Fatal(err)
		}
		rejectedRaw, err := os.ReadFile(real.ParentReadSet)
		if err != nil {
			t.Fatal(err)
		}
		stem := fmt.Sprintf("control-%x", sha256.Sum256(fixtureRaw))
		bundle := map[string]any{"fixture": stem + ".json", "realTargetRejectedPrefix": filepath.Base(real.ParentReadSet), "kind": "controlled-disk-roundtrip-not-mainnet-signoff", "control": cp, "portableReplayMatched": standalone.Matched, "realTargetID": real.BlockID, "realTargetAccepted": false, "realTargetNegativeControl": realErr.Error(), "scope": "Real parent body; synthetic child, native state and expected child changes. No historical raw checkpoint at parent has been supplied."}
		// Store content-addressed inputs only alongside the explicitly labelled control.
		for name, data := range map[string][]byte{cp.ParentReadSet: parentRaw, cp.ChildReadSet: childRaw, filepath.Base(real.ParentReadSet): rejectedRaw, stem + ".json": fixtureRaw, stem + ".receipts.json.gz": receiptRaw} {
			artifact := filepath.Join(filepath.Dir(reportPath), name)
			old, readErr := os.ReadFile(artifact)
			if readErr == nil {
				if !bytes.Equal(old, data) {
					t.Fatalf("existing offline control artifact differs: %s", name)
				}
			} else if errors.Is(readErr, os.ErrNotExist) {
				if err := os.WriteFile(artifact, data, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Fatal(readErr)
			}
		}
		storeJSON(t, reportPath, bundle)
	}
	if _, e = CheckpointReplayFile(fixture, childDir, ""); e == nil {
		t.Fatal("accepted retained parent from later state")
	}
	if _, e = CheckpointReplayFile(fixture, parentDir, parentDir); e == nil {
		t.Fatal("accepted incorrect post-state height")
	}
	// A missing storage store is not the same as an absent row inside it: the
	// VM itself may turn read errors into zero; the replay's sticky fault must win.
	renamed := filepath.Join(dir, "moved-row")
	if e = os.Rename(filepath.Join(parentDir, "storage-row"), renamed); e != nil {
		t.Fatal(e)
	}
	if _, e = CheckpointReplayFile(fixture, parentDir, ""); e == nil || !strings.Contains(e.Error(), "storage-row") {
		t.Fatalf("missing store was not rejected: %v", e)
	}
	if e = os.Rename(renamed, filepath.Join(parentDir, "storage-row")); e != nil {
		t.Fatal(e)
	}
	// Wrong network-wide post-state cannot pass just because both bills and both
	// payer accounts match. Check it independently of a corrupt storage-row.
	saveStores(t, childDir, nativeStores{"properties": {"PUBLIC_NET_USAGE": n64(74 + wireUnits[0])}})
	if r, e = CheckpointReplayFile(fixture, parentDir, childDir); e == nil || r.BillsMatched != 2 || r.ChildKeysMatched+1 != r.ChildKeysChecked {
		t.Fatalf("undetected public bandwidth divergence: %+v %v", r, e)
	}
	saveStores(t, childDir, nativeStores{"properties": {"PUBLIC_NET_USAGE": n64(75 + wireUnits[0])}})
	// Same target receipt, different independent child word: accepted txs are not
	// evidence of post-state equality.
	changed := append([]byte(nil), word...)
	changed[31]++
	saveStores(t, childDir, nativeStores{"storage-row": {string(key): changed}})
	if r, e = CheckpointReplayFile(fixture, parentDir, childDir); e == nil || r.ChildKeysMatched+1 != r.ChildKeysChecked || r.BillsMatched != 2 {
		t.Fatalf("undetected child divergence %+v %v", r, e)
	}
}
