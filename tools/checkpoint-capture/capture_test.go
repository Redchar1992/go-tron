//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/syndtr/goleveldb/leveldb"
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}

func number(n int64) []byte {
	return binary.BigEndian.AppendUint64(nil, uint64(n))
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	must(t, err)
	return b
}

func encode(t *testing.T, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	must(t, err)
	return b
}

func put(t *testing.T, dir, store string, rows ...[]byte) {
	t.Helper()
	db, err := leveldb.OpenFile(filepath.Join(dir, store), nil)
	must(t, err)
	for i := 0; i < len(rows); i += 2 {
		must(t, db.Put(rows[i], rows[i+1], nil))
	}
	must(t, db.Close())
}

func capsule(t *testing.T, dir string, b *core.Block) checkpoint.Anchor {
	t.Helper()
	id, err := block.ID(b)
	must(t, err)
	h := b.BlockHeader.RawData
	put(t, dir, "properties", []byte("latest_block_header_number"), number(h.Number),
		[]byte("latest_block_header_timestamp"), number(h.Timestamp), []byte("latest_block_header_hash"), id)
	put(t, dir, "block-index", number(0), unhex(t, checkpoint.MainnetGenesis), number(h.Number), id)
	put(t, dir, "block", id, encode(t, b))
	return checkpoint.Anchor{Number: h.Number, ID: hex.EncodeToString(id), Timestamp: h.Timestamp}
}

// The block bytes are real. Only three synthetic tables are populated; no
// state or transaction result is derived by this negative control.
func TestInspectArchivedBlockCapsule(t *testing.T) {
	f, err := replay.LoadContractBlock("../../test/differential/testdata/contract_block.json")
	must(t, err)
	b, err := f.Block.Build()
	must(t, err)
	o := options{inspect: true, source: t.TempDir()}
	a := capsule(t, o.source, b)
	r, err := capture(t.Context(), o, originalTarget)
	must(t, err)
	if r.Status != "INSPECTED" || r.Source.ID != f.Block.BlockID || r.Source.ParentID != f.Block.ParentHash ||
		r.Source.Number != 86495208 || len(b.Transactions) != 556 {
		t.Fatalf("wrong tip: %+v", r)
	}
	b.Transactions = b.Transactions[:555]
	put(t, o.source, "block", unhex(t, a.ID), encode(t, b))
	if _, err := capture(t.Context(), o, originalTarget); err == nil || !strings.Contains(err.Error(), "Merkle") {
		t.Fatalf("accepted truncated body: %v", err)
	}
}

func emptyBlock(t *testing.T, dir string, n int64, parent string) checkpoint.Anchor {
	a := capsule(t, dir, &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: n, Timestamp: n * 3000, ParentHash: unhex(t, parent), TxTrieRoot: block.ZeroHash(),
	}}})
	must(t, os.WriteFile(filepath.Join(dir, "height"), []byte(strconv.FormatInt(n, 10)), 0600))
	return a
}

func redoKey(store string, key []byte) []byte {
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(len(store))), store...), key...)
}

// The stand-in checks the actual argv, start database and conditional stop.
// It never uses a JVM, P2P or a remote service.
const fakeJava = `#!/bin/sh
set -eu
if [ "$1" = "-version" ]; then
  echo "test jvm" >&2
  exit 0
fi
test "$1" = -jar && test "$3" = -c && test "$5" = -d || exit 2
test "$6" = "$PWD" || exit 3
test ! -e "$6/database/tmp" || exit 5
height=$(sed -n 's/^node.shutdown.BlockHeight = //p' "$4")
test "$(cat "$6/database/height")" = "$((height-1))" || exit 4
echo "$$" > process.pid
echo "$height" > requested
root=$(dirname "$2")
if [ -e "$root/failure" ]; then
  case "$(cat "$root/failure")" in
    timeout) exec sleep 20 ;;
    error) exit 9 ;;
    stale) exit 0 ;;
  esac
fi
mv database previous
cp -R "$root/$height" database
`

func fixture(t *testing.T, atParent bool) (options, plan) {
	t.Helper()
	dir := t.TempDir()
	// Only test-owned temporary directories need to become writable for cleanup.
	t.Cleanup(func() {
		must(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				return os.Chmod(path, 0700)
			}
			return err
		}))
	})
	at := func(name string) string { return filepath.Join(dir, name) }
	a := emptyBlock(t, at("1"), 1, checkpoint.MainnetGenesis)
	b := emptyBlock(t, at("2"), 2, a.ID)
	c := emptyBlock(t, at("3"), 3, b.ID)
	put(t, at("1"), "tmp", redoKey("properties", []byte("latest_block_header_number")), append([]byte{3}, number(1)...))
	put(t, at("3"), "tmp", redoKey("properties", []byte("latest_block_header_number")), append([]byte{3}, number(3)...),
		redoKey("properties", []byte("deleted")), []byte{2})
	o := options{source: at("1"), java: at("java"), jar: at("FullNode.jar"), config: at("base.conf"), out: at("capture"), file: at("plan.json"), execute: true}
	if atParent {
		o.source, a = at("2"), b
	}
	must(t, os.WriteFile(o.java, []byte(fakeJava), 0700))
	must(t, os.WriteFile(o.jar, []byte("local test jar"), 0600))
	must(t, os.WriteFile(o.config, []byte("net.type = mainnet\nlocalwitness = [\n]\n# node.shutdown.BlockCount = 5\n"), 0600))
	p := plan{Network: "mainnet", Source: a, Parent: b, Child: c, JavaVersion: "test jvm",
		JavaSHA: digest(read(t, o.java)), JarSHA: digest(read(t, o.jar)), ConfigSHA: digest(read(t, o.config))}
	savePlan(t, o, p)
	return o, p
}

func savePlan(t *testing.T, o options, p plan) {
	t.Helper()
	b, err := json.Marshal(p)
	must(t, err)
	must(t, os.WriteFile(o.file, b, 0600))
}

// These tiny process and storage controls have a fixed synthetic pair,
// not a selectable mainnet interval. Only run() chooses the CLI exemption.
func (p plan) fixedPair() fixedTarget {
	return fixedTarget{Parent: p.Parent, Child: p.Child, ChildVersion: 0}
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s absent: %v", path, err)
	}
}

func TestDryRunAndFreeze(t *testing.T) {
	for _, atParent := range []bool{false, true} {
		t.Run(fmt.Sprintf("startAtParent=%t", atParent), func(t *testing.T) {
			o, p := fixture(t, atParent)
			before, err := lockTree(t.Context(), o.source)
			must(t, err)
			before.close()
			o.execute = false
			r, err := capture(t.Context(), o, p.fixedPair())
			must(t, err)
			if r.Status != "PLANNED" || r.Parent.Launch == atParent || r.Child.Tip != nil {
				t.Fatalf("bad dry run: %+v", r)
			}
			absent(t, o.out)
			o.execute = true
			r, err = capture(t.Context(), o, p.fixedPair())
			must(t, err)
			must(t, before.walk(t.Context(), nil))
			if r.Status != "FROZEN" || r.Parent.Tip.Anchor != p.Parent || r.Child.Tip.Anchor != p.Child ||
				r.Child.Tip.FlushedRows != 2 || r.Child.ExitCode == nil || *r.Child.ExitCode != 0 {
				t.Fatalf("missing verification: %+v", r)
			}
			if atParent {
				absent(t, filepath.Join(o.out, "parent", "requested"))
			} else {
				if string(read(t, filepath.Join(o.out, "parent", "requested"))) != "2\n" {
					t.Fatal("parent did not stop at 2")
				}
				read(t, filepath.Join(o.source, "tmp", "CURRENT"))
				read(t, filepath.Join(o.out, "parent", "input-tmp", "CURRENT"))
			}
			frozen := filepath.Join(o.out, "frozen")
			var got report
			must(t, json.Unmarshal(read(t, filepath.Join(frozen, "manifest.json")), &got))
			if got.Status != "FROZEN" || got.Child.Tip.ParentID != p.Parent.ID || got.Child.ConfigSHA != digest(read(t, filepath.Join(o.out, "child", "capture.conf"))) {
				t.Fatal("invalid published manifest")
			}
			absent(t, filepath.Join(frozen, "child", "tmp"))
			read(t, filepath.Join(o.out, "child", "verified-tmp", "CURRENT"))
			for _, name := range []string{"parent", "child"} {
				db := filepath.Join(frozen, name)
				st, err := os.Stat(filepath.Join(db, "height"))
				must(t, err)
				original, err := os.Stat(filepath.Join(o.source, "height"))
				must(t, err)
				if os.SameFile(st, original) || st.Mode().Perm()&0222 != 0 {
					t.Fatal("unprotected or aliased output")
				}
			}
			if _, err := capture(t.Context(), o, p.fixedPair()); err == nil || !strings.Contains(err.Error(), "existing") {
				t.Fatalf("allowed overwrite: %v", err)
			}
		})
	}
}

func TestFailedCaptureNeverPublishes(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"stale", "wrong persisted tip"}, {"error", "exit status 9"}, {"timeout", "deadline exceeded"},
		{"link", "parent link"}, {"journal", "unmerged v1"}, {"version", "java -version"}, {"fork", "wrong persisted tip"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			o, p := fixture(t, true)
			root := filepath.Dir(o.file)
			switch tc.mode {
			case "link":
				wrong := unhex(t, p.Parent.ID)
				wrong[31] ^= 1
				p.Child = emptyBlock(t, filepath.Join(root, "3"), 3, hex.EncodeToString(wrong))
			case "fork":
				wrong := unhex(t, p.Child.ID)
				wrong[20] ^= 1
				p.Child.ID = hex.EncodeToString(wrong)
			case "journal":
				put(t, filepath.Join(root, "3"), "tmp", redoKey("properties", []byte("missing")), []byte{3, 1})
			case "version":
				p.JavaVersion = "unexpected"
			default:
				must(t, os.WriteFile(filepath.Join(root, "failure"), []byte(tc.mode), 0600))
			}
			savePlan(t, o, p)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if tc.mode == "timeout" {
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			}
			_, err := capture(ctx, o, p.fixedPair())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
			absent(t, filepath.Join(o.out, "frozen"))
			absent(t, filepath.Join(o.out, ".pending", "manifest.json"))
			if tc.mode == "timeout" {
				pid, err := strconv.Atoi(strings.TrimSpace(string(read(t, filepath.Join(o.out, "child", "process.pid")))))
				must(t, err)
				if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
					t.Fatal("timed-out worker still alive")
				}
			}
		})
	}
}

func TestUnsafeInputsDoNotStartJava(t *testing.T) {
	o, p := fixture(t, true)
	check := func(bad options, want string) {
		t.Helper()
		if _, err := capture(t.Context(), bad, p.fixedPair()); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want rejection %q: %v", want, err)
		}
		absent(t, bad.out)
	}
	bad := o
	alias := filepath.Join(filepath.Dir(o.file), "alias")
	must(t, os.Symlink(o.source, alias))
	bad.out = filepath.Join(alias, "nested")
	check(bad, "outside")
	must(t, os.WriteFile(o.jar, []byte("changed jar"), 0600))
	check(o, "SHA-256")
	must(t, os.WriteFile(o.jar, []byte("local test jar"), 0600))
	for _, s := range []string{"node.shutdown.BlockCount=1", "include \"other.conf\"", "localwitness=[\"secret\"]", "path = ${HOME}"} {
		must(t, os.WriteFile(o.config, []byte(s), 0600))
		badPlan := p
		badPlan.ConfigSHA = digest([]byte(s))
		savePlan(t, o, badPlan)
		check(o, "standalone")
	}
	p.Source = p.Child
	savePlan(t, o, p)
	check(o, "S <= H-1")
	live, err := leveldb.OpenFile(filepath.Join(o.source, "properties"), nil)
	must(t, err)
	check(o, "cannot lock")
	must(t, live.Close())
	must(t, os.MkdirAll(filepath.Join(o.source, "checkpoint", "111"), 0700))
	check(o, "v2 checkpoint")
	must(t, os.Symlink(o.jar, filepath.Join(o.source, "other")))
	check(o, "refusing link")
}

func TestVerifiedRedoDoesNotBypassReplayGuard(t *testing.T) {
	dir := t.TempDir()
	a := emptyBlock(t, dir, 1, checkpoint.MainnetGenesis)
	key := append([]byte{0x41}, bytes.Repeat([]byte{12}, 20)...)
	token := append(bytes.Clone(key), "1001"...)
	put(t, dir, "properties", []byte("ALLOW_ASSET_OPTIMIZATION"), number(1), []byte("empty"), []byte{})
	put(t, dir, "account", key, encode(t, &core.Account{Address: key, AssetOptimized: true, Balance: 5}))
	put(t, dir, "account-asset", token, number(6))
	redo := &core.Account{Address: key, Balance: 5, AssetV2: map[string]int64{"1001": 6, "1002": 0}}
	put(t, dir, "tmp", redoKey("account", key), append([]byte{3}, encode(t, redo)...), redoKey("properties", []byte("empty")), []byte{3})
	tip, err := checkpoint.InspectLevelDB(dir)
	must(t, err)
	if tip.FlushedRows != 2 {
		t.Fatal(tip)
	}
	if s, err := checkpoint.Open(dir, a); err == nil {
		s.Close()
		t.Fatal("strict replay allowed residual tmp")
	}
	put(t, dir, "account-asset", token, number(7))
	if _, err := checkpoint.InspectLevelDB(dir); err == nil || !strings.Contains(err.Error(), "account-asset") {
		t.Fatalf("accepted a stale external balance: %v", err)
	}
}

func TestColdCopyRejectsChangedUnrelatedTable(t *testing.T) {
	dir := t.TempDir()
	emptyBlock(t, dir, 1, checkpoint.MainnetGenesis)
	put(t, dir, "storage-row", []byte("slot"), []byte("old"))
	tree, err := lockTree(t.Context(), dir)
	must(t, err)
	defer tree.close()
	// A new table file would not be detected by simply rereading properties.
	must(t, os.WriteFile(filepath.Join(dir, "storage-row", "000500.ldb"), []byte("new"), 0600))
	if err := tree.clone(t.Context(), filepath.Join(t.TempDir(), "copy")); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("copied an unstable input: %v", err)
	}
}
