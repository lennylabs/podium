package main

import (
	"errors"
	"fmt"
	"path/filepath"
)

// materializeRootNone is the PODIUM_MATERIALIZE_ROOT value that selects
// content-only loads. Only the exact value matches, so a directory named
// none is written ./none.
//
// Spec: §6.2
const materializeRootNone = "none"

// materializeRootUpgradeNotes is the published upgrade note that tells an
// operator whose host configuration predates the requirement how to set the
// variable. The refusal names it so the message alone is enough to fix the
// configuration.
const materializeRootUpgradeNotes = "https://lennylabs.github.io/podium/deployment/operations/upgrade-notes#required-materialization-root-of-podium-mcp"

// errMaterializeRootUnset is the startup refusal for an unset or empty
// PODIUM_MATERIALIZE_ROOT. The message says the variable is required, gives
// both forms with an example of each, and points to the upgrade notes,
// because the requirement breaks host configurations written before it.
//
// Spec: §6.2, §6.9
var errMaterializeRootUnset = errors.New("config.invalid: PODIUM_MATERIALIZE_ROOT is required and is not set.\n" +
	"  For a harness with a project-level surface, set it to the project directory:\n" +
	"    PODIUM_MATERIALIZE_ROOT=/path/to/project, or PODIUM_MATERIALIZE_ROOT=. when the host starts the server in the project directory.\n" +
	"  For content-only loads that write no file, for example on Claude Desktop, set it to none:\n" +
	"    PODIUM_MATERIALIZE_ROOT=none\n" +
	"  The --materialize-root flag and the materialize-root configuration-file key take the same values.\n" +
	"  See " + materializeRootUpgradeNotes)

// resolveMaterializeRoot resolves the configured materialization root at the
// start. An empty value refuses the start with errMaterializeRootUnset. The
// value none returns an empty root, under which a load writes nothing. Any
// other value is a directory path, and a relative one resolves against the
// working directory of the process, so every load of the process writes
// under one absolute root and every materialized_at entry is absolute.
//
// Spec: §6.2, §6.6
func resolveMaterializeRoot(raw string) (string, error) {
	switch raw {
	case "":
		return "", errMaterializeRootUnset
	case materializeRootNone:
		return "", nil
	}
	abs, err := filepath.Abs(raw)
	// filepath.Abs fails only when the working directory cannot be read,
	// such as after it was removed, which no unit test can arrange portably.
	if err != nil {
		return "", fmt.Errorf("config.invalid: PODIUM_MATERIALIZE_ROOT %q: resolve against the working directory: %w", raw, err)
	}
	return abs, nil
}
