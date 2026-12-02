package core_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// resAddListingRows stores the rows and edges the listing test reads: a
// high-sensitivity personal copy, two tools, and one edge each from alice's
// personal copy and from org-defaults' copy of the ID.
func resAddListingRows(t *testing.T, st store.Store) {
	t.Helper()
	ctx := context.Background()
	resRow(t, st, "alice-personal", resID, "1.3.1", 6, func(m *store.ManifestRecord) { m.Sensitivity = "high" })
	resRow(t, st, "org-defaults", "tools/x", "1.0.0", 0)
	resRow(t, st, "org-defaults", "tools/y", "1.0.0", 0)
	for _, e := range []store.DependencyEdge{
		{From: resID, To: "tools/x", Kind: "delegates_to", Layer: "alice-personal"},
		{From: resID, To: "tools/y", Kind: "delegates_to", Layer: "org-defaults"},
	} {
		if err := st.PutDependency(ctx, resTenant, e, ""); err != nil {
			t.Fatalf("PutDependency: %v", err)
		}
	}
}

// Spec: §4.6 (Same-ID copies), §5, §7.5, §4.7.3 (Visibility), §3.5, §4.7.8 —
// every read that lists or counts artifacts reads the serving copy: search and
// the catalog list the ID once at its serving layer's latest version, the
// sync manifest names the overridden layers, the reverse index returns an
// edge only when its recording layer serves its source, the scope preview
// counts the serving copy's sensitivity, and the visible storage usage counts
// the serving copies' rows alone.
func TestResolution_ListingsReadTheServingCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg, st := newResRegistry(t, resWorld{})
	resAddListingRows(t, st)
	alice := resCallers["alice"]

	search, err := reg.SearchArtifacts(ctx, alice, core.SearchArtifactsOptions{Scope: "finance"})
	if err != nil {
		t.Fatalf("SearchArtifacts: %v", err)
	}
	if len(search.Results) != 1 || search.TotalMatched != 1 || search.Results[0].Layer != "alice-personal" || search.Results[0].Version != "1.3.1" {
		t.Errorf("alice's search = %d of %d %+v, want the alice-personal copy at 1.3.1 once", len(search.Results), search.TotalMatched, search.Results)
	}
	view, err := reg.EffectiveView(ctx, alice)
	if err != nil {
		t.Fatalf("EffectiveView: %v", err)
	}
	var entry core.EffectiveArtifact
	for _, a := range view {
		if a.ID == resID {
			entry = a
		}
	}
	if entry.Layer != "alice-personal" || entry.Version != "1.3.1" || strings.Join(entry.Overrides, ",") != "team-finance,org-defaults" {
		t.Errorf("alice's sync manifest entry = %+v, want alice-personal 1.3.1 overriding team-finance and org-defaults", entry)
	}
	bobView, err := reg.EffectiveView(ctx, resCallers["bob"])
	if err != nil {
		t.Fatalf("EffectiveView: %v", err)
	}
	for _, a := range bobView {
		if a.ID == "tools/x" && len(a.Overrides) != 0 {
			t.Errorf("bob's entry of tools/x overrides %v, want none", a.Overrides)
		}
	}
	catalog, err := reg.Catalog(ctx, alice, "finance")
	if err != nil || len(catalog) != 1 {
		t.Errorf("alice's catalog = %+v (%v), want one entry", catalog, err)
	}

	for _, c := range []struct {
		caller, target string
		want           int
	}{
		{"alice", "tools/x", 1}, {"alice", "tools/y", 0},
		{"bob", "tools/x", 0}, {"bob", "tools/y", 0},
		{"carol", "tools/x", 0}, {"carol", "tools/y", 1},
	} {
		edges, err := reg.DependentsOf(ctx, resCallers[c.caller], c.target)
		if err != nil {
			t.Fatalf("DependentsOf: %v", err)
		}
		if len(edges) != c.want {
			t.Errorf("%s: dependents of %s = %+v, want %d", c.caller, c.target, edges, c.want)
		}
	}

	preview, err := reg.PreviewScope(ctx, alice)
	if err != nil {
		t.Fatalf("PreviewScope: %v", err)
	}
	if preview.ArtifactCount != 3 || preview.BySensitivity["high"] != 1 {
		t.Errorf("alice's preview = %+v, want 3 artifacts with one high", preview)
	}

	quota, err := reg.Quota(ctx, alice, false)
	if err != nil {
		t.Fatalf("Quota: %v", err)
	}
	var want int64
	for _, k := range [][3]string{
		{"alice-personal", resID, "1.3.0"}, {"alice-personal", resID, "1.3.1"},
		{"org-defaults", "tools/x", "1.0.0"}, {"org-defaults", "tools/y", "1.0.0"},
	} {
		m, err := st.GetManifest(ctx, resTenant, k[0], k[1], k[2])
		if err != nil {
			t.Fatalf("GetManifest: %v", err)
		}
		want += int64(len(m.Frontmatter) + len(m.Body))
	}
	if quota.StorageBytes != want {
		t.Errorf("alice's visible storage = %d, want %d, the serving copies' rows", quota.StorageBytes, want)
	}
}

// Spec: §7.3.5 (Attestation coverage), §4.6 — the coverage report counts each
// ID once as its serving copy, an overridden copy nowhere, and an ID served
// from the empty layer in the totals and in no layer entry.
func TestResolution_CoverageCountsTheServingCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg, st := newResRegistry(t, resWorld{})
	resRow(t, st, "", "legacy/only", "0.1.0", 0)
	cov, err := reg.AttestationCoverage(ctx, resCallers["anon"])
	if err != nil {
		t.Fatalf("AttestationCoverage: %v", err)
	}
	counts := map[string]int{}
	sum := 0
	for _, l := range cov.Layers {
		counts[l.Layer] = l.Artifacts
		sum += l.Artifacts
	}
	// The bypass caller is served the ID from team-finance, bob/notes from
	// bob-personal, and legacy/only from the empty layer.
	if cov.Totals.Artifacts != 3 || sum != 2 || counts["team-finance"] != 1 || counts["bob-personal"] != 1 ||
		counts["alice-personal"] != 0 || counts["org-defaults"] != 0 {
		t.Errorf("coverage totals %d, layers %v, want 3 in the totals and team-finance and bob-personal at 1", cov.Totals.Artifacts, counts)
	}
	if _, listed := counts[""]; listed {
		t.Errorf("coverage lists an entry for the empty layer: %+v", cov.Layers)
	}

	alice, err := reg.AttestationCoverage(ctx, resCallers["alice"])
	if err != nil {
		t.Fatalf("AttestationCoverage: %v", err)
	}
	for _, l := range alice.Layers {
		if want := map[string]int{"alice-personal": 1}[l.Layer]; l.Artifacts != want {
			t.Errorf("alice's coverage entry %s counts %d, want %d", l.Layer, l.Artifacts, want)
		}
	}
}
