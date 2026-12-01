package serverboot

import (
	"fmt"
	"strconv"
)

// fileBackedIntEnvs are the integer settings that both a variable and a
// registry.yaml key set. A variable that holds a value wins over the file
// key, so a value that is not an integer of 0 or more would otherwise
// replace the file key with the setting's default without a word.
//
// Spec: §13.12
var fileBackedIntEnvs = []string{
	"PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS",
	"PODIUM_READONLY_PROBE_FAILURES",
	"PODIUM_READONLY_PROBE_INTERVAL",
	"PODIUM_PRESIGN_TTL_SECONDS",
}

// intEnvError is the config.invalid refusal of an integer setting's
// variable whose value is not an integer of 0 or more, or nil. The value is
// parsed as written, as envInt parses it.
//
// Spec: §13.12
func intEnvError(name string) error {
	raw := envValue(name)
	if raw == "" {
		return nil
	}
	if n, err := strconv.Atoi(raw); err != nil || n < 0 {
		return fmt.Errorf("config.invalid: %s must be an integer of 0 or more, got %q", name, raw)
	}
	return nil
}

// intEnvErrors are the refusals of every file-backed integer setting, in the
// order of fileBackedIntEnvs.
func intEnvErrors() []error {
	var errs []error
	for _, name := range fileBackedIntEnvs {
		if err := intEnvError(name); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// intDisplay is the value `podium config show --server` prints for an
// integer setting: the value in effect, or the value as set marked invalid
// when the registry refuses to start with it.
func intDisplay(name, effective string) string {
	if intEnvError(name) != nil {
		return envValue(name) + " (invalid)"
	}
	return effective
}
