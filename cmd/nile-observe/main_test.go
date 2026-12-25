package main

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"
)

func TestCLIUsage(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		exit int
	}{
		{"none", nil, 2},
		{"missing-filename", []string{"--replay"}, 2},
		{"mutually-exclusive", []string{"--live", "--replay", "rec.json"}, 2},
		{"flag-is-not-filename", []string{"--replay", "--live"}, 2},
		{"missing-recording", []string{"--replay", "missing/nile-observation.json"}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var b bytes.Buffer
			if code := run(c.args, &b); code != c.exit {
				t.Fatalf("exit %d, want %d", code, c.exit)
			}
			d := json.NewDecoder(&b)
			var m map[string]string
			if err := d.Decode(&m); err != nil || len(m) != 1 || m["error"] == "" {
				t.Fatalf("error JSON: %v, %v", m, err)
			}
			if _, err := d.Token(); err != io.EOF {
				t.Fatal("extra output")
			}
		})
	}
}
