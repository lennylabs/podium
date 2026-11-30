package integration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// duSkill is a SKILL.md for a package directory named name.
func duSkill(name string) string {
	return "---\nname: " + name + "\ndescription: Quarterly plan for the internal reorganization.\n---\n\nBody.\n"
}

// duStores returns a fresh memory store and a fresh SQLite store, each with
// tenant t and two admin-defined layers: org, which every authenticated
// caller sees, and fin, which only the finance group sees.
func duStores(t *testing.T) map[string]store.Store {
	t.Helper()
	sq, err := store.OpenSQLite(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	out := map[string]store.Store{"memory": store.NewMemory(), "sqlite": sq}
	ctx := context.Background()
	for _, st := range out {
		if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		for i, cfg := range []store.LayerConfig{
			{ID: "org", Organization: true},
			{ID: "fin", Groups: []string{"finance"}},
		} {
			cfg.TenantID, cfg.Order, cfg.SourceType = "t", i+1, "local"
			if err := st.PutLayerConfig(ctx, cfg); err != nil {
				t.Fatalf("PutLayerConfig: %v", err)
			}
		}
	}
	return out
}

// duIngest ingests tree as layerID and returns the result.
func duIngest(t *testing.T, st store.Store, layerID string, tree map[string]string) *ingest.Result {
	t.Helper()
	dir := t.TempDir()
	for p, src := range tree {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	claim, _, _, err := ingest.ClaimLayer(ctx, st, "t", layerID)
	if err != nil {
		t.Fatalf("ClaimLayer: %v", err)
	}
	res, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: layerID, Files: os.DirFS(dir),
		IngestClaim: claim, Linter: lint.NewIngestLinter(true)})
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	return res
}

// duView reports what caller sees of the _internal subtree: whether
// load_domain resolves _internal, whether the root lists it, and whether
// search_domains returns _internal/plans.
func duView(t *testing.T, st store.Store, caller layer.Identity) (loads, listed, searched bool) {
	t.Helper()
	ctx := context.Background()
	reg, err := core.New(st, "t", nil).WithLayerRows(ctx, "t")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	_, err = reg.LoadDomain(ctx, caller, "_internal", core.LoadDomainOptions{})
	switch {
	case err == nil:
		loads = true
	case !errors.Is(err, core.ErrDomainNotFound):
		t.Fatalf("LoadDomain(_internal): %v", err)
	}
	root, err := reg.LoadDomain(ctx, caller, "", core.LoadDomainOptions{})
	if err != nil {
		t.Fatalf("LoadDomain(root): %v", err)
	}
	for _, s := range root.Subdomains {
		listed = listed || s.Path == "_internal"
	}
	found, err := reg.SearchDomains(ctx, caller, core.SearchDomainsOptions{})
	if err != nil {
		t.Fatalf("SearchDomains: %v", err)
	}
	for _, d := range found.Domains {
		searched = searched || d.Path == "_internal/plans"
	}
	return loads, listed, searched
}

// duUnparseableAdvisory reports whether res carries the §4.5.1 warning for
// the domain at path.
func duUnparseableAdvisory(res *ingest.Result, path string) bool {
	for _, d := range res.Advisories {
		if d.Code == "lint.domain_unparseable" && d.ArtifactID == path && d.Severity == lint.SeverityWarning {
			return true
		}
	}
	return false
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse), §4.5.3 — an unlisted
// DOMAIN.md that stops parsing keeps its folder and subtree hidden from
// load_domain and search_domains, and the cycle that stores it reports the
// lint.domain_unparseable warning naming the folder. The variants are a
// quoted "true", a YAML error in another field, an empty unlisted, and a
// file with no frontmatter.
func TestDomainUnparseable_HiddenAndReported(t *testing.T) {
	carol := layer.Identity{Sub: "carol", IsAuthenticated: true}
	for _, tc := range []struct{ name, domain string }{
		{"quoted true", "---\nunlisted: \"true\"\ndescription: internal\n---\n"},
		{"error elsewhere", "---\nunlisted: true\ndescription: [unterminated\n---\n"},
		{"empty unlisted", "---\nunlisted:\n---\n"},
		{"no frontmatter", "Internal plans.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, st := range duStores(t) {
				t.Run(name, func(t *testing.T) {
					tree := map[string]string{
						"_internal/DOMAIN.md":        "---\nunlisted: true\n---\n",
						"_internal/plans/DOMAIN.md":  "---\ndescription: internal plans\n---\n",
						"_internal/plans/a/SKILL.md": duSkill("a"),
						"_internal/plans/b/SKILL.md": duSkill("b"),
						"public/c/SKILL.md":          duSkill("c"),
					}
					if res := duIngest(t, st, "org", tree); duUnparseableAdvisory(res, "_internal") {
						t.Fatalf("well-formed DOMAIN.md drew the warning: %+v", res.Advisories)
					}
					tree["_internal/DOMAIN.md"] = tc.domain
					if res := duIngest(t, st, "org", tree); !duUnparseableAdvisory(res, "_internal") {
						t.Errorf("advisories = %+v, want lint.domain_unparseable for _internal", res.Advisories)
					}
					if loads, listed, searched := duView(t, st, carol); loads || listed || searched {
						t.Errorf("_internal: load_domain=%v root-listed=%v search_domains(_internal/plans)=%v, want all hidden", loads, listed, searched)
					}
				})
			}
		})
	}
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse), §4.5.4 — under the
// cross-layer merge, a DOMAIN.md that does not parse hides the path from a
// caller who sees its layer, whatever another layer's DOMAIN.md for the path
// sets, and hides nothing from a caller who does not see that layer.
func TestDomainUnparseable_CrossLayerMerge(t *testing.T) {
	carol := layer.Identity{Sub: "carol", IsAuthenticated: true}
	dave := layer.Identity{Sub: "dave", IsAuthenticated: true, Groups: []string{"finance"}}
	for name, st := range duStores(t) {
		t.Run(name, func(t *testing.T) {
			duIngest(t, st, "org", map[string]string{
				"_internal/DOMAIN.md":        "---\ndescription: internal\n---\n",
				"_internal/plans/DOMAIN.md":  "---\ndescription: internal plans\n---\n",
				"_internal/plans/a/SKILL.md": duSkill("a"),
				"_internal/plans/b/SKILL.md": duSkill("b"),
			})
			duIngest(t, st, "fin", map[string]string{"_internal/DOMAIN.md": "---\nunlisted: 1\n---\n"})
			if loads, listed, _ := duView(t, st, dave); loads || listed {
				t.Errorf("dave (sees fin): load_domain=%v root-listed=%v, want hidden", loads, listed)
			}
			if loads, listed, searched := duView(t, st, carol); !loads || !listed || !searched {
				t.Errorf("carol (does not see fin): load_domain=%v root-listed=%v search=%v, want visible", loads, listed, searched)
			}
		})
	}
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse) — a misspelled unlisted key
// parses and sets nothing, so the folder stays listed, and the cycle reports
// the key with the lint.domain_unknown_field warning.
func TestDomainUnparseable_MisspelledKeyIsReported(t *testing.T) {
	carol := layer.Identity{Sub: "carol", IsAuthenticated: true}
	for name, st := range duStores(t) {
		t.Run(name, func(t *testing.T) {
			res := duIngest(t, st, "org", map[string]string{
				"_internal/DOMAIN.md":        "---\nUnlisted: true\n---\n",
				"_internal/plans/DOMAIN.md":  "---\ndescription: internal plans\n---\n",
				"_internal/plans/a/SKILL.md": duSkill("a"),
				"_internal/plans/b/SKILL.md": duSkill("b"),
			})
			reported := false
			for _, d := range res.Advisories {
				if d.Code == "lint.domain_unknown_field" && d.ArtifactID == "_internal" && strings.Contains(d.Message, "Unlisted") {
					reported = true
				}
			}
			if !reported {
				t.Errorf("advisories = %+v, want lint.domain_unknown_field for _internal naming Unlisted", res.Advisories)
			}
			if loads, _, _ := duView(t, st, carol); !loads {
				t.Errorf("_internal is hidden, want it listed: a misspelled key sets nothing")
			}
		})
	}
}
