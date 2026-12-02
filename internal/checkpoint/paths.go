package checkpoint

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ValidateExport refuses writing anywhere beneath either immutable source,
// including through an existing symlink followed by not-yet-created directories.
func ValidateExport(output string, inputs ...string) error {
	if output == "" {
		return nil
	}
	p, e := filepath.Abs(output)
	if e != nil {
		return e
	}
	var tail []string
	for {
		if _, e = os.Lstat(p); e == nil {
			break
		}
		if !errors.Is(e, os.ErrNotExist) {
			return e
		}
		tail = append(tail, filepath.Base(p))
		next := filepath.Dir(p)
		if next == p {
			return e
		}
		p = next
	}
	p, e = filepath.EvalSymlinks(p)
	if e != nil {
		return e
	}
	for i := len(tail) - 1; i >= 0; i-- {
		p = filepath.Join(p, tail[i])
	}
	for _, in := range inputs {
		if in == "" {
			continue
		}
		abs, e := filepath.Abs(in)
		if e != nil {
			return e
		}
		src, e := filepath.EvalSymlinks(abs)
		if e != nil {
			return e
		}
		st, e := os.Stat(src)
		if e != nil {
			return e
		}
		if !st.IsDir() {
			continue
		}
		rel, e := filepath.Rel(src, p)
		if e != nil {
			return e
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("read-set output must be outside immutable checkpoint %s", src)
		}
	}
	return nil
}
