package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
)

// outputCmd dispatches podium output subcommands.
func outputCmd(args []string) int {
	if len(args) == 0 || args[0] != "release" {
		fmt.Fprintln(os.Stderr, "usage: podium output release <id> --target <dir>")
		return 2
	}
	return outputReleaseCmd(args[1:], os.Getenv, os.Stdout, os.Stderr)
}

// outputReleaseCmd is podium output release <id> --target <dir>: it removes
// every unit of the ID from the output record of the destination, reserved
// or present, and deletes the output of that ID that is still there, under
// the conditions of the stale-file cleanup. It exits 0 when it released the
// ID, 1 when the record does not list it or an output could not be removed,
// and 2 on a usage error, a PODIUM_LOCK_STALE_AFTER that is not valid, an
// output record that cannot be read, and a lock that outlasts the wait.
//
// Spec: §6.6.2 (Release)
func outputReleaseCmd(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	staleAfter, err := materialize.ReadLockStaleAfter(getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	fs := flag.NewFlagSet("output release", flag.ContinueOnError)
	fs.SetOutput(stderr)
	target := fs.String("target", "", "destination directory whose output record holds the ID (required)")
	var id string
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	}
	if id == "" || *target == "" || fs.NArg() > 1 || (fs.NArg() == 1 && id != fs.Arg(0)) {
		_, _ = fmt.Fprintln(stderr, "usage: podium output release <id> --target <dir>")
		return 2
	}
	// Abs fails only when the working directory cannot be determined.
	abs, err := filepath.Abs(*target)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*staleAfter)
	defer cancel()
	failed, invalid, found, err := materialize.ReleaseOutput(ctx, abs, id, staleAfter)
	for _, u := range invalid {
		_, _ = fmt.Fprintf(stderr, "warning: %s (constraint %s): the output record lists %q under %q, which breaks the rule for recorded paths; nothing is removed there\n",
			attest.CodeOutputConflict, attest.ConstraintRecordedPath, u.Path, u.ID)
	}
	for _, f := range failed {
		_, _ = fmt.Fprintf(stderr, "warning: %s (constraint %s): left in place: %v\n", attest.CodeOutputConflict, attest.ConstraintRecordedPath, f)
	}
	switch {
	// A lost lock needs another consumer to take it during the release,
	// a race that no test arranges deterministically.
	case errors.Is(err, materialize.ErrLockLost):
		_, _ = fmt.Fprintf(stderr, "error: %s (constraint %s): %v\n", attest.CodeOutputConflict, attest.ConstraintRecord, err)
		return 1
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "error: %s (constraint %s): %v\n", attest.CodeOutputConflict, attest.ConstraintRecord, err)
		return 2
	case !found:
		_, _ = fmt.Fprintf(stderr, "error: the output record of %s lists no unit of %s\n", abs, id)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "released %s at %s\n", id, abs)
	if len(failed) > 0 {
		return 1
	}
	return 0
}
