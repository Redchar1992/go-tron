package main

import (
	"encoding/json"
	"io"
)

const windowPairSyntax = "--replay-window EARLIER_WINDOW --next-window LATER_WINDOW --expect-sha256 EARLIER_SHA LATER_SHA"

const windowHeaderRangeSyntax = "--replay-window WINDOW --compare-header-range HEADER HEADER [HEADER ...] --expect-sha256 WINDOW_SHA HEADER_SHA HEADER_SHA [HEADER_SHA ...]"

type observeHelpCommand struct {
	Syntax      string `json:"syntax"`
	Network     bool   `json:"network"`
	Description string `json:"description"`
}

func writeObserveHelp(out io.Writer) int {
	doc := struct {
		Schema    string               `json:"schema"`
		Mode      string               `json:"mode"`
		Program   string               `json:"program"`
		Ready     bool                 `json:"ready"`
		Commands  []observeHelpCommand `json:"commands"`
		Inputs    map[string]string    `json:"inputs"`
		ExitCodes map[string]string    `json:"exit_codes"`
		Notes     []string             `json:"notes"`
	}{
		Schema: "gotron.nile.help.v1", Mode: "help", Program: "nile-observe", Ready: false,
		Commands: []observeHelpCommand{
			{"--help", false, "Print this usage document. Use it by itself."},
			{"--replay RECORDING", false, "Recompute an observation from one six-read capture."},
			{"--replay RECORDING --gap HEIGHT", false, "Verify a later two-source supplement for exactly one missing height in that capture."},
			{"--replay EARLIER --next LATER", false, "Compare two captures without filling the gap."},
			{"--replay EARLIER --next LATER --bridge [HEIGHT ...]", false, "Verify up to 16 historical links across the common points, with 0 to 15 supplements in height order as required."},
			{"--replay-window WINDOW", false, "Recompute the bridge from a recorded window; the embedded verification is checked, not trusted."},
			{windowPairSyntax, false, "Replay two chronologically ordered windows and distinguish gaps in dual-source evidence, single-source heads and unseen heights."},
			{"--replay-window WINDOW --compare-header HEADER", false, "Compare a native header with the before or after two-source common point."},
			{windowHeaderRangeSyntax, false, "Compare all 2 to 5 native headers in ascending height order, including both common points and every supplement; distinct original-byte pins are required, window first then each header."},
			{"--replay-window WINDOW --compare-block BLOCK", false, "Also verify the full ordered transaction root and within-block raw transaction ID uniqueness."},
			{"--live", true, "Observe external headers using the fixed public sources."},
			{"--live --record-headers", true, "Capture the six reads for later replay."},
			{"--record-headers --live", true, "Equivalent to --live --record-headers."},
			{"--live --record-gap RECORDING", true, "Record a two-source supplement for a capture with exactly one missing height."},
			{"--live --record-bridge EARLIER LATER", true, "Record the needed intermediate heights for a bridge of up to four links."},
			{"--live --record-window", true, "Capture two batches and any needed supplements as one window."},
		},
		Inputs: map[string]string{
			"RECORDING":      "nile-headers.v1 six-read JSON capture",
			"EARLIER":        "earlier nile-headers.v1 six-read JSON capture",
			"LATER":          "later nile-headers.v1 six-read JSON capture",
			"HEIGHT":         "nile-height.v1 JSON supplement for one height",
			"WINDOW":         "gotron.nile.recorded_window.v1 JSON archive",
			"EARLIER_WINDOW": "earlier gotron.nile.recorded_window.v1 JSON archive",
			"LATER_WINDOW":   "later gotron.nile.recorded_window.v1 JSON archive",
			"EARLIER_SHA":    "64-character lowercase hex SHA-256 of the earlier original window bytes",
			"LATER_SHA":      "64-character lowercase hex SHA-256 of the later original window bytes",
			"WINDOW_SHA":     "64-character lowercase hex SHA-256 of the original window bytes",
			"HEADER_SHA":     "64-character lowercase hex SHA-256 of each original header's bytes, in candidate order",
			"HEADER":         "canonical binary core.BlockHeaderRaw, at most 4096 bytes",
			"BLOCK":          "unframed native binary core.Block, at most 2001000 bytes",
		},
		ExitCodes: map[string]string{
			"0": "The selected mode completed. Inspect its document; this does not imply readiness.",
			"1": "Read, validation, operation, or output write failed. Keep the originals and retry with corrected input or output.",
			"2": "Missing, extra, or conflicting arguments. No mode was run.",
		},
		Notes: []string{
			"This is help, not an observation. It does not read files or contact sources.",
			"network=true means that explicitly selected mode may contact the fixed public sources. Offline file arguments must be readable local regular files, not URLs or stdin.",
			"Window replay may end with --expect-sha256 W; both single-candidate comparison forms may end with --expect-sha256 W C. Supply exactly one 64-character lowercase hex digest per file, in window then candidate order, without repeats.",
			"Expected digests check the original bytes read in this invocation, including whitespace. Obtain them through an independent trusted channel; a digest match does not authenticate the source.",
			"Window pairs require both distinct digests in file order. The later window must start after the earlier window, including its last supplement, finishes. A parent reference is not a complete observed head. No gap is filled and no cross-window continuity, execution, sync or finality is established. ready=false.",
			"Single-candidate comparisons use only the before and after common points. In a complete header range, intermediate matches are supplements, not common points; higher single-source heads do not belong in the range.",
			"Header and block matches are historical consistency checks, not proof of origin, signature validity, execution, node sync, or finality. ready=false.",
			"On nonzero exit, do not treat the output, including any short write, as a completed result.",
		},
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return 1
	}
	return writeDocument(out, append(data, '\n'))
}
