package vmoracle

import (
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

type delegationStep struct {
	TxID                       string
	Accepted                   bool
	Accounts, Resources, Edges map[string]string
}
type delegationData struct {
	from, to []byte
	res      core.ResourceCode
	sun      int64
	recall   bool
}

func signedDelegation(t *testing.T, tx *core.Transaction) (v delegationData, ok bool) {
	t.Helper()
	c := tx.RawData.Contract[0]
	switch c.Type {
	case core.Transaction_Contract_DelegateResourceContract:
		var d core.DelegateResourceContract
		if err := c.Parameter.UnmarshalTo(&d); err != nil {
			t.Fatal(err)
		}
		return delegationData{d.OwnerAddress, d.ReceiverAddress, d.Resource, d.Balance, false}, true
	case core.Transaction_Contract_UnDelegateResourceContract:
		var d core.UnDelegateResourceContract
		if err := c.Parameter.UnmarshalTo(&d); err != nil {
			t.Fatal(err)
		}
		return delegationData{d.OwnerAddress, d.ReceiverAddress, d.Resource, d.Balance, true}, true
	}
	return v, false
}
func resourceKey(prefix byte, a, b []byte) string {
	return hex.EncodeToString(append(append([]byte{prefix}, a...), b...))
}
func prepareDelegation(t *testing.T, v delegationData, ms int64, name string) DelegationStock {
	t.Helper()
	s := DelegationStock{Name: name, Accounts: map[string]string{}, Resources: map[string]string{}, Edges: map[string]string{}, NetLimit: 1, NetWeight: 1, EnergyLimit: 1, EnergyWeight: 1, Delay: 14, Cancel: 1, DR: 1, MaxLock: 100000}
	slot := ms / 3000
	owner := &core.Account{Address: v.from, Balance: 1111, LatestOprationTime: 73}
	recv := &core.Account{Address: v.to, Balance: 2222, LatestOprationTime: 85}
	putWindow := func(a *core.Account, used, last, win int64) {
		if v.res == core.ResourceCode_ENERGY {
			a.AccountResource.EnergyUsage = used
			a.AccountResource.LatestConsumeTimeForEnergy = last
			a.AccountResource.EnergyWindowSize = win
			a.AccountResource.EnergyWindowOptimized = s.Cancel == 1
		} else {
			a.NetUsage = used
			a.LatestConsumeTime = last
			a.NetWindowSize = win
			a.NetWindowOptimized = s.Cancel == 1
		}
	}
	owner.AccountResource = &core.Account_AccountResource{}
	recv.AccountResource = &core.Account_AccountResource{}
	if name == "non-scaled" {
		s.Cancel = 0
	}
	if !v.recall {
		avail := v.sun
		switch name {
		case "one-short":
			avail--
		case "one-over":
			avail++
		case "encumbered":
			putWindow(owner, 1, slot, 0)
		case "covered-by-v1":
			putWindow(owner, 1, slot, 0)
			if v.res == core.ResourceCode_ENERGY {
				owner.AccountResource.FrozenBalanceForEnergy = &core.Account_Frozen{FrozenBalance: 1_000_000}
			} else {
				owner.Frozen = []*core.Account_Frozen{{FrozenBalance: 1_000_000}}
			}
		}
		owner.FrozenV2 = []*core.Account_FreezeV2{{Type: v.res, Amount: avail}}
	} else {
		acquired := v.sun * 2
		if name == "recreated" {
			acquired = v.sun - 1
		}
		if v.res == core.ResourceCode_ENERGY {
			owner.AccountResource.DelegatedFrozenV2BalanceForEnergy = v.sun
			recv.AccountResource.AcquiredDelegatedFrozenV2BalanceForEnergy = acquired
		} else {
			owner.DelegatedFrozenV2BalanceForBandwidth = v.sun
			recv.AcquiredDelegatedFrozenV2BalanceForBandwidth = acquired
		}
		ow, rw := int64(101777), int64(201335)
		if s.Cancel == 0 {
			ow, rw = 101, 201
		}
		putWindow(owner, 111, slot-1, ow)
		putWindow(recv, 123, slot-3, rw)
		if name == "cap" {
			s.NetWeight, s.EnergyWeight = 1_000_000_000, 1_000_000_000
		}
		pair := &core.DelegatedResource{From: v.from, To: v.to}
		principal := v.sun
		if name == "partial" {
			principal += 13
		}
		if v.res == core.ResourceCode_ENERGY {
			pair.FrozenBalanceForEnergy = principal
		} else {
			pair.FrozenBalanceForBandwidth = principal
		}
		prefix := byte(1)
		if name == "expired" || name == "at-expiry" || name == "not-expired" {
			prefix = 2
			deadline := ms
			if name == "expired" {
				deadline--
			}
			if name == "not-expired" {
				deadline++
			}
			if v.res == core.ResourceCode_ENERGY {
				pair.ExpireTimeForEnergy = deadline
				pair.ExpireTimeForBandwidth = ms + 3000
				pair.FrozenBalanceForBandwidth = 17
			} else {
				pair.ExpireTimeForBandwidth = deadline
				pair.ExpireTimeForEnergy = ms + 3000
				pair.FrozenBalanceForEnergy = 17
			}
		}
		s.Resources[resourceKey(prefix, v.from, v.to)] = assetHex(t, pair)
		s.Edges[resourceKey(3, v.from, v.to)] = assetHex(t, &core.DelegatedResourceAccountIndex{Account: v.to, Timestamp: ms - 6000})
		s.Edges[resourceKey(4, v.to, v.from)] = assetHex(t, &core.DelegatedResourceAccountIndex{Account: v.from, Timestamp: ms - 6000})
	}
	s.Accounts[hex.EncodeToString(v.from)] = assetHex(t, owner)
	if name != "no-receiver" {
		s.Accounts[hex.EncodeToString(v.to)] = assetHex(t, recv)
	}
	return s
}
func goDelegations(t *testing.T, txs []*core.Transaction, ms int64, s DelegationStock) []delegationStep {
	t.Helper()
	d := db.NewDatabase(db.NewMemKV())
	st := state.New(d)
	for prefix, rows := range map[string]map[string]string{"a/": s.Accounts, "dr/": s.Resources, "di/": s.Edges} {
		for key, raw := range rows {
			k, e := hex.DecodeString(key)
			if e != nil {
				t.Fatal(e)
			}
			v, e := hex.DecodeString(raw)
			if e != nil {
				t.Fatal(e)
			}
			if e = d.Put(append([]byte(prefix), k...), v); e != nil {
				t.Fatal(e)
			}
		}
	}
	for k, v := range map[string]int64{"UNFREEZE_DELAY_DAYS": s.Delay, "ALLOW_CANCEL_ALL_UNFREEZE_V2": s.Cancel, "ALLOW_DELEGATE_RESOURCE": s.DR, "MAX_DELEGATE_LOCK_PERIOD": s.MaxLock, "TOTAL_ENERGY_WEIGHT": s.EnergyWeight, "TOTAL_ENERGY_CURRENT_LIMIT": s.EnergyLimit, "TOTAL_NET_WEIGHT": s.NetWeight, "TOTAL_NET_LIMIT": s.NetLimit, "LATEST_BLOCK_HEADER_TIMESTAMP": ms} {
		if e := st.Properties.PutInt64([]byte(k), v); e != nil {
			t.Fatal(e)
		}
	}
	dump := func(p string) map[string]string {
		out := map[string]string{}
		rows, e := d.Scan([]byte(p))
		if e != nil {
			t.Fatal(e)
		}
		for _, row := range rows {
			out[hex.EncodeToString(row.Key[len(p):])] = hex.EncodeToString(row.Value)
		}
		return out
	}
	var out []delegationStep
	for _, tx := range txs {
		d.BuildSession()
		res, err := actuator.Apply(st, tx, actuator.BlockContext{Number: 86495208, Timestamp: ms + 3000, Version: 37})
		if err != nil {
			d.Revoke()
		} else {
			if res.Unhandled != 0 {
				t.Fatal("unhandled delegation")
			}
			if _, e := d.Commit(); e != nil {
				t.Fatal(e)
			}
		}
		out = append(out, delegationStep{hex.EncodeToString(actuator.TxID(tx)), err == nil, dump("a/"), dump("dr/"), dump("di/")})
	}
	return out
}
func TestJavaOracleMainnetContractBlockDelegation(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires native java-tron actuators")
	}
	f, e := replay.LoadContractBlock(filepath.Join(repoRoot(t), "test/differential/testdata/contract_block.json"))
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.Block.Build()
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Block.Check(b); e != nil {
		t.Fatal(e)
	}
	j, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	requireMainnetReference(t, j)
	ms := f.ParentHeader.Timestamp
	var claims []map[string]any
	grants, recalls, accepted, rejected, additional := 0, 0, 0, 0, 0
	test := func(indices []int, stocks []DelegationStock, synthetic []*core.Transaction) {
		t.Helper()
		w := DelegationInput{ParentMS: ms, Stocks: stocks}
		txs := synthetic
		if txs == nil {
			for _, i := range indices {
				txs = append(txs, b.Transactions[i])
			}
		}
		for _, tx := range txs {
			w.Signed = append(w.Signed, assetHex(t, tx))
		}
		var result struct{ Runs [][]delegationStep }
		if e := j.roundTrip(Request{Method: "delegation", Delegation: &w}, &result); e != nil {
			t.Fatalf("native %v: %v", indices, e)
		}
		native := result.Runs
		if len(native) != len(stocks) {
			t.Fatal("missing JVM runs")
		}
		for i, s := range stocks {
			goSteps := goDelegations(t, txs, ms, s)
			if len(native[i]) != len(goSteps) {
				t.Fatal("missing JVM steps")
			}
			for k, a := range goSteps {
				n := native[i][k]
				if !reflect.DeepEqual(a, n) {
					t.Fatalf("%v/%s/%d Go %+v; pinned java-tron %+v", indices, s.Name, k, a, n)
				}
				want := s.Name != "one-short" && s.Name != "encumbered" && s.Name != "at-expiry" && s.Name != "not-expired" && s.Name != "lock-too-long" && s.Name != "lock-negative"
				if a.Accepted != want {
					t.Fatalf("unexpected disposition %s=%v", s.Name, a.Accepted)
				}
				if !a.Accepted && (!maps.Equal(s.Accounts, a.Accounts) || !maps.Equal(s.Resources, a.Resources) || !maps.Equal(s.Edges, a.Edges)) {
					t.Fatal("rejected transaction changed raw state")
				}
				if synthetic != nil {
					additional++
				} else if a.Accepted {
					accepted++
				} else {
					rejected++
				}
			}
		}
		claims = append(claims, map[string]any{"indices": indices, "modifiedUnsignedControls": synthetic != nil, "input": w, "jvmAfter": native})
	}
	for i, tx := range b.Transactions {
		v, ok := signedDelegation(t, tx)
		if !ok {
			continue
		}
		names := []string{"exact", "one-short", "encumbered", "covered-by-v1"}
		if grants == 0 && !v.recall {
			names = append(names, "one-over")
		}
		if v.recall {
			recalls++
			names = []string{"exact", "cap", "partial", "expired", "at-expiry", "not-expired", "recreated", "no-receiver", "non-scaled"}
		} else {
			grants++
		}
		var stocks []DelegationStock
		for _, n := range names {
			stocks = append(stocks, prepareDelegation(t, v, ms, n))
		}
		test([]int{i}, stocks, nil)
	}
	// Same genuine owner/receiver/resource and principal: reuse the accumulated
	// raw stores, do not reset between the committed grant and the later recall.
	v, _ := signedDelegation(t, b.Transactions[467])
	v2, _ := signedDelegation(t, b.Transactions[491])
	if !reflect.DeepEqual(v.from, v2.from) || !reflect.DeepEqual(v.to, v2.to) || v.sun != v2.sun || v.res != v2.res || v.recall || !v2.recall {
		t.Fatal("not the signed round trip")
	}
	test([]int{467, 491}, []DelegationStock{prepareDelegation(t, v, ms, "exact")}, nil)
	// The target contains no locked grants. Derive explicitly UNSIGNED controls
	// only, never label the modified input or its results as mainnet execution.
	for _, p := range []int64{-1, 0, 99999, 100000, 100001} {
		tx := proto.Clone(b.Transactions[467]).(*core.Transaction)
		tx.Signature, tx.Ret = nil, nil
		c := tx.RawData.Contract[0]
		var op core.DelegateResourceContract
		if e = c.Parameter.UnmarshalTo(&op); e != nil {
			t.Fatal(e)
		}
		op.Lock = true
		op.LockPeriod = p
		if e = c.Parameter.MarshalFrom(&op); e != nil {
			t.Fatal(e)
		}
		name := fmt.Sprintf("lock-%d", p)
		if p < 0 {
			name = "lock-negative"
		} else if p > 100000 {
			name = "lock-too-long"
		}
		test(nil, []DelegationStock{prepareDelegation(t, v, ms, name)}, []*core.Transaction{tx})
	}
	if grants != 95 || recalls != 64 || accepted+rejected != 959 || additional != 5 {
		t.Fatalf("coverage grants=%d recalls=%d steps=%d/%d unsigned=%d", grants, recalls, accepted, rejected, additional)
	}
	t.Logf("%d signed grants, %d signed recalls, %d controlled steps incl. ordered pair (%d accepted/%d rejected); %d additional unsigned lock controls", grants, recalls, accepted+rejected, accepted, rejected, additional)
	if path := os.Getenv("GOTRON_DELEGATION_REPORT"); path != "" {
		if err := writeMeteringReport(path, map[string]any{"javaTronRevision": mainnetOracleRevision, "blockID": f.Block.BlockID, "signedGrants": grants, "signedRecalls": recalls, "controlledAccepted": accepted, "controlledRejected": rejected, "unsignedLockControls": additional, "controls": claims, "scope": "Genuine signed inputs, controlled account/delegation/index stocks. Not historical principal or full block execution."}); err != nil {
			t.Fatal(err)
		}
	}
}
