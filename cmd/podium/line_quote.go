package main

import (
	"fmt"

	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/manifest"
)

// The line helpers of this package follow different rules: manifest.QuoteForLine
// writes artifact IDs and the messages beside them under §4.2, oneLine writes
// the attest commands' messages under their own escape, and escapeLine writes
// layer IDs under §4.7.11 Reported strings, so the served-from line of a sync
// quotes its artifact ID with the first and its layer IDs with the last.

// diagnosticLine is the text line of one lint diagnostic,
// `[<severity>] <artifact-id>: <message> (<rule-code>)`, with the ID and the
// message quoted under §4.2: an accepted ID can hold a format character such
// as U+202E, and a message can quote a segment of it or name other IDs.
// podium lint and podium overlap, which prints in the lint format, share it.
//
// Spec: §4.2 (Artifact IDs in command output), §7.3.1 (`podium lint` output)
func diagnosticLine(d lint.Diagnostic) string {
	if d.ArtifactID != "" {
		return fmt.Sprintf("[%s] %s: %s (%s)", d.Severity, manifest.QuoteForLine(d.ArtifactID), manifest.QuoteForLine(d.Message), d.Code)
	}
	return fmt.Sprintf("[%s] %s (%s)", d.Severity, manifest.QuoteForLine(d.Message), d.Code)
}
