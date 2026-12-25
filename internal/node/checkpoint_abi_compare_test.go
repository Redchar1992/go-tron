package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// Independent synthetic portable parent/child inputs; no native DB or signer.
func openABISnapshot(t *testing.T, b, retained *core.Block, stores nativeStores) *checkpoint.Snapshot {
	t.Helper()
	if retained != nil {
		storeAnchor(t, stores, retained)
	}
	storeAnchor(t, stores, b)
	h := b.BlockHeader.RawData
	id, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}
	anchor := checkpoint.Anchor{Number: h.Number, ID: hex.EncodeToString(id), Timestamp: h.Timestamp}
	points := map[string][]byte{}
	for store, rows := range stores {
		for k, v := range rows {
			points[store+":"+hex.EncodeToString([]byte(k))] = v
		}
	}
	payload := map[string]json.RawMessage{}
	for k, v := range map[string]any{
		"version": 1, "stateTip": anchor, "points": points, "completeAccountAssetPrefixes": map[string]any{},
	} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		payload[k] = raw
	}
	s, err := checkpoint.Open(writeControlReadSet(t, payload), anchor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestCheckpointABIChildComparison(t *testing.T) {
	for _, tc := range []struct {
		name, mutate, wantError string
		oldABI, childABI        []byte
		embedded, childOmitted  bool
		wantDiff                bool
	}{
		{"existing_empty", "", "", []byte{}, []byte{}, true, false, false},
		{"existing_nonempty", "", "", []byte{0x0a, 0}, []byte{0x0a, 0}, true, false, false},
		{"insert_empty", "", "", nil, []byte{}, false, false, false},
		{"split_legacy_and_keep_unknown_fields", "", "", nil, []byte{0x0a, 0, 0x18, 7}, true, false, false},
		{"child_proves_absence", "", "", nil, nil, false, false, true},
		{"child_omits_ABI", "", "unknown checkpoint point abi:", nil, nil, false, true, false},
		{"child_ABI_content_differs", "", "", nil, []byte{0x0a, 0}, false, false, true},
		{"child_deleted_existing_empty", "", "", []byte{}, nil, false, false, true},
		{"lost_write", "drop-write", "missing or wrong ABI insertion", nil, []byte{}, false, false, true},
		{"lost_read_and_write", "drop-both", "lacks parent ABI observation", nil, []byte{}, false, false, false},
		{"wrong_write", "wrong-value", "missing or wrong ABI insertion", nil, []byte{}, false, false, true},
		{"delete_is_not_empty", "delete", "missing or wrong ABI insertion", nil, []byte{}, false, false, true},
		{"same_bytes_rewrite_is_not_preservation", "rewrite", "rewrote existing ABI row", []byte{}, []byte{}, true, false, false},
		{"retained_embedded_ABI", "retain-embedded", "retained embedded ABI", nil, []byte{0x0a, 0, 0x18, 7}, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := isContractTarget()
			ak, mk := "abi/"+string(addr), "m/"+string(addr)
			parent := mkBlock(t, 1, make([]byte, 32), 3000)
			id, err := block.ID(parent)
			if err != nil {
				t.Fatal(err)
			}
			child := mkBlock(t, 2, id, 6000)
			old := abiLegacyMeta(t, addr, tc.embedded)
			side := nativeStores{}
			side.add("contract", addr, enc(t, old))
			side.add("abi", addr, tc.oldABI)
			source := &checkpointOverlay{Snapshot: openABISnapshot(t, parent, nil, side),
				read: map[string]bool{}, writes: map[string]db.Mutation{}}
			d := db.NewDatabase(source)
			st := state.New(d)
			d.BuildSession()
			meta, err := st.Contracts.GetMetadata(addr)
			if err != nil {
				t.Fatal(err)
			}
			hash := extWord(t, stopCodeHashHex)
			meta.CodeHash = hash
			if err := st.Contracts.PutCheckpointCodeHash(meta); err != nil {
				t.Fatal(err)
			}
			if err := d.CommitAllAtomic(nil); err != nil {
				t.Fatal(err)
			}
			// Independent child: its ABI value/error comes from the test
			// case, not the mutations produced by the writer under test.
			post := proto.CloneOf(old)
			post.Abi, post.CodeHash = nil, hash
			postStores := nativeStores{}
			postStores.add("contract", addr, enc(t, post))
			if !tc.childOmitted {
				postStores.add("abi", addr, tc.childABI)
			}
			want := openABISnapshot(t, child, parent, postStores)
			if err := want.CheckRetainedParent(source.Snapshot); err != nil {
				t.Fatal(err)
			}
			switch tc.mutate {
			case "drop-both":
				delete(source.read, ak)
				fallthrough
			case "drop-write":
				delete(source.writes, ak)
			case "wrong-value":
				source.writes[ak] = db.Mutation{Key: []byte(ak), Value: []byte{0x0a, 0}}
			case "delete":
				source.writes[ak] = db.Mutation{Key: []byte(ak), Delete: true}
			case "rewrite":
				source.writes[ak] = db.Mutation{Key: []byte(ak), Value: tc.oldABI}
			case "retain-embedded":
				bad := proto.CloneOf(post)
				bad.Abi = old.Abi
				source.writes[mk] = db.Mutation{Key: []byte(mk), Value: enc(t, bad)}
			}
			report := &CheckpointReport{}
			err = compareChild(report, source, want, nil)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("missing write-set rejection %q: %v", tc.wantError, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.wantDiff {
				if len(report.Divergences) != 1 || report.Divergences[0].Field != "postState:"+hex.EncodeToString([]byte(ak)) {
					t.Fatalf("missing ABI divergence: %+v", report.Divergences)
				}
				got, expected := report.Divergences[0].Got, report.Divergences[0].Want
				if got == expected {
					t.Fatal("ABI presence/content was conflated")
				}
				t.Logf("abi divergence: go=%s child=%s", got, expected)
			} else if len(report.Divergences) != 0 {
				t.Fatalf("unexpected divergence: %+v", report.Divergences)
			}
			if tc.wantError == "" && !tc.wantDiff && (report.ChildKeysRequired != 2 ||
				report.ChildKeysChecked != 2 || report.ChildKeysMatched != 2 || !bytes.Equal(source.writes[mk].Value, enc(t, post))) {
				t.Fatalf("not a complete exact m/ and ABI comparison: %d/%d/%d", report.ChildKeysMatched,
					report.ChildKeysChecked, report.ChildKeysRequired)
			}
			t.Logf("compared=%d/%d matched=%d abiWrite=%t result=%s",
				report.ChildKeysChecked, report.ChildKeysRequired, report.ChildKeysMatched, hasABIMutation(source, ak), fmt.Sprint(err))
		})
	}
}

func hasABIMutation(source *checkpointOverlay, key string) bool {
	_, ok := source.writes[key]
	return ok
}
