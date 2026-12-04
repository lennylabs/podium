package core_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// copyUsageRegistry stores x in layers L and M, M holding the newer version,
// and y in M, with usage rows for each copy of x, over a registry built with
// layers as its layer list.
func copyUsageRegistry(t *testing.T, layers []layer.Layer) *core.Registry {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []store.ManifestRecord{
		{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Layer: "L", Type: "agent", IngestedAt: now},
		{TenantID: "t", ArtifactID: "x", Version: "2.0.0", Layer: "M", Type: "rule", IngestedAt: now},
		{TenantID: "t", ArtifactID: "y", Version: "1.0.0", Layer: "M", Type: "agent", IngestedAt: now},
	} {
		if err := st.PutManifest(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddUsageCounts(ctx, "t", []store.UsageCount{
		{Day: "2026-11-20", Layer: "L", ArtifactID: "x", Client: "mcp", Harness: "claude-code", Loads: 3},
		{Day: "2026-11-20", Layer: "M", ArtifactID: "x", Client: "mcp", Harness: "claude-code", Loads: 4},
	}); err != nil {
		t.Fatal(err)
	}
	return core.New(st, "t", layers).WithUsageCounts(core.NewUsageCounter(clock.NewFrozen(now)))
}

func copyUsageSummary(t *testing.T, reg *core.Registry, id layer.Identity, q core.UsageQuery) string {
	t.Helper()
	q.Retention = 30
	rep, err := reg.UsageReport(core.ContextWithTenant(context.Background(), "t"), id, q)
	if err != nil {
		t.Fatalf("UsageReport: %v", err)
	}
	out := fmt.Sprintf("layers=%v totals=%d", layerIDs(rep), rep.Totals.Loads)
	for _, a := range rep.Artifacts {
		out += fmt.Sprintf(" %s@%s/%s=%d", a.ArtifactID, a.Layer, a.Type, a.Loads)
	}
	return out
}

// Spec: §8.7 (The report), §4.6 (Same-ID copies) — on a registry with no
// layer list, whose report lists the layers of the rows the caller sees, a
// copy_layer naming a layer that holds only an overridden copy covers that
// layer and lists its copy with its own type and counts.
func TestUsageReport_CopyLayerOnARegistryWithoutALayerList(t *testing.T) {
	t.Parallel()
	reg := copyUsageRegistry(t, nil)
	got := copyUsageSummary(t, reg, layer.Identity{}, core.UsageQuery{ArtifactIDs: []string{"x"}, CopyLayer: "L"})
	if want := "layers=[L] totals=3 x@L/agent=3"; got != want {
		t.Errorf("copy_layer L = %s, want %s", got, want)
	}
	got = copyUsageSummary(t, reg, layer.Identity{}, core.UsageQuery{ArtifactIDs: []string{"x"}})
	if want := "layers=[M] totals=4 x@M/rule=4"; got != want {
		t.Errorf("without copy_layer = %s, want %s", got, want)
	}
}

// Spec: §8.7 (The report) — a copy_layer that names a layer the caller's
// view holds rows of but that its layer list does not name covers no layer,
// as a layer parameter naming it does.
func TestUsageReport_CopyLayerOutsideTheLayerList(t *testing.T) {
	t.Parallel()
	reg := copyUsageRegistry(t, []layer.Layer{{ID: "M", Visibility: layer.Visibility{Public: true}}})
	public := layer.Identity{IsPublic: true}
	copyLayer := copyUsageSummary(t, reg, public, core.UsageQuery{ArtifactIDs: []string{"x"}, CopyLayer: "L"})
	named := copyUsageSummary(t, reg, public, core.UsageQuery{ArtifactIDs: []string{"x"}, LayerIDs: []string{"L"}})
	if want := "layers=[] totals=0"; copyLayer != want || named != want {
		t.Errorf("copy_layer L = %s and layer L = %s, want %s for both", copyLayer, named, want)
	}
}
