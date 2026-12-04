package clientfloor

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidList is a PODIUM_CLIENT_MIN_VERSIONS value that breaks the
// §13.12 list syntax.
var ErrInvalidList = errors.New("invalid client minimum list")

// ParseMinimumList parses the §13.12 PODIUM_CLIENT_MIN_VERSIONS syntax: a
// comma-separated list of <client>=<version> entries, each entry, name, and
// version trimmed, and blank entries dropped. It refuses an entry without a
// =, an empty side, and a name listed twice. The names and versions are
// checked by NewPolicy, which also checks the config-file mapping, so the
// two forms refuse the same values.
//
// Spec: §13.12
func ParseMinimumList(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, ver, ok := strings.Cut(entry, "=")
		name, ver = strings.TrimSpace(name), strings.TrimSpace(ver)
		if !ok || name == "" || ver == "" {
			return nil, fmt.Errorf("%w: entry %q is not <client>=<version>", ErrInvalidList, entry)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("%w: client %q is listed twice", ErrInvalidList, name)
		}
		out[name] = ver
	}
	return out, nil
}
