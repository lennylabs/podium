package version

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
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

// Semver is a parsed Semantic Versioning 2.0.0 version. Build metadata is
// dropped, because it takes no part in precedence.
type Semver struct {
	Major, Minor, Patch uint64
	// Pre holds the dot-separated pre-release identifiers, empty for a
	// release.
	Pre []string
}

// ParseSemver parses s as a Semantic Versioning 2.0.0 version. Unlike
// ParsePin, it accepts every pre-release and build suffix the grammar
// allows, and it refuses the shorthand and v-prefixed forms that other
// parsers accept.
//
// Spec: §7.2.3
func ParseSemver(s string) (Semver, error) {
	m := semverPattern.FindStringSubmatch(s)
	if m == nil {
		return Semver{}, fmt.Errorf("%w: %q", ErrInvalidSemver, s)
	}
	var v Semver
	for i, dst := range []*uint64{&v.Major, &v.Minor, &v.Patch} {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil {
			// The grammar admits only digits here, so the one failure left
			// is a number above uint64.
			return Semver{}, fmt.Errorf("%w: %q", ErrInvalidSemver, s)
		}
		*dst = n
	}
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
	for _, p := range [][2]uint64{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if c := compareUint(p[0], p[1]); c != 0 {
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
	return compareUint(uint64(len(a.Pre)), uint64(len(b.Pre)))
}

// comparePreIdentifier orders two pre-release identifiers: numeric ones
// numerically, alphanumeric ones in ASCII order, and a numeric one below an
// alphanumeric one.
func comparePreIdentifier(a, b string) int {
	na, errA := strconv.ParseUint(a, 10, 64)
	nb, errB := strconv.ParseUint(b, 10, 64)
	switch {
	case errA == nil && errB == nil:
		return compareUint(na, nb)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

func compareUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
