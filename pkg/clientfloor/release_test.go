package clientfloor

import (
	"fmt"
	"testing"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/version"
)

// mcpFloorSince is the release from which the built-in mcp minimum is
// 0.8.0: a 0.7.0 podium-mcp misbehaves against a registry that holds copies
// of one ID in several layers (builtin.go). firstOf080 is the lowest version
// of the 0.8.0 line, which every 0.8.0 pre-release meets.
const (
	mcpFloorSince = "0.8.0"
	firstOf080    = "0.8.0-0"
)

// releaseMinimumProblems returns what is wrong with minimums, a built-in
// table, for a registry whose build reports buildVersion. A built-in minimum
// above the build's own version refuses the clients built from the same
// source, which is the case of a pre-release, whose version semver orders
// below the release. From the 0.8.0 line on, the mcp minimum is at least the
// lower of buildVersion and 0.8.0, so a 0.8.0 pre-release sets it to that
// pre-release and the 0.8.0 release to 0.8.0.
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
	want, wantText := mustParse(mcpFloorSince), mcpFloorSince
	if version.ComparePrecedence(build, want) < 0 {
		want, wantText = build, buildVersion
	}
	text := minimums[audit.ClientNameMCP]
	if m, err := version.ParseSemver(text); text == "" || err != nil || version.ComparePrecedence(m, want) < 0 {
		problems = append(problems, fmt.Sprintf("mcp minimum %q is below %s, which a %s build requires", text, wantText, buildVersion))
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

// Spec: §7.2.3 — the release's built-in minimums meet the release rule for
// the build's own version. At 0.7.0 the rule asks nothing of mcp; the 0.8.0
// release prep, which bumps buildinfo.Version, fails here until it sets the
// mcp minimum that the 0.8.0 upgrade notes state, and a 0.8.0 pre-release
// fails until the minimum is that pre-release.
func TestBuiltinMinimums_TrackTheRelease(t *testing.T) {
	t.Parallel()
	for _, p := range releaseMinimumProblems(buildinfo.Version, BuiltinMinimums()) {
		t.Errorf("buildinfo.Version %s: %s", buildinfo.Version, p)
	}
}

// Spec: §7.2.3 — the release rule refuses a 0.8.0 build with an absent or
// lower mcp minimum, a pre-release build whose minimum is above its own
// version, and a 0.8.0 pre-release build whose mcp minimum is not that
// pre-release, and it admits a build before 0.8.0 with no minimum and a later
// release that keeps or raises the 0.8.0 minimum.
func TestReleaseMinimumProblems(t *testing.T) {
	t.Parallel()
	mcp := func(v string) map[string]string { return map[string]string{"cli": "", "mcp": v, "sdk": ""} }
	cases := []struct {
		build    string
		minimums map[string]string
		ok       bool
	}{
		{"0.7.0", mcp(""), true},
		{"0.7.1", mcp(""), true},
		{"0.8.0", mcp(""), false},
		{"0.8.0", mcp("0.7.0"), false},
		{"0.8.0", mcp("0.8.0"), true},
		{"0.8.0", mcp("0.8.1"), false},
		{"0.8.0-rc.1", mcp(""), false},
		{"0.8.0-rc.1", mcp("0.8.0"), false},
		{"0.8.0-rc.1", mcp("0.8.0-rc.1"), true},
		{"0.8.0-rc.2", mcp("0.8.0-rc.1"), false},
		{"0.8.1", mcp("0.8.0"), true},
		{"0.9.0", mcp("0.9.0"), true},
		{"0.9.0-rc.1", mcp("0.8.0"), true},
		{"0.9.0-rc.1", mcp("0.9.0"), false},
		{"0.7.0", map[string]string{"cli": "0.8.0"}, false},
		{"0.8.0", map[string]string{"mcp": "0.8.0", "sdk": "bad"}, false},
		{"v0.8.0", mcp("0.8.0"), false},
	}
	for _, c := range cases {
		got := releaseMinimumProblems(c.build, c.minimums)
		if (len(got) == 0) != c.ok {
			t.Errorf("build %s minimums %v: problems %q, want ok=%v", c.build, c.minimums, got, c.ok)
		}
	}
}
