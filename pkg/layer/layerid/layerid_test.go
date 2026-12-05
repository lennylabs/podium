package layerid_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer/layerid"
)

// Spec: §4.6 (Layer IDs) — the character rule and the reserved ID.
func TestValid(t *testing.T) {
	t.Parallel()
	ok := []string{"a", "0", "team-finance", "alice-personal", "acme.legal", "2026_q4", "team_finance.v2", "a..b", strings.Repeat("a", 64), "overlay1", "my-overlay"}
	for _, id := range ok {
		if !layerid.Valid(id) {
			t.Errorf("Valid(%q) = false, want true", id)
		}
		if err := layerid.Check(id); err != nil {
			t.Errorf("Check(%q) = %v", id, err)
		}
	}
	bad := []string{"", "Team", "team finance", "a/b", "a@b", "a%20b", "a~b", "café", ".x", "x.", "-x", "x-", "_x", "x_", "a:b", "a\nb", "a\x00b", strings.Repeat("a", 65), "overlay", "\u202eevil"}
	for _, id := range bad {
		if layerid.Valid(id) {
			t.Errorf("Valid(%q) = true, want false", id)
		}
		if err := layerid.Check(id); !errors.Is(err, layerid.ErrInvalid) {
			t.Errorf("Check(%q) = %v, want ErrInvalid", id, err)
		}
	}
	if !layerid.ValidChars("overlay") {
		t.Error("ValidChars(overlay) = false; the reserved ID meets the character rule")
	}
}

// Spec: §4.6 (Layer IDs) — the derived ID of a directory name.
func TestDerive(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"My Skills":                     "my-skills",
		".agents":                       "agents",
		"Team_Finance":                  "team_finance",
		"café menu":                     "caf-menu",
		"team-finance":                  "team-finance",
		"Personal":                      "personal",
		"a  b":                          "a-b",
		"a / b":                         "a-b",
		"--x--":                         "x",
		"x.":                            "x",
		"podium-artifacts":              "podium-artifacts",
		"001":                           "001",
		"a\xffb":                        "a-b",
		strings.Repeat("a", 63) + " bc": strings.Repeat("a", 63),
		strings.Repeat("b", 70):         strings.Repeat("b", 64),
		"Overlay2":                      "overlay2",
	}
	for in, want := range cases {
		got, err := layerid.Derive(in)
		if err != nil || got != want {
			t.Errorf("Derive(%q) = %q, %v; want %q", in, got, err, want)
		}
		if !layerid.Valid(got) {
			t.Errorf("Derive(%q) = %q, which breaks the rule", in, got)
		}
	}
	for _, in := range []string{"", "日本", "...", " ", "Overlay", "overlay", ".overlay."} {
		if got, err := layerid.Derive(in); !errors.Is(err, layerid.ErrUnderivable) {
			t.Errorf("Derive(%q) = %q, %v; want ErrUnderivable", in, got, err)
		}
	}
}

// Quote escapes a line feed and a bidirectional override so a stored ID cannot
// forge a log line.
func TestQuote(t *testing.T) {
	t.Parallel()
	got := layerid.Quote("a\nb\u202ec")
	if strings.ContainsAny(got, "\n\u202e") {
		t.Fatalf("Quote left a raw control or bidi character: %q", got)
	}
	if got != `"a\nb\u202ec"` {
		t.Fatalf("Quote = %s", got)
	}
}
