package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

const maxPinnedFile = 256 << 20

// The caller supplies a regular read-only descriptor for one granted inode.
// The +1 byte detects growth/trailing data as well as same-length substitution.
func checkExactBytes(in io.Reader, size int64, pin string) error {
	if size < 0 || size > maxPinnedFile || !hexPin.MatchString(pin) {
		return errors.New("file size or independent digest missing/out of scope")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(in, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != pin {
		return errors.New("pinned file size/SHA-256 changed")
	}
	return nil
}
