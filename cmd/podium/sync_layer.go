package main

import (
	"fmt"
	"io"
	"os"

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
//
// Spec: §7.5
func reportLayerChanges(w io.Writer, changes []sync.LayerChange) {
	for _, c := range changes {
		_, _ = fmt.Fprintln(w, c.String())
	}
}

// overrideToken is the caller credential of the re-materialization an
// override runs: the read CLI credential of a server-source registry, and
// none for a filesystem source or a dry run, which sends no request.
//
// Spec: §7.5.5, §6.3.2
func overrideToken(registryPath string, dryRun bool) string {
	if dryRun || !sync.IsServerSource(registryPath) {
		return ""
	}
	return readCLIToken(registryPath)
}
