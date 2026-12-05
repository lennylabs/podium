package serverboot

import (
	"context"
	"fmt"
	"strings"
	"testing"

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
		!strings.Contains(lines[0], "podium layer unregister") {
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
