package version

import (
	"errors"
	"testing"
)

// Spec: §7.2.3 — the floor parses a version as Semantic Versioning 2.0.0:
// pre-release and build suffixes are accepted, and the shorthand, v-prefixed,
// leading-zero, and empty-identifier forms other parsers tolerate are
// refused.
func TestParseSemver(t *testing.T) {
	t.Parallel()
	good := map[string]Semver{
		"0.8.0":                       {"0", "8", "0", nil},
		"1.2.3-rc.1":                  {"1", "2", "3", []string{"rc", "1"}},
		"1.2.3-alpha.beta+exp":        {"1", "2", "3", []string{"alpha", "beta"}},
		"1.2.3+build.7":               {"1", "2", "3", nil},
		"10.20.30-0.3.7":              {"10", "20", "30", []string{"0", "3", "7"}},
		"1.0.0-x-y-z.--":              {"1", "0", "0", []string{"x-y-z", "--"}},
		"99999999999999999999.0.0":    {"99999999999999999999", "0", "0", nil},
		"1.0.0-100000000000000000000": {"1", "0", "0", []string{"100000000000000000000"}},
	}
	for in, want := range good {
		got, err := ParseSemver(in)
		if err != nil {
			t.Errorf("ParseSemver(%q) = %v", in, err)
			continue
		}
		if got.Major != want.Major || got.Minor != want.Minor || got.Patch != want.Patch || len(got.Pre) != len(want.Pre) {
			t.Errorf("ParseSemver(%q) = %+v, want %+v", in, got, want)
			continue
		}
		for i := range got.Pre {
			if got.Pre[i] != want.Pre[i] {
				t.Errorf("ParseSemver(%q).Pre = %v, want %v", in, got.Pre, want.Pre)
			}
		}
	}
	for _, bad := range []string{
		"", "v0.8.0", "0.8", "1", "01.2.3", "1.02.3", "1.2.03", "1.2.3-", "1.2.3-rc..1",
		"1.2.3-01", "1.2.3+", "1.2.3 ", " 1.2.3", "1.2.3.4", "0.8.0rc1", "1.2.x",
		"1.2.3\n", "00.1.0", "1.0.0-a.01", "１.2.3",
	} {
		if _, err := ParseSemver(bad); !errors.Is(err, ErrInvalidSemver) {
			t.Errorf("ParseSemver(%q) error = %v, want ErrInvalidSemver", bad, err)
		}
	}
}

// Spec: §7.2.3 — precedence follows Semantic Versioning 2.0.0: a pre-release
// orders below its release, so 0.8.0-rc.1 is lower than 0.8.0, identifiers
// compare numerically or in ASCII order with numeric ones lower, a longer
// identifier list orders higher, build metadata does not count, and a number
// of any length orders numerically, in the core and in a pre-release.
func TestComparePrecedence(t *testing.T) {
	t.Parallel()
	ordered := []string{
		"0.7.0", "0.7.1", "0.8.0-alpha", "0.8.0-alpha.1", "0.8.0-alpha.beta", "0.8.0-beta",
		"0.8.0-beta.2", "0.8.0-beta.11", "0.8.0-rc.1", "0.8.0", "0.10.0", "1.0.0",
		"1.0.1-99999999999999999999", "1.0.1-100000000000000000000", "1.0.1-0a", "1.0.1",
		"18446744073709551615.0.0", "18446744073709551616.0.0", "100000000000000000000.0.0",
		"100000000000000000000.18446744073709551616.0", "100000000000000000000.18446744073709551616.99999999999999999999",
	}
	for i := range ordered {
		for j := range ordered {
			a, b := mustSemver(t, ordered[i]), mustSemver(t, ordered[j])
			want := compareInt(i, j)
			if got := ComparePrecedence(a, b); got != want {
				t.Errorf("ComparePrecedence(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	if got := ComparePrecedence(mustSemver(t, "0.8.0+a"), mustSemver(t, "0.8.0+b")); got != 0 {
		t.Errorf("build metadata changed precedence: %d", got)
	}
}

func mustSemver(t *testing.T, s string) Semver {
	t.Helper()
	v, err := ParseSemver(s)
	if err != nil {
		t.Fatalf("ParseSemver(%q): %v", s, err)
	}
	return v
}

func compareInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
