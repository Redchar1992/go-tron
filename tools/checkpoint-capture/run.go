//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
)

// The base must already be a trusted, reviewed standalone config. These
// checks catch operator mistakes, not arbitrary hostile HOCON or JVM code.
var (
	emptyWitness = regexp.MustCompile(`(?m)^[ \t]*localwitness\s*=\s*\[\s*\][ \t]*\r?$`)
	unsupported  = regexp.MustCompile(`(?i)\b(shutdown|blocktime|blockcount|blockheight|privatekey|localwitness\w*)\b|\binclude\s*("|required|url|file|classpath)|\$\{|"""`)
)

func checkConfig(base []byte) error {
	if len(strings.TrimSpace(string(base))) == 0 {
		return errors.New("missing mainnet configuration")
	}
	for _, line := range strings.Split(emptyWitness.ReplaceAllString(string(base), ""), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		if unsupported.MatchString(line) {
			return errors.New("require standalone config without includes, substitutions, localwitness or shutdown settings")
		}
	}
	return nil
}

func configFor(base []byte, height int64) []byte {
	// Replace any per-store paths. Without this storage.properties can
	// redirect individual writable stores outside -d.
	return fmt.Appendf(nil, `%s
net.type = mainnet
localwitness = []
localwitnesskeystore = []
storage.db.engine = "LEVELDB"
storage.db.directory = "database"
storage.index.directory = "index"
storage.properties = []
storage.backup.enable = false
storage.checkpoint.version = 1
storage.checkpoint.sync = true
storage.snapshot.maxFlushCount = 1
node.p2p.version = 11111
node.dynamicConfig.enable = false
node.metrics.prometheus.enable = false
node.metrics.storageEnable = false
node.rpc.enable = false
node.rpc.solidityEnable = false
node.rpc.PBFTEnable = false
node.http.fullNodeEnable = false
node.http.solidityEnable = false
node.http.PBFTEnable = false
node.jsonrpc.httpFullNodeEnable = false
node.jsonrpc.httpSolidityEnable = false
node.jsonrpc.httpPBFTEnable = false
node.shutdown.BlockHeight = %d
`, base, height)
}

type captureRun struct {
	options
	selected *scanReport // nil only for a previously fixed pair
}

// Only supervise a fresh foreground process group. Never signal an operator PID.
func (o captureRun) runJava(ctx context.Context, p *plan, dir, log string, result *stage, args ...string) error {
	if err := checkFile(o.java, p.JavaSHA); err != nil {
		return err
	}
	if result != nil && o.selected != nil {
		// The preceding database copy may have taken hours.
		if err := o.review.recheck(ctx, o.selected); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, log), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, o.java, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, f, f
	cmd.Env = []string{"LANG=C", "PATH=/usr/bin:/bin", "HOME=" + dir}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	err = cmd.Run()
	err = errors.Join(err, f.Close(), ctx.Err())
	if cmd.Process != nil {
		group := -cmd.Process.Pid
		if e := syscall.Kill(group, 0); !errors.Is(e, syscall.ESRCH) {
			_ = syscall.Kill(group, syscall.SIGKILL)
			return errors.Join(err, errors.New("Java left a live process group; refusing freeze"))
		}
	}
	if err != nil {
		return fmt.Errorf("Java (%s): %w", filepath.Join(dir, log), err)
	}
	if result != nil {
		code := cmd.ProcessState.ExitCode()
		result.ExitCode = &code
	}
	return nil
}

func (o captureRun) verifyCopy(path string, want checkpoint.Anchor) (err error) {
	s, err := checkpoint.Open(path, want)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	if err := s.Verify(); err != nil {
		return err
	}
	if o.selected != nil && want == o.selected.Candidate.Child {
		raw, err := s.TipBlockBytes()
		if err != nil {
			return err
		}
		return o.selected.checkChild(raw)
	}
	return nil
}

func (o captureRun) executePlan(ctx context.Context, src *coldTree, base []byte, r *report) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Mkdir(o.out, 0700); err != nil {
		return err
	}
	pending := filepath.Join(o.out, ".pending")
	if err := os.Mkdir(pending, 0700); err != nil {
		return err
	}
	p := r.Plan
	if err := o.runJava(ctx, p, o.out, "version.log", nil, "-version"); err != nil {
		return err
	}
	version, err := os.ReadFile(filepath.Join(o.out, "version.log"))
	if err != nil {
		return err
	}
	if line, _, _ := strings.Cut(string(version), "\n"); strings.TrimSpace(line) != p.JavaVersion {
		return errors.New("unexpected java -version; see version.log")
	}

	if err := o.freeze(ctx, src, "parent", p, base, p.Source, p.Parent, r.Parent); err != nil {
		return fmt.Errorf("parent: %w", err)
	}
	parent, err := lockTree(ctx, filepath.Join(pending, "parent"))
	if err != nil {
		return err
	}
	defer parent.close()
	if err = o.freeze(ctx, parent, "child", p, base, p.Parent, p.Child, r.Child); err != nil {
		return fmt.Errorf("child: %w", err)
	}
	child, err := lockTree(ctx, filepath.Join(pending, "child"))
	if err != nil {
		return err
	}
	defer child.close()

	// Reopen both sealed copies before the expensive physical checksums.
	// At H check the exact signed capsule, not only the persisted header ID.
	copies := []struct {
		tree  *coldTree
		stage *stage
	}{{parent, r.Parent}, {child, r.Child}}
	for _, pair := range copies {
		if err := o.verifyCopy(pair.tree.dir, pair.stage.Tip.Anchor); err != nil {
			return err
		}
	}
	if p.TraceRevision != "" {
		if _, err := os.Lstat(filepath.Join(o.out, "child", ".trace.pending")); !errors.Is(err, os.ErrNotExist) {
			return errors.New("unfinished or duplicate Java trace publication")
		}
		r.Child.Trace, err = verifyJavaTrace(ctx, p, pending, filepath.Join(o.out, "child", "trace.json"), nil)
		if err != nil {
			return fmt.Errorf("child trace: %w", err)
		}
	}

	// Commit to every sealed file before publication.
	for _, pair := range copies {
		sum, err := pair.tree.checksum(ctx)
		if err != nil {
			return err
		}
		pair.stage.Database = &sum
	}
	for _, tree := range []*coldTree{src, parent, child} {
		if err = tree.walk(ctx, nil); err != nil {
			return err
		}
	}
	if r.Child.Trace != nil {
		if _, err := readTrace(ctx, filepath.Join(o.out, "child", "trace.json"), r.Child.Trace); err != nil {
			return err
		}
	}
	if o.selected != nil {
		if err := o.review.recheck(ctx, o.selected); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.Status = "FROZEN"
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(pending, "manifest.json"), append(b, '\n'), 0400); err != nil {
		return err
	}
	if err = os.Chmod(pending, 0500); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return os.Rename(pending, filepath.Join(o.out, "frozen"))
}

func (o captureRun) freeze(ctx context.Context, from *coldTree, name string, p *plan, base []byte, start, want checkpoint.Anchor, result *stage) error {
	dir := filepath.Join(o.out, name)
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	db := filepath.Join(dir, "database")
	if err := from.clone(ctx, db); err != nil {
		return err
	}
	if result.Launch {
		// The source batch was already verified against the physical
		// stores. Do not ask Java to reapply it on the writable copy.
		if from.files[filepath.Join(from.dir, "tmp")] != nil {
			if err := os.Rename(filepath.Join(db, "tmp"), filepath.Join(dir, "input-tmp")); err != nil {
				return err
			}
		}
		if err := o.verifyCopy(db, start); err != nil {
			return fmt.Errorf("verify starting copy: %w", err)
		}
		conf := filepath.Join(dir, "capture.conf")
		if err := os.WriteFile(conf, configFor(base, want.Number), 0400); err != nil {
			return err
		}
		if err := checkFile(o.jar, p.JarSHA); err != nil {
			return err
		}
		args := []string{"-jar", o.jar, "-c", conf, "-d", dir}
		if name == "child" && p.TraceRevision != "" {
			args = append([]string{"-Dgotron.trace.block=" + want.ID}, args...)
		}
		if err := o.runJava(ctx, p, dir, "java.log", result, args...); err != nil {
			return err
		}
	}

	// Only after Wait and successful exit. Re-acquire the locks on the
	// writable copy, and inspect what actually reached disk, not the logs.
	tree, err := lockTree(ctx, db)
	if err != nil {
		return err
	}
	defer tree.close()
	tip, err := checkpoint.InspectLevelDB(db)
	if err != nil {
		return err
	}
	if tip.Anchor != want {
		return fmt.Errorf("wrong persisted tip: got %+v want %+v", tip.Anchor, want)
	}
	if want.Number == start.Number+1 && tip.ParentID != start.ID {
		return fmt.Errorf("native parent link differs: got %s want %s", tip.ParentID, start.ID)
	}
	if err := tree.seal(ctx); err != nil {
		return err
	}
	tmp := filepath.Join(db, "tmp")
	if tree.files[tmp] != nil {
		if err := moveAndSeal(tmp, filepath.Join(dir, "verified-tmp")); err != nil {
			return err
		}
	}
	result.Tip = &tip
	return moveAndSeal(db, filepath.Join(o.out, ".pending", name))
}
