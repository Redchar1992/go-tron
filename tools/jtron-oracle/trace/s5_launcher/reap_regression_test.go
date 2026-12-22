package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Run this unchanged on the G13 supervisor and on the repaired supervisor.
// These are model calls, not observations of OS child exit or residual processes.
func TestG14SupervisorBaseline(t *testing.T) {
	for _, tc := range []struct {
		name, alter, first string
		abort              bool
	}{
		{"normal", "", "", false},
		{"wrong-fact-pid", "wrong-fact-pid", "role/PID/UID/clock mismatch", true},
		{"peer-missing", "peer-missing", "errno=2", true},
		{"read-allowed", "read-allowed", "errno=0", true},
		{"cut-output", "cut-output", "probe output incomplete", false},
		{"wrong-exit-pid", "wrong-exit-pid", "wrong PID", true},
		{"timeout", "timeout", "deadline exceeded", true},
		{"control-exit", "control-exit", "raw exit 7", false},
		{"cleanup-failed", "read-allowed", "cleanup not confirmed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &model{a: modeledInputs(), alter: tc.alter}
			if tc.name == "cleanup-failed" {
				m.closureErr = errors.New("original handle not yet reaped")
			}
			deadline := time.Second
			if tc.alter == "timeout" {
				deadline = 10 * time.Millisecond
			}
			err := runPair(context.Background(), m.config(deadline))
			aborts := 0
			for _, c := range m.trace {
				if c == "abort/reap:control" {
					aborts++
				}
			}
			t.Logf("model only: error=%v original-abort/reap=%d calls=%v", err, aborts, m.trace)
			if tc.first == "" {
				if err != nil || aborts != 0 || !slices.Contains(m.trace, "wait/reap:instrumented") {
					t.Fatal("normal case did not finish both roles")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.first) || slices.Contains(m.trace, "start:instrumented") {
				t.Fatalf("first error or blocked successor lost: %v", err)
			}
			if (aborts == 1) != tc.abort || aborts > 1 {
				t.Fatalf("original handle abort/reap calls = %d; want exactly one=%t", aborts, tc.abort)
			}
		})
	}
}
