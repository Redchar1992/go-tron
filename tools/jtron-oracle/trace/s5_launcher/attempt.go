package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// First-failure/transport diagnostics only, not a v2 launch/guard publisher.
// Caller must supply a new leaf below a trusted private parent.
type attempt struct{ root *os.Root }

func newAttempt(abs string) (*attempt, error) {
	if !filepath.IsAbs(abs) || filepath.Clean(abs) != abs {
		return nil, errors.New("attempt output not a canonical absolute path")
	}
	p, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil || p != filepath.Dir(abs) {
		return nil, errors.New("attempt parent absent or aliased")
	}
	if err := os.Mkdir(abs, 0700); err != nil { // EEXIST is terminal, never reopen
		return nil, err
	}
	r, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	return &attempt{root: r}, nil
}

func (a *attempt) close() error { return a.root.Close() }

func (a *attempt) record(e event) error {
	if e.role != control && e.role != instrumented {
		return errors.New("unknown attempt role")
	}
	var rawCode *int
	var waitPID int
	var claimedReaped bool
	var waitFault bool
	var out, stderr []byte
	if e.exit != nil {
		if e.exit.reaped || e.exit.pid > 0 {
			rawCode = &e.exit.code
		}
		waitPID, claimedReaped = e.exit.pid, e.exit.reaped
		waitFault = e.exit.waitFault
		out, stderr = e.exit.stdout, e.exit.stderr
	}
	// Never persist more than the pipe budgets even on an adapter failure.
	if len(out) > maxJSON {
		out = out[:maxJSON]
	}
	if len(stderr) > maxGuard {
		stderr = stderr[:maxGuard]
	}
	report := struct {
		Scope         string `json:"scope"`
		Role          string `json:"role"`
		Stage         string `json:"stage"`
		Error         string `json:"firstError,omitempty"`
		CleanupError  string `json:"cleanupError,omitempty"`
		Reap          string `json:"originalReap"`
		StartedPID    int    `json:"startedPID,omitempty"`
		ReportedPID   int    `json:"reportedWaitPID,omitempty"`
		ClaimedReaped bool   `json:"reportedReaped"`
		WaitFault     bool   `json:"reportedWaitFault,omitempty"`
		Code          *int   `json:"rawExit,omitempty"`
		Out           []byte `json:"stdoutBase64,omitempty"`
		Err           []byte `json:"stderrBase64,omitempty"`
	}{Scope: "G14 transport diagnostic only", Role: e.role, Stage: e.stage, Reap: e.reap,
		StartedPID: e.startPID, ReportedPID: waitPID, ClaimedReaped: claimedReaped,
		WaitFault: waitFault, Code: rawCode, Out: out, Err: stderr}
	if e.err != nil {
		report.Error = e.err.Error()
	}
	if e.cleanupErr != nil {
		report.CleanupError = e.cleanupErr.Error()
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	f, err := a.root.OpenFile(e.role+".diagnostic.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	n, err := f.Write(raw)
	if err == nil && n != len(raw) {
		err = io.ErrShortWrite
	}
	return errors.Join(err, f.Close())
}
