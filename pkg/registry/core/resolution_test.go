package core_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// The §4.6 example tenant: alice and bob are members of acme-finance, carol is
// a verified member outside that group, dave sends no credential, and erin is
// a tenant admin with no group membership. Every copy of the ID holds its own
// versions, because the store still refuses one (artifact_id, version) in two
// layers; such copies exist today through restores and concurrent first
// ingests.
const (
	resID      = "finance/ap/pay-invoice"
	resTenant  = "acme"
	resFinance = "acme-finance"
)

var resCallers = map[string]layer.Identity{
	"alice": {Sub: "alice", Groups: []string{resFinance}, IsAuthenticated: true},
	"bob":   {Sub: "bob", Groups: []string{resFinance}, IsAuthenticated: true},
	"carol": {Sub: "carol", IsAuthenticated: true},
	"dave":  {},
	"erin":  {Sub: "erin", IsAuthenticated: true},
	"anon":  {IsPublic: true},
}

var resBase = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

// resRow stores one row of id in layerID at ver, ingested hours after
// resBase, and returns it.
func resRow(t *testing.T, st store.Store, layerID, id, ver string, hours int, mutate ...func(*store.ManifestRecord)) store.ManifestRecord {
	t.Helper()
	m := store.ManifestRecord{
		TenantID: resTenant, ArtifactID: id, Version: ver, Layer: layerID, Type: "agent",
		Description: "Pay an invoice.", IngestedAt: resBase.Add(time.Duration(hours) * time.Hour),
	}
	for _, f := range mutate {
		f(&m)
	}
	m.Frontmatter = []byte(fmt.Sprintf("---\ntype: agent\nversion: %s\ndescription: %s\ndeprecated: %t\n---\n\n%s body\n",
		ver, m.Description, m.Deprecated, layerID))
	m.ContentHash = "sha256:" + version.CanonicalContentHash(m.Frontmatter, nil, nil)
	if err := st.PutManifest(context.Background(), m); err != nil {
		t.Fatalf("PutManifest %s %s@%s: %v", layerID, id, ver, err)
	}
	return m
}

func resLayer(t *testing.T, st store.Store, cfg store.LayerConfig) {
	t.Helper()
	cfg.TenantID = resTenant
	if cfg.SourceType == "" {
		cfg.SourceType = "local"
	}
	if cfg.UserDefined {
		cfg.Users = []string{cfg.Owner}
	}
	if err := st.PutLayerConfig(context.Background(), cfg); err != nil {
		t.Fatalf("PutLayerConfig %s: %v", cfg.ID, err)
	}
}

// resWorld is the §4.6 example: org-defaults and team-finance are
// admin-defined, alice-personal and bob-personal user-defined. bobCopy adds a
// copy of the ID to bob-personal, and erinCopy registers erin-personal with a
// copy of its own.
type resWorld struct {
	bobCopy, erinCopy bool
}

func newResRegistry(t *testing.T, w resWorld) (*core.Registry, store.Store) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: "erin", OrgID: resTenant}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	resLayer(t, st, store.LayerConfig{ID: "org-defaults", Order: 1, Organization: true})
	resLayer(t, st, store.LayerConfig{ID: "team-finance", Order: 2, Groups: []string{resFinance}})
	// Both personal layers store one order, so they rank by layer ID.
	resLayer(t, st, store.LayerConfig{ID: "alice-personal", Order: 1, UserDefined: true, Owner: "alice"})
	resLayer(t, st, store.LayerConfig{ID: "bob-personal", Order: 1, UserDefined: true, Owner: "bob"})
	resRow(t, st, "org-defaults", resID, "1.0.0", 0)
	resRow(t, st, "team-finance", resID, "1.2.0", 1)
	resRow(t, st, "alice-personal", resID, "1.3.0", 2)
	resRow(t, st, "bob-personal", "bob/notes", "0.1.0", 0)
	if w.bobCopy {
		resRow(t, st, "bob-personal", resID, "1.4.0", 3)
	}
	if w.erinCopy {
		resLayer(t, st, store.LayerConfig{ID: "erin-personal", Order: 1, UserDefined: true, Owner: "erin"})
		resRow(t, st, "erin-personal", resID, "0.9.0", 4)
	}
	reg, err := core.New(st, resTenant, nil).WithLayerRows(ctx, resTenant)
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	return reg, st
}

// resServed renders a load as "<layer> <version> [<overrides>]" or "-" for
// registry.not_found.
func resServed(t *testing.T, reg *core.Registry, caller string, opts core.LoadArtifactOptions) string {
	t.Helper()
	res, err := reg.LoadArtifact(context.Background(), resCallers[caller], resID, opts)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return "-"
	case err != nil:
		t.Fatalf("%s LoadArtifact(%+v): %v", caller, opts, err)
	}
	return res.Layer + " " + res.Version + " [" + strings.Join(res.Overrides, ",") + "]"
}

// Spec: §4.6 (Resolution order, Same-ID copies, Layers the caller does not
// own, Layer-qualified reads), §4.7.2, §4.7.6 (Resolution within one layer)
// — the example table of §4.6: each caller is served the copy of the first
// layer of its resolution order that holds the ID, its own personal layers
// first, then the admin-defined layers, then every other personal layer; the
// version resolves within that layer, so a pin it cannot meet is not found
// while another visible layer meets it; overrides lists the visible layers
// below, highest first, and is absent on a qualified read.
func TestResolution_ExampleTable(t *testing.T) {
	t.Parallel()
	reg, _ := newResRegistry(t, resWorld{})
	for _, c := range []struct {
		caller string
		opts   core.LoadArtifactOptions
		want   string
	}{
		{"alice", core.LoadArtifactOptions{}, "alice-personal 1.3.0 [team-finance,org-defaults]"},
		{"alice", core.LoadArtifactOptions{Version: "1.2.0"}, "-"},
		{"alice", core.LoadArtifactOptions{Version: "1.x"}, "alice-personal 1.3.0 [team-finance,org-defaults]"},
		{"alice", core.LoadArtifactOptions{Layer: "team-finance", Version: "1.2.0"}, "team-finance 1.2.0 []"},
		{"bob", core.LoadArtifactOptions{}, "team-finance 1.2.0 [org-defaults]"},
		{"bob", core.LoadArtifactOptions{Version: "1.0.0"}, "-"},
		{"bob", core.LoadArtifactOptions{Layer: "alice-personal"}, "-"},
		{"carol", core.LoadArtifactOptions{}, "org-defaults 1.0.0 []"},
		{"carol", core.LoadArtifactOptions{Layer: "team-finance"}, "-"},
		{"dave", core.LoadArtifactOptions{}, "-"},
		{"erin", core.LoadArtifactOptions{}, "org-defaults 1.0.0 []"},
		{"erin", core.LoadArtifactOptions{AsAdmin: true}, "team-finance 1.2.0 [org-defaults,alice-personal]"},
		{"erin", core.LoadArtifactOptions{AsAdmin: true, Version: "1.3.0"}, "-"},
		{"erin", core.LoadArtifactOptions{AsAdmin: true, Layer: "alice-personal"}, "alice-personal 1.3.0 []"},
	} {
		if got := resServed(t, reg, c.caller, c.opts); got != c.want {
			t.Errorf("%s %+v served %q, want %q", c.caller, c.opts, got, c.want)
		}
	}
}

// Spec: §4.6 (Layers the caller does not own), §4.7.2 — an admin reading with
// the diagnostic override sees the personal layers of several users, all
// below the admin-defined layers and ordered among themselves by stored order
// and then by layer ID, the greater ID higher; the admin's own personal layer
// stays above the admin-defined layers and serves the admin.
func TestResolution_AdminOverrideWithPersonalCopies(t *testing.T) {
	t.Parallel()
	reg, _ := newResRegistry(t, resWorld{bobCopy: true})
	if got, want := resServed(t, reg, "erin", core.LoadArtifactOptions{AsAdmin: true}),
		"team-finance 1.2.0 [org-defaults,bob-personal,alice-personal]"; got != want {
		t.Errorf("erin with the override served %q, want %q", got, want)
	}
	if got, want := resServed(t, reg, "bob", core.LoadArtifactOptions{}), "bob-personal 1.4.0 [team-finance,org-defaults]"; got != want {
		t.Errorf("bob served %q, want %q", got, want)
	}

	own, _ := newResRegistry(t, resWorld{bobCopy: true, erinCopy: true})
	if got, want := resServed(t, own, "erin", core.LoadArtifactOptions{AsAdmin: true}),
		"erin-personal 0.9.0 [team-finance,org-defaults,bob-personal,alice-personal]"; got != want {
		t.Errorf("erin with her own copy served %q, want %q", got, want)
	}
	if got, want := resServed(t, own, "erin", core.LoadArtifactOptions{}), "erin-personal 0.9.0 [org-defaults]"; got != want {
		t.Errorf("erin without the override served %q, want %q", got, want)
	}
}

// Spec: §4.6 (Public-mode bypass, No-identity bypass, Layers the caller does
// not own, Resolution order) — under a bypass every caller resolves as
// anonymous-public, owns no layer, and sees every layer, so every
// user-defined layer ranks below the admin-defined layers and the empty layer
// of rows an earlier release stored with no layer ranks last.
func TestResolution_BypassRanksPersonalLayersBelowAdminLayers(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{bobCopy: true})
	if got, want := resServed(t, reg, "anon", core.LoadArtifactOptions{}),
		"team-finance 1.2.0 [org-defaults,bob-personal,alice-personal]"; got != want {
		t.Errorf("bypass caller served %q, want %q", got, want)
	}
	// An ID that only the empty layer and a personal layer hold is served
	// from the personal layer, and one only the empty layer holds is served
	// from it with no layer named.
	resRow(t, st, "", "legacy/old", "0.1.0", 9)
	resRow(t, st, "alice-personal", "legacy/old", "0.2.0", 0)
	resRow(t, st, "", "legacy/only", "0.1.0", 0)
	for id, want := range map[string]string{"legacy/old": "alice-personal 0.2.0 []", "legacy/only": " 0.1.0 []"} {
		res, err := reg.LoadArtifact(context.Background(), resCallers["anon"], id, core.LoadArtifactOptions{})
		if err != nil {
			t.Fatalf("LoadArtifact(%s): %v", id, err)
		}
		if got := res.Layer + " " + res.Version + " [" + strings.Join(res.Overrides, ",") + "]"; got != want {
			t.Errorf("bypass load of %s served %q, want %q", id, got, want)
		}
	}
}

// Spec: §4.6 (Resolution order) — a registry whose store keeps no layer rows
// names no layer, so every row's layer is unlisted: such layers rank by ID,
// the greater ID higher, above the empty layer, so the order is total.
func TestResolution_UnlistedLayersRankByID(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: resTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	resRow(t, st, "a-layer", resID, "2.0.0", 5)
	resRow(t, st, "", resID, "3.0.0", 6)
	resRow(t, st, "b-layer", resID, "1.0.0", 0)
	reg := core.New(st, resTenant, nil)
	if got, want := resServed(t, reg, "anon", core.LoadArtifactOptions{}), "b-layer 1.0.0 [a-layer]"; got != want {
		t.Errorf("served %q, want %q", got, want)
	}
}

// Spec: §4.6 (Resolution order) — two layers of one class that store one
// order rank by layer ID compared byte by byte, the greater ID higher, and a
// higher stored order ranks above both. The pair a0 and a.b orders one way
// byte by byte ('0' is 0x30 and '.' is 0x2e) and the other way under a
// collation that ignores punctuation (a0 before ab), so a store or a sort
// that compares by collation fails here.
func TestResolution_EqualOrdersRankByLayerID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	resLayer(t, st, store.LayerConfig{ID: "a.b", Order: 5, Organization: true})
	resLayer(t, st, store.LayerConfig{ID: "a0", Order: 5, Organization: true})
	resLayer(t, st, store.LayerConfig{ID: "beta", Order: 4, Organization: true})
	resRow(t, st, "a.b", resID, "1.0.0", 3)
	resRow(t, st, "a0", resID, "2.0.0", 1)
	resRow(t, st, "beta", resID, "3.0.0", 9)
	reg, err := core.New(st, resTenant, nil).WithLayerRows(ctx, resTenant)
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	if got, want := resServed(t, reg, "carol", core.LoadArtifactOptions{}), "a0 2.0.0 [a.b,beta]"; got != want {
		t.Errorf("served %q, want %q", got, want)
	}
}

// Spec: §4.6 (Resolution order), §6.3.1, §4.7.1 — the visible set expands
// groups through the directory of the tenant the request routes to, so one
// caller resolves to different serving layers in two tenants whose
// directories differ, and a qualifier never reaches another tenant's layer.
func TestResolution_SCIMGroupsOfTheRoutedTenant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	for _, tenant := range []string{"acme", "globex"} {
		if err := st.CreateTenant(ctx, store.Tenant{ID: tenant}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		for i, cfg := range []store.LayerConfig{
			{ID: "org-defaults", Organization: true},
			{ID: "team-finance", Groups: []string{resFinance}},
		} {
			cfg.TenantID, cfg.SourceType, cfg.Order = tenant, "local", i+1
			if err := st.PutLayerConfig(ctx, cfg); err != nil {
				t.Fatalf("PutLayerConfig: %v", err)
			}
		}
	}
	put := func(tenant, layerID, ver string, hours int) {
		m := store.ManifestRecord{TenantID: tenant, ArtifactID: resID, Version: ver, Layer: layerID, Type: "agent",
			IngestedAt:  resBase.Add(time.Duration(hours) * time.Hour),
			Frontmatter: []byte("---\ntype: agent\nversion: " + ver + "\n---\n\n" + tenant + layerID + "\n")}
		m.ContentHash = "sha256:" + version.CanonicalContentHash(m.Frontmatter, nil, nil)
		if err := st.PutManifest(ctx, m); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
	}
	put("acme", "org-defaults", "1.0.0", 0)
	put("acme", "team-finance", "1.2.0", 1)
	put("globex", "org-defaults", "5.0.0", 0)
	put("globex", "team-finance", "5.2.0", 1)
	reg, err := core.New(st, "acme", nil).WithLayerRows(ctx, "acme")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	reg = reg.WithGroupResolver(func(_ context.Context, tenant, group string) []string {
		if tenant == "acme" && group == resFinance {
			return []string{"carol"}
		}
		return nil
	})
	carol := resCallers["carol"]
	for tenant, want := range map[string]string{
		"acme":   "team-finance 1.2.0 [org-defaults]",
		"globex": "org-defaults 5.0.0 []",
	} {
		res, err := reg.LoadArtifact(core.ContextWithTenant(ctx, tenant), carol, resID, core.LoadArtifactOptions{})
		if err != nil {
			t.Fatalf("%s: LoadArtifact: %v", tenant, err)
		}
		if got := res.Layer + " " + res.Version + " [" + strings.Join(res.Overrides, ",") + "]"; got != want {
			t.Errorf("carol in %s served %q, want %q", tenant, got, want)
		}
	}
}

// Spec: §4.7.6 (Resolution within one layer), §4.6 — a sha256: pin selects
// the serving layer's version that carries the hash, so a hash that only a
// lower layer's copy carries is not found.
func TestResolution_ContentPinWithinTheServingLayer(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{})
	team, _ := st.GetManifest(context.Background(), resTenant, "team-finance", resID, "1.2.0")
	org, _ := st.GetManifest(context.Background(), resTenant, "org-defaults", resID, "1.0.0")
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Version: team.ContentHash}); got != "team-finance 1.2.0 [org-defaults]" {
		t.Errorf("bob pinned to the serving copy's hash: %q", got)
	}
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Version: org.ContentHash}); got != "-" {
		t.Errorf("bob pinned to the overridden copy's hash: %q, want registry.not_found", got)
	}
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Layer: "org-defaults", Version: org.ContentHash}); got != "org-defaults 1.0.0 []" {
		t.Errorf("bob pinned to org-defaults' hash in its layer: %q", got)
	}
}

// Spec: §4.7.6 — resolution compares a content pin's digits in lowercase, so
// a pin written in uppercase selects the version the lowercase pin selects,
// on a load that names no layer and on one that names the layer.
func TestResolution_UppercaseContentPin(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{})
	team, _ := st.GetManifest(context.Background(), resTenant, "team-finance", resID, "1.2.0")
	org, _ := st.GetManifest(context.Background(), resTenant, "org-defaults", resID, "1.0.0")
	upper := func(h string) string { return "sha256:" + strings.ToUpper(strings.TrimPrefix(h, "sha256:")) }
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Version: upper(team.ContentHash)}); got != "team-finance 1.2.0 [org-defaults]" {
		t.Errorf("bob pinned to the serving copy's hash in uppercase: %q", got)
	}
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{Layer: "org-defaults", Version: upper(org.ContentHash)}); got != "org-defaults 1.0.0 []" {
		t.Errorf("bob pinned to org-defaults' hash in uppercase in its layer: %q", got)
	}
}

// Spec: §4.7.4, §4.7.6 — the warning on a `latest` load names the newest
// version of the layer that serves the load: a deprecated newest version of
// an overridden copy warns no one, and the serving layer's own deprecated
// newest version warns while the load serves an older version of that layer.
func TestResolution_DeprecationOfTheServingLayer(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{})
	resRow(t, st, "team-finance", resID, "1.2.5", 5, func(m *store.ManifestRecord) { m.Deprecated = true })
	bob, err := reg.LoadArtifact(context.Background(), resCallers["bob"], resID, core.LoadArtifactOptions{})
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	if bob.Version != "1.2.0" || !strings.Contains(bob.DeprecationWarning, "1.2.5") {
		t.Errorf("bob served %s with warning %q, want 1.2.0 warning of 1.2.5", bob.Version, bob.DeprecationWarning)
	}
	alice, err := reg.LoadArtifact(context.Background(), resCallers["alice"], resID, core.LoadArtifactOptions{})
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	if alice.Layer != "alice-personal" || alice.DeprecationWarning != "" {
		t.Errorf("alice served %s from %s with warning %q, want alice-personal with none", alice.Version, alice.Layer, alice.DeprecationWarning)
	}
}

// Spec: §4.7.6 (session consistency), §4.6 (Changes of the serving layer) — a
// session records the serving layer and the version, keeps serving that pair
// after a higher-precedence layer of the caller gains the ID, with the
// overrides of the pinned copy, resolves afresh and records the new pair when
// the pinned layer leaves the view, and a load that names a layer neither
// reuses nor records the pair.
func TestResolution_SessionPinsTheLayerAndVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg, st := newResRegistry(t, resWorld{})
	session := core.LoadArtifactOptions{SessionID: "s-1"}
	if got := resServed(t, reg, "bob", session); got != "team-finance 1.2.0 [org-defaults]" {
		t.Fatalf("first session load served %q", got)
	}
	resRow(t, st, "bob-personal", resID, "1.4.0", 3)
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{}); got != "bob-personal 1.4.0 [team-finance,org-defaults]" {
		t.Errorf("bare load after bob-personal gained the ID served %q", got)
	}
	if got := resServed(t, reg, "bob", session); got != "team-finance 1.2.0 [org-defaults]" {
		t.Errorf("session load after bob-personal gained the ID served %q, want the pinned team-finance 1.2.0", got)
	}
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{SessionID: "s-1", Layer: "bob-personal"}); got != "bob-personal 1.4.0 []" {
		t.Errorf("qualified session load served %q", got)
	}
	if got := resServed(t, reg, "bob", session); got != "team-finance 1.2.0 [org-defaults]" {
		t.Errorf("session load after a qualified load served %q, want the pinned pair", got)
	}
	// team-finance leaves bob's view, so the session resolves afresh, records
	// the new pair, and keeps it once team-finance returns.
	if err := st.DeleteLayerConfig(ctx, resTenant, "team-finance"); err != nil {
		t.Fatalf("DeleteLayerConfig: %v", err)
	}
	if got := resServed(t, reg, "bob", session); got != "bob-personal 1.4.0 [org-defaults]" {
		t.Errorf("session load after team-finance left the view served %q", got)
	}
	if err := st.RestoreLayerConfig(ctx, resTenant, "team-finance"); err != nil {
		t.Fatalf("RestoreLayerConfig: %v", err)
	}
	if got := resServed(t, reg, "bob", session); got != "bob-personal 1.4.0 [team-finance,org-defaults]" {
		t.Errorf("session load after team-finance returned served %q, want the re-recorded bob-personal pair", got)
	}
}

// Spec: §4.7.6 — a pin the per-tenant limit evicts resolves `latest` afresh
// and records the new pair, so the session can move to another layer's copy.
func TestResolution_EvictedSessionPinMovesToTheServingLayer(t *testing.T) {
	t.Parallel()
	reg, st := newResRegistry(t, resWorld{})
	reg = reg.WithSessionPinBounds(core.SessionPinBounds{Limit: 1})
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{SessionID: "s-1"}); got != "team-finance 1.2.0 [org-defaults]" {
		t.Fatalf("first session load served %q", got)
	}
	resRow(t, st, "bob-personal", resID, "1.4.0", 3)
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{SessionID: "s-1"}); got != "team-finance 1.2.0 [org-defaults]" {
		t.Fatalf("session load before the eviction served %q", got)
	}
	// Another session's pin evicts s-1's pin under the limit of one.
	resServed(t, reg, "carol", core.LoadArtifactOptions{SessionID: "s-2"})
	if got := resServed(t, reg, "bob", core.LoadArtifactOptions{SessionID: "s-1"}); got != "bob-personal 1.4.0 [team-finance,org-defaults]" {
		t.Errorf("session load after the eviction served %q, want bob-personal 1.4.0", got)
	}
}

// Spec: §4.7.6 — a pinned pair is served only while its row is servable: when
// the pinned layer stays in the view but no longer serves the pinned version,
// the lookup resolves `latest` afresh and records the new pair.
func TestResolution_SessionPinOfARemovedVersionResolvesAfresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg, st := newResRegistry(t, resWorld{})
	session := core.LoadArtifactOptions{SessionID: "s-1"}
	if got := resServed(t, reg, "bob", session); got != "team-finance 1.2.0 [org-defaults]" {
		t.Fatalf("first session load served %q", got)
	}
	if err := st.SoftDeleteArtifacts(ctx, resTenant, "team-finance", []string{resID}, resBase.Add(5*time.Hour), ""); err != nil {
		t.Fatalf("SoftDeleteArtifacts: %v", err)
	}
	resRow(t, st, "team-finance", resID, "1.2.1", 6)
	if got := resServed(t, reg, "bob", session); got != "team-finance 1.2.1 [org-defaults]" {
		t.Errorf("session load after the pinned version left served %q, want team-finance 1.2.1", got)
	}
}
