//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// A dedicated, offline backup is required. These are additional interlocks,
// not a mechanism for taking snapshots of a running node.
type coldTree struct {
	dir   string
	files map[string]fs.FileInfo
	locks []*os.File
}

func (t *coldTree) close() {
	for _, f := range t.locks {
		_ = f.Close()
	}
}

func lockTree(ctx context.Context, dir string) (*coldTree, error) {
	t := &coldTree{dir: dir, files: make(map[string]fs.FileInfo)}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := entry.Info()
		if err != nil {
			return err
		}
		t.files[path] = st
		if st.IsDir() {
			return nil
		}
		if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
			return fmt.Errorf("refusing link or special file: %s", path)
		}
		if entry.Name() != "LOCK" {
			return nil
		}
		if st.Size() != 0 {
			return fmt.Errorf("unexpected nonempty LevelDB LOCK: %s", path)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		t.locks = append(t.locks, f)
		// Native LevelDB/Java NIO use POSIX record locks; Go uses flock.
		err = syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &syscall.Flock_t{Type: syscall.F_RDLCK})
		if err == nil {
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		}
		if err != nil {
			return fmt.Errorf("cannot lock offline store %s: %w", path, err)
		}
		return nil
	})
	if err != nil {
		t.close()
		return nil, err
	}
	return t, nil
}

// Re-enumerate, including tables not opened by tip inspection and new LOCKs
// on exports that originally omitted them.
func (t *coldTree) walk(ctx context.Context, visit func(string, fs.FileInfo) error) error {
	seen := 0
	err := filepath.WalkDir(t.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		now, err := entry.Info()
		if err != nil {
			return err
		}
		old := t.files[path]
		if old == nil || !os.SameFile(old, now) || old.Mode() != now.Mode() ||
			(!now.IsDir() && now.Sys().(*syscall.Stat_t).Nlink != 1) ||
			old.Size() != now.Size() || !old.ModTime().Equal(now.ModTime()) {
			return fmt.Errorf("offline database changed at %s", path)
		}
		seen++
		if visit != nil {
			return visit(path, now)
		}
		return nil
	})
	if err == nil && seen != len(t.files) {
		return errors.New("offline database lost files")
	}
	return err
}

func (t *coldTree) clone(ctx context.Context, dst string) error {
	err := t.walk(ctx, func(path string, st fs.FileInfo) error {
		rel, err := filepath.Rel(t.dir, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if st.IsDir() {
			return os.Mkdir(to, 0700)
		}
		out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		// Do not open+close a second descriptor for LOCK: on POSIX that
		// would drop the process's record lock on the original inode.
		if st.Name() == "LOCK" {
			return out.Close()
		}
		in, err := os.Open(path)
		if err != nil {
			_ = out.Close()
			return err
		}
		n, err := io.Copy(out, in)
		err = errors.Join(err, in.Close(), out.Close())
		if err == nil && n != st.Size() {
			return fmt.Errorf("incomplete database copy: %s", path)
		}
		return err
	})
	if err != nil {
		return err
	}
	return t.walk(ctx, nil)
}

// Only called on the tool's own private copy, never on the operator's input.
func (t *coldTree) seal(ctx context.Context) error {
	return t.walk(ctx, func(path string, st fs.FileInfo) error {
		if path == t.dir || path == filepath.Join(t.dir, "tmp") {
			// A cross-directory rename needs write access to update "..".
			return nil
		}
		if st.IsDir() {
			return os.Chmod(path, 0500)
		}
		return os.Chmod(path, 0400)
	})
}

func moveAndSeal(src, dst string) error {
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	return os.Chmod(dst, 0500)
}
