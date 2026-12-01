package core_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// precFixture stores rows of one ID from an admin-defined layer and from a
// user-defined layer at once, which a cycle of the user-defined layer racing
// a takeover leaves behind. The user-defined rows are the newer ones, so
// version resolution alone would serve them.
func precFixture(t *testing.T, adminVis store.LayerConfig) *core.Registry {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: "root", OrgID: "t"}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	adminVis.TenantID, adminVis.ID, adminVis.SourceType, adminVis.Order = "t", "org", "local", 1
	for _, cfg := range []store.LayerConfig{adminVis, {
		TenantID: "t", ID: "bob-notes", SourceType: "git", Order: 2,
		UserDefined: true, Owner: "bob", Users: []string{"bob"},
	}} {
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatalf("PutLayerConfig(%s): %v", cfg.ID, err)
		}
	}
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	for i, m := range []store.ManifestRecord{
		{ArtifactID: "ops/runbook", Version: "2.0.0", Layer: "org"},
		{ArtifactID: "ops/runbook", Version: "1.0.0", Layer: "bob-notes"},
		{ArtifactID: "ops/runbook", Version: "3.0.0", Layer: "bob-notes"},
		{ArtifactID: "bob/own", Version: "1.0.0", Layer: "bob-notes"},
	} {
		m.TenantID, m.Type, m.Description = "t", "agent", "runbook for the service"
		m.Frontmatter = []byte("---\ntype: agent\nversion: " + m.Version + "\ndescription: " + m.Description +
			"\nsensitivity: low\ntags: [" + m.Layer + "]\n---\n\nbody\n")
		m.ContentHash = "sha256:" + version.CanonicalContentHash(m.Frontmatter, nil, nil)
		m.IngestedAt = at.Add(time.Duration(i) * time.Minute)
		if err := st.PutManifest(ctx, m); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
	}
	reg, err := core.New(st, "t", nil).WithLayerRows(ctx, "t")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	return reg
}

// precView renders what caller is served of ops/runbook: the latest load, the
// pinned loads of 1.0.0 and 3.0.0, and the search results, each as
// "<layer> <version>" or "-".
func precView(t *testing.T, reg *core.Registry, caller layer.Identity, asAdmin bool) string {
	t.Helper()
	ctx := context.Background()
	var parts []string
	for _, v := range []string{"", "1.0.0", "3.0.0"} {
		res, err := reg.LoadArtifact(ctx, caller, "ops/runbook", core.LoadArtifactOptions{Version: v, AsAdmin: asAdmin})
		switch {
		case errors.Is(err, core.ErrNotFound):
			parts = append(parts, "-")
		case err != nil:
			t.Fatalf("LoadArtifact(%q): %v", v, err)
		default:
			parts = append(parts, res.Layer+" "+res.Version)
		}
	}
	res, err := reg.SearchArtifacts(ctx, caller, core.SearchArtifactsOptions{AsAdmin: asAdmin})
	if err != nil {
		t.Fatalf("SearchArtifacts: %v", err)
	}
	var ids []string
	for _, d := range res.Results {
		ids = append(ids, d.ID+"@"+d.Version)
	}
	sort.Strings(ids)
	return strings.Join(parts, " | ") + " | " + strings.Join(ids, ",")
}

// Spec: §4.6 (Collisions, Read-time precedence) — when an admin-defined layer
// the caller sees contributes a row of an ID, no read path serves that caller
// the ID from a user-defined layer, at latest or at a pinned version. A layer
// the caller does not see withholds nothing, and the bypass reads and the
// admin diagnostic override see every layer.
func TestReadTimePrecedence_AdminLayerWins(t *testing.T) {
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	root := layer.Identity{Sub: "root", IsAuthenticated: true}
	public := layer.Identity{IsPublic: true}
	taken := "org 2.0.0 | - | - | bob/own@1.0.0,ops/runbook@2.0.0"
	for _, tc := range []struct {
		name    string
		vis     store.LayerConfig
		caller  layer.Identity
		asAdmin bool
		want    string
	}{
		{"owner sees the admin layer", store.LayerConfig{Organization: true}, bob, false, taken},
		{"owner does not see the admin layer", store.LayerConfig{Groups: []string{"finance"}}, bob,
			false, "bob-notes 3.0.0 | bob-notes 1.0.0 | bob-notes 3.0.0 | bob/own@1.0.0,ops/runbook@3.0.0"},
		{"public mode", store.LayerConfig{Groups: []string{"finance"}}, public, false, taken},
		{"admin override", store.LayerConfig{Groups: []string{"finance"}}, root, true, taken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := precView(t, precFixture(t, tc.vis), tc.caller, tc.asAdmin); got != tc.want {
				t.Errorf("served %q, want %q", got, tc.want)
			}
		})
	}
}

// Spec: §4.7.6 — rows of two layers can carry one content hash under two
// registry-assigned versions, and a sha256: pin then selects the most recently
// ingested of them, whatever order the store lists them in.
func TestContentPin_SelectsTheMostRecentMatch(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for i, id := range []string{"a", "b"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", Order: i + 1, Organization: true}); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
	}
	skill := []byte("---\nname: plan\ndescription: The quarterly plan.\n---\n\nbody\n")
	hash := "sha256:" + version.CanonicalContentHash(nil, skill, nil)
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	for _, r := range []struct {
		layer, version string
		at             time.Time
	}{{"b", "0.0.0-auto.1", at.Add(time.Hour)}, {"a", "0.0.0-auto.0", at}} {
		if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "ops/plan", Version: r.version,
			Layer: r.layer, Type: "skill", SkillRaw: skill, ContentHash: hash, IngestedAt: r.at}); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
	}
	reg, err := core.New(st, "t", nil).WithLayerRows(ctx, "t")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	for range 20 {
		res, err := reg.LoadArtifact(ctx, layer.Identity{Sub: "carol", IsAuthenticated: true}, "ops/plan", core.LoadArtifactOptions{Version: hash})
		if err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		if res.Layer != "b" || res.Version != "0.0.0-auto.1" {
			t.Fatalf("pin selected %s@%s, want b@0.0.0-auto.1", res.Layer, res.Version)
		}
	}
}
