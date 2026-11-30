package serverboot

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lennylabs/podium/pkg/scim"
)

// scimMaxBodyEnv is the §13.12 setting of the SCIM receiver's body limit.
const scimMaxBodyEnv = "PODIUM_SCIM_MAX_BODY_BYTES"

// scimBodyLimit is the resolved PODIUM_SCIM_MAX_BODY_BYTES: the limit, where
// it came from, the value as set, and the refusal validate returns when the
// value is not a positive integer.
type scimBodyLimit struct {
	bytes  int64
	source string
	raw    string
	err    error
}

// display is the value `podium config show` prints: the limit, or the value
// as set marked invalid when validate would refuse the start with it.
func (l scimBodyLimit) display() string {
	if l.err != nil {
		return l.raw + " (invalid)"
	}
	return strconv.FormatInt(l.bytes, 10)
}

// resolveSCIMMaxBody reads PODIUM_SCIM_MAX_BODY_BYTES. An unset value is the
// 1 MiB default. A value that is not a positive integer is carried as a
// config.invalid refusal naming the variable and the value, so a typo
// refuses the start rather than leaving a limit the operator did not set.
//
// Spec: §6.3.1, §13.12
func resolveSCIMMaxBody(raw string) scimBodyLimit {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return scimBodyLimit{bytes: scim.DefaultMaxBodyBytes, source: "default"}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return scimBodyLimit{bytes: scim.DefaultMaxBodyBytes, source: scimMaxBodyEnv, raw: raw,
			err: fmt.Errorf("config.invalid: %s must be a positive integer number of bytes, such as %d, got %q", scimMaxBodyEnv, scim.DefaultMaxBodyBytes, raw)}
	}
	return scimBodyLimit{bytes: n, source: scimMaxBodyEnv, raw: raw}
}
