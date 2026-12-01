package serverboot

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// TestWarnUndeclaredLayers pins the start warning for a layer whose
// declaration was removed: a registered layer the seed wrote and the
// declaration no longer names is logged by ID, while a layer that is still
// declared, one registered through the API, and an unregistered one are not.
// The seed writes the marker, so a layer the seed wrote and the declaration
// still names carries it.
//
// Spec: §7.3.1 (Declared layers)
func TestWarnUndeclaredLayers(t *testing.T) {
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	cfg := &Config{identityProvider: "oidc-jwt", declaredLayers: []yamlLayerEntry{{
		ID:     "still-declared",
		Source: yamlLayerSource{Local: &yamlLocalSource{Path: declaredLocalTree(t, "policy")}},
	}}}
	if _, err := bootstrapDeclaredLayers(st, "default", cfg, nil, nil, false, collocatedVectorIngest{}); err != nil {
		t.Fatal(err)
	}
	for _, lc := range []store.LayerConfig{
		{TenantID: "default", ID: "removed", SourceType: "local", LocalPath: "/x", Declared: true},
		{TenantID: "default", ID: "removed-and-unregistered", SourceType: "local", LocalPath: "/y", Declared: true},
		{TenantID: "default", ID: "registered", SourceType: "local", LocalPath: "/z"},
	} {
		if err := st.PutLayerConfig(ctx, lc); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteLayerConfig(ctx, "default", "removed-and-unregistered"); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := warnUndeclaredLayers(ctx, st, "default", cfg, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }); err != nil {
		t.Fatal(err)
	}
	seeded, err := st.GetLayerConfig(ctx, "default", "still-declared")
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("seeded-marker=%v lines=%d", seeded.Declared, len(lines))
	if got != "seeded-marker=true lines=1" || !strings.Contains(strings.Join(lines, "\n"), "layer removed was declared in registry.yaml and no longer is") ||
		!strings.Contains(strings.Join(lines, "\n"), "podium layer unregister removed") {
		t.Errorf("undeclared-layer warning: %s %q", got, lines)
	}
}
