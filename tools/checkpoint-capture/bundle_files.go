//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Redchar1992/go-tron/internal/replay"
)

// File names come exclusively from the rebuild, never from a supplied manifest.
func compareBundle(ctx context.Context, dir string, files map[string][]byte, targetSHA string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != len(files) {
		return errors.New("extra or missing bundle files")
	}
	for _, entry := range entries {
		name := entry.Name()
		want, ok := files[name]
		if !ok {
			return fmt.Errorf("unexpected bundle file: %s", name)
		}
		got, err := readSealed(ctx, filepath.Join(dir, name), "bundle", int64(len(want)))
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("rebuilt bytes differ for %s", name)
		}
	}
	// Exercise the same on-disk loader as preflight, including the gzip
	// companion, storage-only overlay validation and exact G0.5-05 pin.
	if _, _, err := replay.LoadPinnedCheckpoint(filepath.Join(dir, "block.json"), targetSHA); err != nil {
		return err
	}
	return ctx.Err()
}

func writeNew(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	return errors.Join(err, f.Close())
}

// Keep failures private. Never reuse a directory or expose a complete marker
// until every file has been reread and the replay loader accepted this target.
func publishBundle(ctx context.Context, dir string, files map[string][]byte, targetSHA string, marker []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	for name, raw := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeNew(filepath.Join(dir, name), raw); err != nil {
			return err
		}
	}
	if err := compareBundle(ctx, dir, files, targetSHA); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".bundle.pending")
	if err := writeNew(tmp, marker); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "bundle.json")); err != nil {
		return err
	}
	return os.Chmod(dir, 0500)
}
