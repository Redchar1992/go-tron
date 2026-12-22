package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

const releasePrefix = "G13-RELEASE-V1 "
const releaseLen = len(releasePrefix) + 64 + 1 + 64 + 1

func readReleaseHeader(in io.Reader) (string, string, error) {
	var fixed [releaseLen]byte
	if _, err := io.ReadFull(in, fixed[:]); err != nil {
		return "", "", fmt.Errorf("release header: %w", err)
	}
	r := string(fixed[:])
	req := r[len(releasePrefix) : len(releasePrefix)+64]
	guard := r[len(releasePrefix)+65 : releaseLen-1]
	if r[:len(releasePrefix)] != releasePrefix || r[len(releasePrefix)+64] != ' ' ||
		r[releaseLen-1] != '\n' || !hexPin.MatchString(req) || !hexPin.MatchString(guard) {
		return "", "", errors.New("malformed release header")
	}
	return req, guard, nil
}

// The worker consumes exactly the fixed header above, then execs in place.
// G12 inherits the underlying stdin and consumes the untouched request + LF +
// raw proof bytes up to EOF. Nothing in the child supplies the expected pins.
func writeRelease(in io.WriteCloser, f requestFrame) (err error) {
	return writeReleaseAtEOF(in, f, nil)
}

func writeReleaseAtEOF(in io.WriteCloser, f requestFrame, beforeEOF func()) (err error) {
	defer func() {
		if e := in.Close(); err == nil {
			err = e
		}
	}()
	end := bytes.Index(f.Bytes, []byte("\n\n"))
	if end <= 0 || end+1 > maxRequest || len(f.Bytes)-end-2 <= 0 ||
		len(f.Bytes)-end-2 > maxGuard || sha(f.Bytes[:end+1]) != f.RequestSHA ||
		sha(f.Bytes[end+2:]) != f.GuardSHA {
		return errors.New("release frame changed or incomplete")
	}
	header := []byte(releasePrefix + f.RequestSHA + " " + f.GuardSHA + "\n")
	for _, b := range [][]byte{header, f.Bytes} {
		n, err := in.Write(b)
		if err != nil {
			return err
		}
		if n != len(b) {
			return io.ErrShortWrite
		}
	}
	if beforeEOF != nil {
		beforeEOF()
	}
	return nil // deferred close preserves close errors; Java needs EOF
}

// Low-level bounded line decoder. The session additionally requires EOF on
// the dedicated facts descriptor after this one line. It never reads facts
// from either Java pipe.
func readFacts(out *bufio.Reader) (rawDenials, []byte, error) {
	var v rawDenials
	line, err := out.ReadSlice('\n')
	if err != nil || len(line) > maxGuard {
		return v, nil, errors.New("missing, overlong or truncated kernel fact line")
	}
	raw := bytes.Clone(line)
	if err := strictJSON(raw, &v); err != nil {
		return v, raw, err
	}
	return v, raw, nil
}

type v2Launch struct {
	binding
	Schema    string `json:"schema"`
	PID       int    `json:"pid"`
	Start     int64  `json:"startNs"`
	End       int64  `json:"exitNs"`
	Before    string `json:"beforeLookupSHA256"`
	After     string `json:"afterArchiveSHA256"`
	Code      int    `json:"exitCode"`
	StdoutSHA string `json:"stdoutSHA256"`
	StderrSHA string `json:"stderrSHA256"`
}
