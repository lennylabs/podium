package clientfloor

import (
	"errors"
	"strings"
	"testing"
)

func mustPolicy(t *testing.T, builtin, operator map[string]string, message string) *Policy {
	t.Helper()
	p, err := NewPolicy(builtin, operator, message)
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	return p
}

// Spec: §7.2.3 — the effective minimum is the higher of the built-in and
// the operator minimum, either one when the other is absent, and absent
// when both are.
func TestNewPolicy_EffectiveMinimum(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t,
		map[string]string{"cli": "0.8.0", "mcp": "0.8.0", "sdk": ""},
		map[string]string{"cli": "0.9.0", "mcp": "0.8.0"},
		"")
	for name, want := range map[string]string{"cli": "0.9.0", "mcp": "0.8.0", "sdk": ""} {
		if got := p.Minimum(name); got != want {
			t.Errorf("Minimum(%s) = %q, want %q", name, got, want)
		}
	}
	p = mustPolicy(t, map[string]string{"cli": "0.8.0"}, nil, "")
	if got := p.Minimum("cli"); got != "0.8.0" {
		t.Errorf("built-in alone: Minimum(cli) = %q", got)
	}
	p = mustPolicy(t, nil, map[string]string{"sdk": "1.0.0-rc.1"}, "")
	if got := p.Minimum("sdk"); got != "1.0.0-rc.1" {
		t.Errorf("operator alone: Minimum(sdk) = %q", got)
	}
	p = mustPolicy(t, map[string]string{"cli": "", "mcp": "", "sdk": ""}, nil, "")
	if p.Active() {
		t.Error("a policy with no minimum is active")
	}
	var nilPolicy *Policy
	if nilPolicy.Active() || nilPolicy.Minimum("cli") != "" {
		t.Error("a nil policy reports a minimum")
	}
}

// Spec: §7.2.3, §13.12 — an operator minimum lower than the built-in minimum
// of its name refuses, naming the client and both values; an equal one is
// accepted.
func TestNewPolicy_OperatorBelowBuiltin(t *testing.T) {
	t.Parallel()
	_, err := NewPolicy(map[string]string{"mcp": "0.8.0"}, map[string]string{"mcp": "0.8.0-rc.1"}, "")
	if !errors.Is(err, ErrBelowBuiltin) {
		t.Fatalf("err = %v, want ErrBelowBuiltin", err)
	}
	for _, want := range []string{"mcp", "0.8.0-rc.1", "built-in minimum 0.8.0"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if _, err := NewPolicy(map[string]string{"mcp": "0.8.0"}, map[string]string{"mcp": "0.8.0+build"}, ""); err != nil {
		t.Errorf("an operator minimum equal by precedence was refused: %v", err)
	}
}

// Spec: §13.12 — an unknown client name and a version that is not a
// semantic version refuse.
func TestNewPolicy_Refusals(t *testing.T) {
	t.Parallel()
	if _, err := NewPolicy(nil, map[string]string{"web": "1.0.0"}, ""); !errors.Is(err, ErrUnknownClient) {
		t.Errorf("unknown name: err = %v", err)
	}
	for _, bad := range []string{"v0.8.0", "0.8", "latest"} {
		if _, err := NewPolicy(nil, map[string]string{"cli": bad}, ""); err == nil || !strings.Contains(err.Error(), "Semantic Versioning") {
			t.Errorf("version %q: err = %v", bad, err)
		}
	}
	if _, err := NewPolicy(map[string]string{"cli": "bad"}, nil, ""); err == nil || !strings.HasPrefix(err.Error(), "built-in minimum") {
		t.Errorf("bad built-in: err = %v", err)
	}
	if _, err := NewPolicy(nil, nil, "a\x1b[31m"); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("control message: err = %v", err)
	}
}

// Spec: §7.2.3 — an operator message is at most 512 code points of valid
// UTF-8 with no control character, and the refusal does not quote it.
func TestValidateMessage(t *testing.T) {
	t.Parallel()
	ok := []string{"", strings.Repeat("é", MaxMessageCodePoints), "Update podium: {version} < {minimum}. More info: https://acme.com"}
	for _, m := range ok {
		if err := ValidateMessage(m); err != nil {
			t.Errorf("ValidateMessage(%q) = %v", m, err)
		}
	}
	bad := []string{strings.Repeat("a", MaxMessageCodePoints+1), "line\nbreak", "tab\there", "\x7f", "\u009b31m", "secret\xff"}
	for _, m := range bad {
		err := ValidateMessage(m)
		if !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("ValidateMessage(%q) = %v, want ErrInvalidMessage", m, err)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "break") {
			t.Errorf("error quotes the message: %v", err)
		}
	}
}

// Spec: §7.2.3 — Check refuses a covered client below its effective minimum
// and admits every other value: no header, an ignored header, another name,
// no version, a version that does not parse, and a version at or above the
// minimum. A pre-release of the minimum is below it.
func TestPolicy_Check(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, nil, map[string]string{"cli": "0.8.0", "mcp": "0.8.0", "sdk": "0.8.0"}, "")
	refused := []string{
		"name=cli&version=0.7.0",
		"name=mcp&version=0.8.0-rc.1&host=cursor",
		"version=0.1.0&name=sdk",
		"name=cli&version=0.7.9%2Bbuild",
		"name=cli&version=v0.7.0",
	}
	for _, h := range refused {
		if _, ok := p.Check(h); !ok {
			t.Errorf("Check(%q) admitted", h)
		}
	}
	admitted := []string{
		"",
		"name=cli&version=0.8.0",
		"name=cli&version=0.9.0-rc.1",
		"name=web&version=0.1.0",
		"name=CLI&version=0.1.0",
		"name=acme-bot&version=0.1.0",
		"name=cli",
		"name=cli&version=0.7",
		"name=cli&version=vv0.7.0",
		"name=sdk&version=0.7.0rc1",
		"name=cli&version=%zz",
		"name=cli&version=0.7.0&" + strings.Repeat("x", 1100),
	}
	for _, h := range admitted {
		if r, ok := p.Check(h); ok {
			t.Errorf("Check(%q) refused: %+v", h, r)
		}
	}
	var none *Policy
	if _, ok := none.Check("name=cli&version=0.0.1"); ok {
		t.Error("a nil policy refused")
	}
}

// Spec: §7.2.3 — the floor reads a reported client version without one
// leading v or V, because a release binary reports the name of its tag,
// such as v0.7.0. A second prefix does not parse, so the request is
// admitted.
func TestPolicy_CheckReadsATagVersion(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, map[string]string{"cli": "", "mcp": "0.8.0", "sdk": ""}, nil, "")
	for header, wantRefused := range map[string]bool{
		"name=mcp&version=v0.7.0":             true,
		"name=mcp&version=V0.7.0":             true,
		"name=mcp&version=v0.7.0-12-g1234567": true,
		"name=mcp&version=v0.8.0":             false,
		"name=mcp&version=vv0.7.0":            false,
	} {
		if _, refused := p.Check(header); refused != wantRefused {
			t.Errorf("Check(%q) refused = %v, want %v", header, refused, wantRefused)
		}
	}
}

// Spec: §7.2.3 — a reported version whose release part is 0.0.0, which only
// a source tree reports, is admitted under every built-in and operator
// minimum, and a version just above it is refused below the minimum.
func TestPolicy_CheckAdmitsASourceTreeVersion(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, BuiltinMinimums(), map[string]string{"cli": "0.9.0", "mcp": "1.2.3"}, "")
	for header, wantRefused := range map[string]bool{
		"name=sdk&version=0.0.0-dev":     false,
		"name=sdk&version=0.0.0":         false,
		"name=cli&version=0.0.0%2Bbuild": false,
		"name=mcp&version=v0.0.0-dev":    false,
		"name=sdk&version=0.0.1-dev":     true,
		"name=cli&version=0.7.0":         true,
		"name=sdk&version=0.7.0":         true,
		"name=sdk&version=0.8.0":         false,
	} {
		if _, refused := p.Check(header); refused != wantRefused {
			t.Errorf("Check(%q) refused = %v, want %v", header, refused, wantRefused)
		}
	}
}

// Spec: §7.2.3 — the message is the operator message or the default
// sentence, with {version} and {minimum} substituted in one pass, so a
// substituted value is never substituted again and other braces stay.
func TestPolicy_CheckMessage(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, nil, map[string]string{"cli": "0.8.0"}, "")
	r, _ := p.Check("name=cli&version=0.7.0")
	want := "Podium client version 0.7.0 is no longer supported by this registry; update to version 0.8.0 or later."
	if r.Message != want {
		t.Errorf("default message = %q, want %q", r.Message, want)
	}
	if r.Client != "cli" || r.Version != "0.7.0" || r.Minimum != "0.8.0" {
		t.Errorf("refusal = %+v", r)
	}
	p = mustPolicy(t, nil, map[string]string{"cli": "0.8.0"}, "Your current version ({version}) is no longer supported; {minimum} {version} {other} {minimum}")
	r, _ = p.Check("name=cli&version=0.7.0")
	if want := "Your current version (0.7.0) is no longer supported; 0.8.0 0.7.0 {other} 0.8.0"; r.Message != want {
		t.Errorf("operator message = %q, want %q", r.Message, want)
	}
}

// Spec: §7.2.3 — a substituted version that itself reads as a placeholder is
// not substituted again. §7.2.2 sanitization replaces braces, so the check
// also confirms the reported version reaches the message normalized.
func TestPolicy_CheckSubstitutionIsSinglePass(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, nil, map[string]string{"cli": "0.8.0"}, "v={version}")
	r, ok := p.Check("name=cli&version=0.7.0-%7Bminimum%7D")
	if ok {
		t.Fatalf("a version with sanitized braces parsed and was refused: %+v", r)
	}
	r, _ = p.Check("name=cli&version=0.7.0-minimum")
	if r.Message != "v=0.7.0-minimum" {
		t.Errorf("message = %q", r.Message)
	}
}

// Spec: §13.12 — the PODIUM_CLIENT_MIN_VERSIONS list syntax.
func TestParseMinimumList(t *testing.T) {
	t.Parallel()
	got, err := ParseMinimumList(" cli = 0.8.0 ,, mcp=0.8.0-rc.1 , ")
	if err != nil {
		t.Fatalf("ParseMinimumList: %v", err)
	}
	if len(got) != 2 || got["cli"] != "0.8.0" || got["mcp"] != "0.8.0-rc.1" {
		t.Errorf("got %v", got)
	}
	for _, bad := range []string{"cli", "cli=", "=0.8.0", "cli=0.8.0,cli=0.9.0"} {
		if _, err := ParseMinimumList(bad); !errors.Is(err, ErrInvalidList) {
			t.Errorf("ParseMinimumList(%q) = %v, want ErrInvalidList", bad, err)
		}
	}
	if got, err := ParseMinimumList(""); err != nil || len(got) != 0 {
		t.Errorf("empty list = %v, %v", got, err)
	}
}

// Spec: §7.2.3 — the built-in minimums cover each client name, and the
// copy a caller receives does not alias the release's table.
func TestBuiltinMinimums(t *testing.T) {
	t.Parallel()
	b := BuiltinMinimums()
	for _, name := range ClientNames {
		if _, ok := b[name]; !ok {
			t.Errorf("built-in table has no entry for %s", name)
		}
	}
	b["cli"] = "9.9.9"
	if BuiltinMinimums()["cli"] == "9.9.9" {
		t.Error("BuiltinMinimums returned the table itself")
	}
	if _, err := NewPolicy(BuiltinMinimums(), nil, ""); err != nil {
		t.Errorf("the release's built-in minimums do not form a policy: %v", err)
	}
}
