package node

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func checkInclusionPropertyControls(t *testing.T, fixture string, good nativeStores) {
	t.Helper()
	for _, tc := range []struct {
		name, key string
		opt, flag []byte
	}{
		{"missing optimization switch", "CONSENSUS_LOGIC_OPTIMIZATION", nil, nil},
		{"invalid optimization switch", "CONSENSUS_LOGIC_OPTIMIZATION", n64(2), nil},
		{"invalid maintenance flag", "state_flag", n64(1), []byte{0, 0, 0, 2}},
		{"missing maintenance flag", "state_flag", n64(1), nil},
		{"long instead of native int", "state_flag", n64(1), n64(0)},
		{"legacy schedule still needs maintenance flag", "state_flag", n64(0), nil},
		{"legacy schedule with native flag", "", n64(0), []byte{0, 0, 0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := maps.Clone(good)
			s["properties"] = maps.Clone(good["properties"])
			for k, v := range map[string][]byte{"CONSENSUS_LOGIC_OPTIMIZATION": tc.opt, "state_flag": tc.flag} {
				if v == nil {
					delete(s["properties"], k)
				} else {
					s.add("properties", []byte(k), v)
				}
			}
			path := t.TempDir()
			saveStores(t, path, s)
			r, err := CheckpointReplayFile(fixture, path, "")
			if tc.key == "" {
				if err != nil || r.AcceptedTransactions != 2 {
					t.Fatalf("legacy replay: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.key) || r == nil || r.AcceptedTransactions != 0 {
				t.Fatalf("invalid admission policy: %v", err)
			}
		})
	}
}

// Exercise the same maintenance time edges as the native MaintenanceManager writer,
// independently of transaction admission and without requiring an archive election.
func TestMainnetContractBlockChildMaintenanceFlag(t *testing.T) {
	signer, err := crypto.NewBlockSignerHex(strings.Repeat("0b", 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ nextDelta, want int64 }{{-1, 1}, {0, 1}, {1, 0}} {
		t.Run(fmt.Sprint(tc.nextDelta), func(t *testing.T) {
			m := newSeededManager(t)
			m.checkpointAdmission = true
			ts := m.HeadBlock().BlockHeader.RawData.Timestamp + 3000
			h := &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: 1, Timestamp: ts, WitnessAddress: signer.Address()}}
			d, e := block.HeaderRawHash(h.RawData)
			if e != nil {
				t.Fatal(e)
			}
			h.WitnessSignature, e = signer.Sign(d)
			if e != nil {
				t.Fatal(e)
			}
			props := m.state.Properties
			putFeeProps(t, props, controlFeeProps(0, 0, 0))
			for key, value := range map[string]int64{"ALLOW_MULTI_SIGN": 0, "NEXT_MAINTENANCE_TIME": ts + tc.nextDelta, "state_flag": 1 - tc.want} {
				if e = props.PutInt64([]byte(key), value); e != nil {
					t.Fatal(e)
				}
			}
			m.db.BuildSession()
			defer m.db.Revoke()
			if e = m.processBlock(&core.Block{BlockHeader: h}); e != nil {
				t.Fatal(e)
			}
			n, ok, e := props.GetInt64([]byte("state_flag"))
			if e != nil || !ok || n != tc.want {
				t.Fatalf("child flag %d (present=%t): %v; want %d", n, ok, e, tc.want)
			}
		})
	}
}

// The child and its valid witness-permission signature do not change.
func checkScheduleControls(t *testing.T, fixture string, good nativeStores, other []byte) {
	t.Helper()
	for _, tc := range []struct {
		name, why string
		row       []byte
	}{
		{"signed but out of turn", "unscheduled producer", other},
		{"missing parent rotation", "active_witnesses", nil},
		{"torn native rotation", "active_witnesses", other[:20]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := maps.Clone(good)
			src["witness_schedule"] = maps.Clone(good["witness_schedule"])
			if tc.row == nil {
				delete(src["witness_schedule"], "active_witnesses")
			} else {
				src.add("witness_schedule", []byte("active_witnesses"), tc.row)
			}
			dir := t.TempDir()
			saveStores(t, dir, src)
			r, e := CheckpointReplayFile(fixture, dir, "")
			if e == nil || !strings.Contains(e.Error(), tc.why) || r == nil || r.AcceptedTransactions != 0 || r.BillsChecked != 0 {
				t.Fatalf("invalid parent schedule accepted: %v", e)
			}
		})
	}
}
