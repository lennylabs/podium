package version

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalidSemver signals a string that is not a Semantic Versioning 2.0.0
// version.
var ErrInvalidSemver = errors.New("version: invalid semantic version")

// semverPattern is the Semantic Versioning 2.0.0 grammar, written as the
// specification's suggested regular expression: no leading v, no omitted
// minor or patch number, no leading zero in a numeric part, and no empty
// pre-release or build identifier.
var semverPattern = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)` +
	`(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?` +
	`(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)

// Semver is a parsed Semantic Versioning 2.0.0 version. The numeric parts
// are kept as their digit strings, because the grammar puts no bound on a
// number and precedence compares numbers of any length. Build metadata is
// dropped, because it takes no part in precedence.
type Semver struct {
	Major, Minor, Patch string
	// Pre holds the dot-separated pre-release identifiers, empty for a
	// release.
	Pre []string
}

// ParseSemver parses s as a Semantic Versioning 2.0.0 version. Unlike
// ParsePin, it accepts every pre-release and build suffix the grammar
// allows, and it refuses the shorthand and v-prefixed forms that other
// parsers accept. A number of any length parses.
//
// Spec: §7.2.3
func ParseSemver(s string) (Semver, error) {
	m := semverPattern.FindStringSubmatch(s)
	if m == nil {
		return Semver{}, fmt.Errorf("%w: %q", ErrInvalidSemver, s)
	}
	v := Semver{Major: m[1], Minor: m[2], Patch: m[3]}
	if m[4] != "" {
		v.Pre = strings.Split(m[4], ".")
	}
	return v, nil
}

// ComparePrecedence orders a and b by Semantic Versioning 2.0.0 precedence:
// the numeric core first, then a pre-release below the release with the
// same core, then the pre-release identifiers one by one. It returns -1, 0,
// or 1 when a is lower than, equal to, or higher than b.
//
// Spec: §7.2.3
func ComparePrecedence(a, b Semver) int {
	for _, p := range [][2]string{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if c := compareNumeric(p[0], p[1]); c != 0 {
			return c
		}
	}
	switch {
	case len(a.Pre) == 0 && len(b.Pre) == 0:
		return 0
	case len(a.Pre) == 0:
		return 1
	case len(b.Pre) == 0:
		return -1
	}
	for i := 0; i < len(a.Pre) && i < len(b.Pre); i++ {
		if c := comparePreIdentifier(a.Pre[i], b.Pre[i]); c != 0 {
			return c
		}
	}
	return compareLen(len(a.Pre), len(b.Pre))
}

// comparePreIdentifier orders two pre-release identifiers: numeric ones
// numerically, alphanumeric ones in ASCII order, and a numeric one below an
// alphanumeric one.
func comparePreIdentifier(a, b string) int {
	na, nb := isNumeric(a), isNumeric(b)
	switch {
	case na && nb:
		return compareNumeric(a, b)
	case na:
		return -1
	case nb:
		return 1
	}
	return strings.Compare(a, b)
}

// isNumeric reports whether s is a numeric identifier: digits only.
func isNumeric(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// compareNumeric orders two digit strings numerically, whatever their
// length. The grammar refuses a leading zero, so the longer string is the
// larger number, and strings of one length order as their digits do.
func compareNumeric(a, b string) int {
	if c := compareLen(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func compareLen(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
