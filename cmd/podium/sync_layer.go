package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/lennylabs/podium/pkg/manifest"

	"github.com/lennylabs/podium/pkg/sync"
)

// newSyncLayerVerification builds the memoized §4.7.10 layer verification
// resolver a podium sync invocation passes to every pkg/sync call, beside the
// delivery check. startDir is where the defaults.require_layer_verification
// workspace scope is discovered, as for defaults.verify_signatures. Building
// it reads nothing; pkg/sync resolves it before the first request to a server
// source.
//
// Spec: §4.7.10 (Layer verification setting), §7.5
func newSyncLayerVerification(startDir string) sync.LayerVerificationFunc {
	home, _ := os.UserHomeDir()
	return sync.NewLayerVerificationFunc(startDir, home, os.Getenv)
}

// reportLayerChanges writes one line on w for each ID whose record a run took
// from another layer than the target's previous lock records, such as
// `finance/ap/pay-invoice: served from alice-personal (was team-finance)`.
// A layer ID is free-form operator text, so each value is written with its
// control and format characters escaped, as podium artifact show writes
// them, and cannot split or rewrite the line.
//
// Spec: §7.5, §4.7.11 (Reported strings)
func reportLayerChanges(w io.Writer, changes []sync.LayerChange) {
	for _, c := range changes {
		_, _ = fmt.Fprintf(w, "%s: served from %s (was %s)\n", manifest.QuoteForLine(c.ID), escapeLine(c.Layer), escapeLine(c.Previous))
	}
}

// escapeLine is escapeControls for a value printed inside one line: it also
// escapes a line feed and a tab, which escapeControls keeps for a JSON
// document, so a layer ID cannot end the line it is printed on.
//
// Spec: §4.7.11 (Reported strings)
func escapeLine(s string) string {
	return strings.NewReplacer("\n", `\u000a`, "\t", `\u0009`).Replace(string(escapeControls([]byte(s))))
}

// overrideToken is the caller credential of a request an override sends: the
// read CLI credential of a server-source registry, and none for a filesystem
// source. dryRun is set for the apply step of a dry run, which sends no
// request; the effective view that the interactive checklist reads is
// requested under --dry-run as well, so its caller passes false.
//
// Spec: §7.5.5, §6.3.2
func overrideToken(registryPath string, dryRun bool) string {
	if dryRun || !sync.IsServerSource(registryPath) {
		return ""
	}
	return readCLIToken(registryPath)
}
