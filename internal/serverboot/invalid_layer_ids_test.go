package serverboot

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.6 (Layer IDs), §7.3.1 (Declared layers) — a declared layer whose
// id breaks the layer ID rule refuses the start with config.invalid, naming
// its position and writing the ID escaped; a valid declaration passes.
func TestDeclaredLayerIDErr(t *testing.T) {
	t.Parallel()
	ok := &Config{declaredLayers: []yamlLayerEntry{{ID: "team-finance"}, {ID: ""}}}
	if err := ok.declaredLayerIDErr(); err != nil {
		t.Errorf("valid declarations: %v", err)
	}
	for _, id := range []string{"Team Finance", "overlay", "a\nb"} {
		c := &Config{declaredLayers: []yamlLayerEntry{{ID: "org-defaults"}, {ID: id}}}
		err := c.declaredLayerIDErr()
		if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: declared layer at position 2") || strings.Contains(err.Error(), "\n") {
			t.Errorf("declared %q: %v, want config.invalid at position 2 on one line", id, err)
		}
	}
}

// Spec: §4.6 (Stored layers whose ID breaks the rule) — the start logs one
// warning per live layer whose ID breaks the rule, with the ID escaped, and
// none for a valid layer; a failed read fails the start with the tenant named.
func TestWarnInvalidLayerIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"team-finance", "Team Finance\nwarning: forged"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: id, SourceType: "local", LocalPath: "/x"}); err != nil {
			t.Fatal(err)
		}
	}
	var lines []string
	if err := warnInvalidLayerIDs(ctx, st, "default", func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || strings.Contains(lines[0], "\n") || !strings.Contains(lines[0], `"Team Finance\nwarning: forged"`) ||
		!strings.Contains(lines[0], "podium layer unregister $'Team Finance\\nwarning: forged'") {
		t.Errorf("lines = %q, want one escaped warning naming podium layer unregister", lines)
	}
	if got := logLayerID("team-finance"); got != "team-finance" {
		t.Errorf("logLayerID of a valid ID = %q", got)
	}
	err := warnInvalidLayerIDs(ctx, listFault{Store: st}, "default", func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "read the layers of tenant default") {
		t.Errorf("read failure = %v", err)
	}
}

// The suggested command of the start warning takes the ID as one shell word:
// single-quoted for printable ASCII, and in the $'...' form with every
// control, non-ASCII, and quote character escaped otherwise.
func TestShellQuote(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Team Finance":                  `'Team Finance'`,
		"Bob's $HOME `x`":               `'Bob'\''s $HOME ` + "`x`'",
		"Team Finance\nwarning: forged": `$'Team Finance\nwarning: forged'`,
		"café's \"x\"":                  `$'caf\u00e9\'s "x"'`,
		"\u202eevil":                         `$'\u202eevil'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// Spec: §4.6 (Stored layers whose ID breaks the rule) — the start-time
// trust and visibility passes leave out a stored layer whose ID breaks the
// rule: the unrequired-trust and floor warnings name none, the start and a
// floor change re-evaluate none of its versions, and the unapplied-visibility
// warning counts none. A link read that fails for any layer it reads shows a
// pass that reached the layer.
func TestStartPasses_SkipInvalidLayerIDs(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemory()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	const bad = "Team Finance\nwarning: forged"
	// An empty trust mode with no requirement is what both warnings read.
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: bad, SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	floors := func(context.Context, string) (store.TrustFloor, error) { return store.TrustFloor{Mode: "require"}, nil }
	logUnrequiredTrustLayers(ctx, mem, []string{"default"}, "warn", logf)
	logFloorInvalidLayers(ctx, mem, []string{"default"}, floors, nil, "", logf)
	if len(lines) != 0 {
		t.Errorf("start warnings named the layer whose ID breaks the rule:\n%s", strings.Join(lines, "\n"))
	}
	// The same layer under a valid ID draws both warnings, so the passes read
	// it and the skip is what keeps the invalid ID out.
	control := store.NewMemory()
	if err := control.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "team-finance", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	logUnrequiredTrustLayers(ctx, control, []string{"default"}, "warn", logf)
	logFloorInvalidLayers(ctx, control, []string{"default"}, floors, nil, "", logf)
	if len(lines) != 2 {
		t.Errorf("control warnings = %q, want one from each pass", lines)
	}
	clk := clock.NewFrozen(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))
	if err := (&ingest.AttestationConfig{}).ReevaluateStoredLayers(ctx, errListLinks{control}, "default", clk, nil); err == nil {
		t.Error("the control re-evaluation read no link")
	}
	if err := (&ingest.AttestationConfig{}).ReevaluateStoredLayers(ctx, errListLinks{mem}, "default", clk, nil); err != nil {
		t.Errorf("the start re-evaluated the layer whose ID breaks the rule: %v", err)
	}
	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	tenantFloorChangeHook(errListLinks{mem}, &ingest.AttestationConfig{}, nil, nil, clk)(ctx, "default", "erin")
	if logged.Len() != 0 {
		t.Errorf("a floor change re-evaluated the layer whose ID breaks the rule: %s", logged.String())
	}
	if ids, err := unappliedVisibilityLayers(ctx, mem, "default"); err != nil || len(ids) != 0 {
		t.Errorf("unapplied-visibility layers = %q, %v; want none", ids, err)
	}
}
