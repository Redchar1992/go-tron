//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/tools/jtron-oracle/trace"
)

// parsePlan has already checked the revision and hook as a pair. Untraced
// captures remain possible, but cannot supply transaction evidence.
func (p *plan) checkTraceVersion(version int32) error {
	if p.TraceRevision == "" {
		return nil
	}
	if err := trace.CheckBlockVersion(p.TraceRevision, version); err != nil {
		return fmt.Errorf("child #%d: %w", p.Child.Number, err)
	}
	return nil
}

func readTrace(ctx context.Context, path string, expected *trace.Summary) ([]byte, error) {
	raw, err := readSealed(ctx, path, "trace", trace.MaxBytes)
	if err != nil {
		return nil, err
	}
	if expected != nil && digest(raw) != expected.SHA256 {
		return nil, errors.New("Java trace size or SHA-256 mismatch")
	}
	return raw, nil
}

func readSealed(ctx context.Context, path, label string, limit int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0222 != 0 || st.Sys().(*syscall.Stat_t).Nlink != 1 ||
		st.Size() == 0 || st.Size() > limit {
		return nil, fmt.Errorf("expected a nonempty sealed regular %s file (limit %d bytes): %s", label, limit, path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(st, current) {
		return nil, fmt.Errorf("sealed file changed: %s", path)
	}
	raw, err := io.ReadAll(io.LimitReader(cancellableReader{ctx, f}, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != st.Size() {
		return nil, fmt.Errorf("sealed file size changed: %s", path)
	}
	return raw, nil
}

// The two cold trees are locked by the caller. Open separate readers so
// storage/metadata checks cannot change the admission-only probe read sets.
func verifyJavaTrace(ctx context.Context, p *plan, dir, path string, expected *trace.Summary) (summary *trace.Summary, err error) {
	raw, err := readTrace(ctx, path, expected)
	if err != nil {
		return nil, err
	}
	parent, err := checkpoint.Open(filepath.Join(dir, "parent"), p.Parent)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	child, err := checkpoint.Open(filepath.Join(dir, "child"), p.Child)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, child.Close()) }()
	b, err := child.TipBlock()
	if err != nil {
		return nil, err
	}
	summary, err = trace.Verify(ctx, raw, p.TraceRevision, p.TraceHookSHA, b, parent, child)
	if err != nil {
		return nil, err
	}
	if expected != nil && *summary != *expected {
		return nil, fmt.Errorf("Java trace summary differs from manifest for %s", p.Child.ID)
	}
	return summary, nil
}
