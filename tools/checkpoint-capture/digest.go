//go:build linux || darwin

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// This commits to the physical database, not the logical state or just the
// rows touched by the probe. Compaction intentionally changes the digest.
type databaseDigest struct {
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type cancellableReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancellableReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// WalkDir gives a stable lexical preorder. Frame each relative path by
// length; include directories (even empty ones), file sizes and raw digests.
// Permissions are checked but OS-specific inode numbers and dates are not
// part of the portable hash.
func (t *coldTree) checksum(ctx context.Context) (databaseDigest, error) {
	var result databaseDigest
	h := sha256.New()
	io.WriteString(h, "go-tron/frozen-leveldb/v1\n")
	buf := make([]byte, 256<<10)
	err := t.walk(ctx, func(path string, st fs.FileInfo) error {
		if st.Mode().Perm()&0222 != 0 {
			return fmt.Errorf("writable frozen entry: %s", path)
		}
		rel, err := filepath.Rel(t.dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if st.IsDir() {
			fmt.Fprintf(h, "D%d:%s", len(rel), rel)
			return nil
		}
		fh := sha256.New()
		// lockTree already required empty LOCK files. Never open a
		// second descriptor and drop a POSIX record lock on close.
		if st.Name() != "LOCK" {
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			n, err := io.CopyBuffer(fh, cancellableReader{ctx, f}, buf)
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			if n != st.Size() {
				return fmt.Errorf("file size changed during checksum: %s", path)
			}
		}
		fmt.Fprintf(h, "F%d:%s:%d:", len(rel), rel, st.Size())
		h.Write(fh.Sum(nil))
		result.Files++
		result.Bytes += st.Size()
		return nil
	})
	if err != nil {
		return databaseDigest{}, err
	}
	result.SHA256 = hex.EncodeToString(h.Sum(nil))
	return result, nil
}
