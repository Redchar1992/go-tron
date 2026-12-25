package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestNextCLIUsageAndRedaction74(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		exit int
		want string
	}{
		{"alone", []string{"--next", "later"}, 2, "choose exactly one"},
		{"missing-file-arg", []string{"--replay", "earlier", "--next"}, 2, "choose exactly one"},
		{"empty", []string{"--replay", "earlier", "--next", ""}, 2, "choose exactly one"},
		{"flag-as-file", []string{"--replay", "earlier", "--next", "--live"}, 2, "choose exactly one"},
		{"next-before-replay", []string{"--next", "later", "--replay", "earlier"}, 2, "choose exactly one"},
		{"with-gap", []string{"--replay", "earlier", "--next", "later", "--gap", "supplement"}, 2, "choose exactly one"},
		{"with-live", []string{"--live", "--replay", "earlier", "--next", "later"}, 2, "choose exactly one"},
		{"with-record", []string{"--record-headers", "--replay", "earlier", "--next", "later"}, 2, "choose exactly one"},
		{"duplicate", []string{"--replay", "earlier", "--next", "later", "--next", "later"}, 2, "choose exactly one"},
		{"output-file", []string{"--replay", "earlier", "--next", "later", "out.json"}, 2, "choose exactly one"},
		{"earlier-unreadable", []string{"--replay", "missing-74-private/earlier", "--next", "later"}, 1, "earlier recording:"},
		{"later-unreadable", []string{"--replay", "main.go", "--next", "missing-74-private/later"}, 1, "later recording:"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			var fields map[string]string
			exit := runOffline65(t, c.args, &out)
			if exit != c.exit || json.Unmarshal(out.Bytes(), &fields) != nil || len(fields) != 1 ||
				!strings.HasPrefix(fields["error"], c.want) || strings.Contains(out.String(), "missing-74-private") {
				t.Fatalf("exit=%d out=%s; want one redacted error with prefix %q and exit %d", exit, out.String(), c.want, c.exit)
			}
			t.Logf("exit=%d error=%q", exit, fields["error"])
		})
	}
}
