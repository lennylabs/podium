package serverboot

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/scim"
)

// scimMaxBodyEnv is the §13.12 setting of the SCIM receiver's body limit.
const scimMaxBodyEnv = "PODIUM_SCIM_MAX_BODY_BYTES"

// requestMaxBodyEnv is the §13.12 setting of the limit on every other
// request body the registry reads (§7.2.1).
const requestMaxBodyEnv = "PODIUM_REQUEST_MAX_BODY_BYTES"

// bodyLimit is a resolved body limit setting: the limit, where it came from,
// the value as set, and the refusal validate returns when the value is not a
// positive integer.
type bodyLimit struct {
	bytes  int64
	source string
	raw    string
	err    error
}

// display is the value `podium config show` prints: the limit, or the value
// as set marked invalid when validate would refuse the start with it.
func (l bodyLimit) display() string {
	if l.err != nil {
		return l.raw + " (invalid)"
	}
	return strconv.FormatInt(l.bytes, 10)
}

// resolveBodyLimit reads the body limit setting env from raw. An unset value
// is def. A value that is not a positive integer is carried as a
// config.invalid refusal naming the variable and the value, so a typo
// refuses the start rather than leaving a limit the operator did not set.
//
// Spec: §13.12
func resolveBodyLimit(env string, def int64, raw string) bodyLimit {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return bodyLimit{bytes: def, source: "default"}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return bodyLimit{bytes: def, source: env, raw: raw,
			err: fmt.Errorf("config.invalid: %s must be a positive integer number of bytes, such as %d, got %q", env, def, raw)}
	}
	return bodyLimit{bytes: n, source: env, raw: raw}
}

// resolveSCIMMaxBody reads PODIUM_SCIM_MAX_BODY_BYTES, whose default is
// 1 MiB.
//
// Spec: §6.3.1, §13.12
func resolveSCIMMaxBody(raw string) bodyLimit {
	return resolveBodyLimit(scimMaxBodyEnv, scim.DefaultMaxBodyBytes, raw)
}

// resolveRequestMaxBody reads PODIUM_REQUEST_MAX_BODY_BYTES, whose default
// is 4 MiB.
//
// Spec: §7.2.1 (Request body limit), §13.12
func resolveRequestMaxBody(raw string) bodyLimit {
	return resolveBodyLimit(requestMaxBodyEnv, server.DefaultMaxRequestBodyBytes, raw)
}
