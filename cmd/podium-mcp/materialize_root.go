package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// materializeRootNone is the PODIUM_MATERIALIZE_ROOT value that selects
// content-only loads. Only the exact value matches, so a directory named
// none is written ./none.
//
// Spec: §6.2
const materializeRootNone = "none"

// materializeRootEnvSource names the variable as the source of the root in a
// refusal. The flag and the configuration-file key name themselves through
// the source applyFlagsAndConfig records.
const materializeRootEnvSource = "PODIUM_MATERIALIZE_ROOT"

// materializeRootUpgradeNotes is the published upgrade note that tells an
// operator whose host configuration predates the requirement how to set the
// variable. The refusal names it so the message alone is enough to fix the
// configuration.
const materializeRootUpgradeNotes = "https://lennylabs.github.io/podium/deployment/operations/upgrade-notes#required-materialization-root-of-podium-mcp"

// errMaterializeRootUnset is the startup refusal for a root that the
// variable, the flag, and the configuration-file key all leave unset or
// empty. The message says the variable is required, gives both forms with an
// example of each, and points to the upgrade notes, because the requirement
// breaks host configurations written before it. The first line names every
// source, because an empty flag or key counts as unset and loadConfig reaches
// this refusal only when none of them holds a value.
//
// Spec: §6.2, §6.9
var errMaterializeRootUnset = errors.New("config.invalid: PODIUM_MATERIALIZE_ROOT is required, and the variable, the --materialize-root flag, and the materialize-root configuration-file key are all unset or empty.\n" +
	"  For a harness with a project-level surface, set it to the project directory:\n" +
	"    PODIUM_MATERIALIZE_ROOT=/path/to/project, or PODIUM_MATERIALIZE_ROOT=. when the host starts the server in the project directory.\n" +
	"  For content-only loads that write no file to a destination, for example on Claude Desktop, set it to none:\n" +
	"    PODIUM_MATERIALIZE_ROOT=none\n" +
	"  The --materialize-root flag and the materialize-root configuration-file key take the same values.\n" +
	"  See " + materializeRootUpgradeNotes)

// resolveMaterializeRoot resolves the configured materialization root at the
// start. An empty value refuses the start with errMaterializeRootUnset. The
// value none returns an empty root, under which a load writes no file to a
// destination. A value with leading or trailing whitespace, and a miscased
// none such as NONE, refuse the start: each is almost always a typing error
// that would otherwise turn content-only loads into writes to a directory of
// that name. Any other value is a directory path, and a relative one
// resolves against the working directory of the process, so every load of
// the process writes under one absolute root and every materialized_at entry
// is absolute. source names the setting that supplied raw, so a refusal
// points the operator at the variable, the flag, or the configuration-file
// key that holds the value.
//
// Spec: §6.2, §6.6
func resolveMaterializeRoot(raw, source string) (string, error) {
	switch {
	case raw == "":
		return "", errMaterializeRootUnset
	case raw == materializeRootNone:
		return "", nil
	case strings.TrimSpace(raw) != raw:
		return "", fmt.Errorf("config.invalid: %s %q has leading or trailing whitespace; remove it, or write none for content-only loads", source, raw)
	case strings.EqualFold(raw, materializeRootNone):
		return "", fmt.Errorf("config.invalid: %s %q is not none; write none in lowercase for content-only loads, or ./%s for a directory of that name", source, raw, raw)
	}
	abs, err := filepath.Abs(raw)
	// filepath.Abs fails only when the working directory cannot be read,
	// such as after it was removed, which no unit test can arrange portably.
	if err != nil {
		return "", fmt.Errorf("config.invalid: %s %q: resolve against the working directory: %w", source, raw, err)
	}
	return abs, nil
}
