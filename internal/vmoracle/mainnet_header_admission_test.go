package vmoracle

import (
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/replay"
	"google.golang.org/protobuf/proto"
)

func TestJavaOracleMainnetContractBlockHeaderAdmission(t *testing.T) {
	if os.Getenv("JTRON_ORACLE_INTEGRATION") != "1" {
		t.Skip("requires the pinned compatibility JVM")
	}
	java, e := NewOracleClientFromEnv()
	if e != nil {
		t.Fatal(e)
	}
	defer java.Close()
	requireMainnetReference(t, java)
	checkMainnetHeaderAdmission(t, java, mainnetOracleRevision)
}

func checkMainnetHeaderAdmission(t *testing.T, java *OracleClient, revision string) {
	t.Helper()
	pong, err := java.Ping()
	if err != nil {
		t.Fatal(err)
	}
	release := pong["javaTronVersion"]
	expected := "GreatVoyage-v4.8.2.2"
	if revision == mainnetOracleRevision {
		expected = "GreatVoyage-v4.8.1.1"
	}
	// An exact clean commit without local tags is still the same reference binary.
	if pong["javaTronRevision"] != revision || (release != expected && release != "untagged") {
		t.Fatalf("unexpected oracle identity: %+v", pong)
	}
	const prefix = "../../test/differential/testdata/contract_block"
	f, err := replay.LoadContractBlock(prefix + ".json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.SignedBlock()
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.AuditHeaderAdmission(b)
	if err != nil || a == nil {
		t.Fatalf("bound archive: %v", err)
	}
	wire := func(m proto.Message) string {
		v, e := proto.Marshal(m)
		if e != nil {
			t.Fatal(e)
		}
		return hex.EncodeToString(v)
	}
	in := HeaderInput{Block: wire(b), Rotation: revision == historicalV37Revision}
	file, err := os.Open(prefix + ".headers.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var src struct{ Headers []replay.BlockFixture }
	if err = json.NewDecoder(z).Decode(&src); err != nil {
		t.Fatal(err)
	}
	for _, row := range src.Headers {
		header, e := row.CapturedHeader()
		if e != nil {
			t.Fatal(e)
		}
		in.Ancestors = append(in.Ancestors, wire(header))
	}
	var native struct {
		Rotation *struct {
			ParentProduction, ChildProduction            *replay.ProductionWindow
			RawHex, Key                                  string
			HeldOut, TargetIndex                         int
			WrongOrderRejected, MaintenanceOffsetMatched bool
		}
		BlockID, ChildKey, ChildValue                                                                                   string
		Ancestors, DistinctReferences, Matched                                                                          int
		WrongRowRejected, MissingRowRejected, DeclaredKeyMatched, DefaultPermissionMatched, DifferentPermissionRejected bool
	}
	if err = java.roundTrip(Request{Method: "headers", Headers: &in}, &native); err != nil {
		t.Fatal(err)
	}
	if in.Rotation {
		w := a.Rotation
		if w == nil {
			t.Fatal("missing Go rotation")
		}
		r := native.Rotation
		if r == nil || r.RawHex != w.RawHex || r.Key != "active_witnesses" || r.HeldOut != w.HeldOut || r.TargetIndex != w.TargetIndex || (!r.WrongOrderRejected || !r.MaintenanceOffsetMatched) {
			t.Fatalf("original v37 rotation differs: %+v", r)
		}
		if r.ParentProduction == nil || r.ChildProduction == nil || !reflect.DeepEqual(r.ParentProduction, w.ParentProduction) || !reflect.DeepEqual(r.ChildProduction, w.ChildProduction) {
			t.Fatal("historical v37 production windows differ")
		}
		t.Logf("129 held-out DPoS applications: parent/child latest height + slot for all 27, 128 filled slots, solid %d -> %d (not historical cumulative counters)", r.ParentProduction.SolidHeight, r.ChildProduction.SolidHeight)
		t.Logf("v37 WitnessScheduleStore wrote %d bytes; DposService validated %d held-out producers in order, target seat %d; wrong order rejected", len(r.RawHex)/2, r.HeldOut, r.TargetIndex)
	}
	id, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}
	key, value, err := block.RecentReference(id)
	if err != nil {
		t.Fatal(err)
	}
	if native.BlockID != f.Block.BlockID || native.ChildKey != hex.EncodeToString(key) || native.ChildValue != hex.EncodeToString(value) ||
		native.Ancestors != 1129 || native.Ancestors != a.AncestorHeaders || native.DistinctReferences != 27 || native.DistinctReferences != a.DistinctReferences || native.Matched != 556 || native.Matched != a.TAPOSMatched ||
		!native.WrongRowRejected || !native.MissingRowRejected || !native.DeclaredKeyMatched || !native.DefaultPermissionMatched || !native.DifferentPermissionRejected {
		t.Fatalf("incorrect native admission: %+v", native)
	}
	t.Logf("original JVM %s: %d linked headers, %d/%d signed TAPOS, %d refs, native child row %s:%s; header signature matches declared key, not an independent parent permission", revision, native.Ancestors, native.Matched, len(b.Transactions), native.DistinctReferences, native.ChildKey, native.ChildValue)
	if path := os.Getenv("GOTRON_HEADER_REPORT"); path != "" {
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		report := map[string]any{"revision": revision, "releaseTag": release, "go": a, "native": native, "scope": "KV rows from rehashed canonical ancestry, permission controls not historical account state; no contract receipt or execution count credited."}
		v, e := json.MarshalIndent(report, "", "  ")
		if e != nil {
			t.Fatal(e)
		}
		if err = os.WriteFile(path, append(v, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
