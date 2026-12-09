package clientfloor

import (
	"fmt"
	"testing"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/version"
)

// floorSince is the release from which the built-in minimums are 0.8.0. A
// 0.7.0 podium-mcp misbehaves against a registry that holds copies of one ID
// in several layers, and this source serves no delivery record version 2,
// which every 0.7.0 client receives and none refuses with an upgrade notice
// (builtin.go). firstOf080 is the lowest version of the 0.8.0 line, which
// every 0.8.0 pre-release meets.
const (
	floorSince = "0.8.0"
	firstOf080 = "0.8.0-0"
)

// releaseMinimumProblems returns what is wrong with minimums, a built-in
// table, for a registry whose build reports buildVersion. A built-in minimum
// above the build's own version refuses the clients built from the same
// source, which is the case of a pre-release, whose version semver orders
// below the release. From the 0.8.0 line on, the minimum of each client name
// is at least the lower of buildVersion and 0.8.0, so a 0.8.0 pre-release
// sets it to that pre-release and a later build to 0.8.0 or above.
func releaseMinimumProblems(buildVersion string, minimums map[string]string) []string {
	build, err := version.ParseSemver(buildVersion)
	if err != nil {
		return []string{fmt.Sprintf("build version %q is not a Semantic Versioning version", buildVersion)}
	}
	var problems []string
	for _, name := range ClientNames {
		text := minimums[name]
		if text == "" {
			continue
		}
		m, err := version.ParseSemver(text)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s minimum %q does not parse", name, text))
			continue
		}
		if version.ComparePrecedence(m, build) > 0 {
			problems = append(problems, fmt.Sprintf("%s minimum %s is above the build version %s, so the registry refuses the %s built from the same source", name, text, buildVersion, name))
		}
	}
	if version.ComparePrecedence(build, mustParse(firstOf080)) < 0 {
		return problems
	}
	want, wantText := mustParse(floorSince), floorSince
	if version.ComparePrecedence(build, want) < 0 {
		want, wantText = build, buildVersion
	}
	for _, name := range ClientNames {
		text := minimums[name]
		if m, err := version.ParseSemver(text); text == "" || err != nil || version.ComparePrecedence(m, want) < 0 {
			problems = append(problems, fmt.Sprintf("%s minimum %q is below %s, which a %s build requires", name, text, wantText, buildVersion))
		}
	}
	return problems
}

func mustParse(s string) version.Semver {
	v, err := version.ParseSemver(s)
	if err != nil {
		panic(err)
	}
	return v
}

// Spec: §7.2.3, §4.7.10 (Record version changes) — the release's built-in
// minimums meet the release rule for the build's own version: from the 0.8.0
// line on, cli, mcp, and sdk are each at least 0.8.0, because the registry
// serves no delivery record version 2, and none is above the build version.
func TestBuiltinMinimums_TrackTheRelease(t *testing.T) {
	t.Parallel()
	for _, p := range releaseMinimumProblems(buildinfo.Version, BuiltinMinimums()) {
		t.Errorf("buildinfo.Version %s: %s", buildinfo.Version, p)
	}
}

// Spec: §7.2.3 — the built-in minimums of this release are 0.8.0 for each
// client name, the values the 0.9.0 upgrade notes state.
func TestBuiltinMinimums_AreTheReleaseValues(t *testing.T) {
	t.Parallel()
	got := BuiltinMinimums()
	for _, name := range []string{audit.ClientNameCLI, audit.ClientNameMCP, audit.ClientNameSDK} {
		if got[name] != "0.8.0" {
			t.Errorf("built-in %s minimum = %q, want 0.8.0", name, got[name])
		}
	}
}

// Spec: §7.2.3 — the release rule refuses a build from the 0.8.0 line with an
// absent or lower minimum for any client name, a pre-release build whose
// minimum is above its own version, and a 0.8.0 pre-release build whose
// minimums are not that pre-release, and it admits a build before 0.8.0 with
// no minimum and a later release that keeps or raises the 0.8.0 minimums.
func TestReleaseMinimumProblems(t *testing.T) {
	t.Parallel()
	all := func(v string) map[string]string { return map[string]string{"cli": v, "mcp": v, "sdk": v} }
	cases := []struct {
		build    string
		minimums map[string]string
		ok       bool
	}{
		{"0.7.0", all(""), true},
		{"0.7.1", all(""), true},
		{"0.8.0", all(""), false},
		{"0.8.0", map[string]string{"cli": "", "mcp": "0.8.0", "sdk": ""}, false},
		{"0.8.0", map[string]string{"cli": "0.8.0", "mcp": "0.8.0", "sdk": "0.7.0"}, false},
		{"0.8.0", all("0.7.0"), false},
		{"0.8.0", all("0.8.0"), true},
		{"0.8.0", all("0.8.1"), false},
		{"0.8.0-rc.1", all(""), false},
		{"0.8.0-rc.1", all("0.8.0"), false},
		{"0.8.0-rc.1", all("0.8.0-rc.1"), true},
		{"0.8.0-rc.2", all("0.8.0-rc.1"), false},
		{"0.8.1", all("0.8.0"), true},
		{"0.9.0", all("0.8.0"), true},
		{"0.9.0", all("0.9.0"), true},
		{"0.9.0", map[string]string{"cli": "0.8.0", "mcp": "0.8.0"}, false},
		{"0.9.0-rc.1", all("0.8.0"), true},
		{"0.9.0-rc.1", all("0.9.0"), false},
		{"0.7.0", map[string]string{"cli": "0.8.0"}, false},
		{"0.8.0", map[string]string{"cli": "0.8.0", "mcp": "0.8.0", "sdk": "bad"}, false},
		{"v0.8.0", all("0.8.0"), false},
	}
	for _, c := range cases {
		got := releaseMinimumProblems(c.build, c.minimums)
		if (len(got) == 0) != c.ok {
			t.Errorf("build %s minimums %v: problems %q, want ok=%v", c.build, c.minimums, got, c.ok)
		}
	}
}
