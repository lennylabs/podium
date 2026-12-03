package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// listingRow is one stored version of a domain-listing fixture.
type listingRow struct {
	layer, id, version string
	typ                string
	name               string
	desc               string
	tags               []string
	deprecated         bool
	// at orders ingest: a larger value is ingested later.
	at int
}

// listingWorld is a domain-listing fixture: its rows, its DOMAIN.md records
// keyed by "layer\x00path", and its layers. Layers default to one public
// layer L1.
type listingWorld struct {
	rows    []listingRow
	domains map[string]string
	layers  []layer.Layer
}

var listingBase = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// seedListing writes w into st and returns a registry over it.
func seedListing(t *testing.T, st store.Store, w listingWorld) *core.Registry {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for _, r := range w.rows {
		lay := r.layer
		if lay == "" {
			lay = "L1"
		}
		ver := r.version
		if ver == "" {
			ver = "1.0.0"
		}
		typ := r.typ
		if typ == "" {
			typ = "skill"
		}
		desc := r.desc
		if desc == "" {
			desc = "about " + r.id
		}
		if err := st.PutManifest(ctx, store.ManifestRecord{
			TenantID: "t", ArtifactID: r.id, Version: ver, ContentHash: "sha256:" + lay + r.id + ver,
			Type: typ, Name: r.name, Description: desc, Tags: r.tags, Layer: lay, Deprecated: r.deprecated,
			IngestedAt: listingBase.Add(time.Duration(r.at) * time.Minute),
		}); err != nil {
			t.Fatalf("PutManifest %s@%s: %v", r.id, ver, err)
		}
	}
	for key, raw := range w.domains {
		lay, path, _ := strings.Cut(key, "\x00")
		if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: lay, Path: path, Raw: []byte(raw)}, ""); err != nil {
			t.Fatalf("PutDomain %s: %v", key, err)
		}
	}
	layers := w.layers
	if layers == nil {
		layers = []layer.Layer{{ID: "L1", Visibility: layer.Visibility{Public: true}, Precedence: 1}}
	}
	return core.New(st, "t", layers)
}

// foldWorld exercises the direct and subtree sets of x:
//
//   - x holds x/a1 and x/excl, which its exclude: removes, imports y/ext and
//     x/big/b1, features x/a1 and x/big/b2, and folds a subdomain whose count
//     is below 6.
//   - x/s holds x/s/keep and x/s/gone, which its own exclude: removes. Its
//     unlisted folder x/s/u holds x/s/u/hidden, which nothing imports, and
//     x/s/u/imported, which the listed x/s/t imports. x/s counts 5 and folds.
//   - x/big holds six artifacts, features x/big/b3, and does not fold.
func foldWorld() listingWorld {
	ids := []string{
		"x/a1", "x/excl",
		"x/s/keep", "x/s/gone", "x/s/u/hidden", "x/s/u/imported", "x/s/t/t1",
		"x/big/b1", "x/big/b2", "x/big/b3", "x/big/b4", "x/big/b5", "x/big/b6",
		"y/ext",
	}
	w := listingWorld{domains: map[string]string{
		"L1\x00x":     "---\ninclude:\n  - y/ext\n  - x/big/b1\nexclude:\n  - x/excl\ndiscovery:\n  fold_below_artifacts: 6\n  featured:\n    - x/a1\n    - x/big/b2\n---\n",
		"L1\x00x/s":   "---\nexclude:\n  - x/s/gone\n---\n",
		"L1\x00x/s/u": "---\nunlisted: true\n---\n",
		"L1\x00x/s/t": "---\ninclude:\n  - x/s/u/imported\n---\n",
		"L1\x00x/big": "---\ndiscovery:\n  featured:\n    - x/big/b3\n---\n",
	}}
	for _, id := range ids {
		w.rows = append(w.rows, listingRow{id: id})
	}
	return w
}

func listAll(t *testing.T, reg *core.Registry, id layer.Identity, q core.DomainListingQuery) []core.DomainListingEntry {
	t.Helper()
	var out []core.DomainListingEntry
	for range 100 {
		res, err := reg.DomainListing(context.Background(), id, q)
		if err != nil {
			t.Fatalf("DomainListing(%+v): %v", q, err)
		}
		out = append(out, res.Artifacts...)
		if res.NextCursor == nil {
			return out
		}
		q.Cursor = *res.NextCursor
	}
	t.Fatalf("DomainListing(%+v) did not end", q)
	return nil
}

func listing(t *testing.T, reg *core.Registry, id layer.Identity, q core.DomainListingQuery) *core.DomainListing {
	t.Helper()
	res, err := reg.DomainListing(context.Background(), id, q)
	if err != nil {
		t.Fatalf("DomainListing(%+v): %v", q, err)
	}
	return res
}

func entryIDs(es []core.DomainListingEntry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.ID)
	}
	return out
}

func entryBy(es []core.DomainListingEntry) map[string]core.DomainListingEntry {
	out := map[string]core.DomainListingEntry{}
	for _, e := range es {
		out[e.ID] = e
	}
	return out
}

// Spec: §7.3.6 (Domain listing), §4.5.5 (Folding mechanics) — the direct set
// holds the canonical children, the imports after exclude:, and the artifacts
// a folded subdomain collapses, each folded one with its folded_from. A
// folded subdomain collapses no artifact under an unlisted folder that no
// listed domain imports and none that its own exclude: removes, and it does
// collapse an artifact of an unlisted folder that a listed domain of its
// subtree imports. The subtree set holds the artifacts of every listed domain
// below the path, leaves out the same artifacts, and lists an artifact two
// domains hold once. direct_count never exceeds subtree_count.
func TestDomainListing_DirectAndSubtreeSets(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), foldWorld())
	direct := listing(t, reg, publicID, core.DomainListingQuery{Path: "x"})
	got := entryIDs(direct.Artifacts)
	want := []string{"x/a1", "x/big/b1", "x/s/keep", "x/s/t/t1", "x/s/u/imported", "y/ext"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("direct set = %v, want %v", got, want)
	}
	folded := map[string]string{}
	for _, e := range direct.Artifacts {
		folded[e.ID] = e.FoldedFrom
		if e.Domain != "x" {
			t.Errorf("direct element %s has domain %q, want x", e.ID, e.Domain)
		}
	}
	wantFolded := map[string]string{"x/a1": "", "x/big/b1": "", "y/ext": "", "x/s/keep": "s", "x/s/t/t1": "s/t", "x/s/u/imported": "s/u"}
	if !reflect.DeepEqual(folded, wantFolded) {
		t.Errorf("folded_from = %v, want %v", folded, wantFolded)
	}

	sub := listing(t, reg, publicID, core.DomainListingQuery{Path: "x", IncludeSubdomains: true})
	got = entryIDs(sub.Artifacts)
	want = []string{"x/a1", "x/big/b1", "x/big/b2", "x/big/b3", "x/big/b4", "x/big/b5", "x/big/b6", "x/s/keep", "x/s/t/t1", "x/s/u/imported", "y/ext"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("subtree set = %v, want %v", got, want)
	}
	for _, e := range sub.Artifacts {
		if e.FoldedFrom != "" {
			t.Errorf("subtree element %s carries folded_from %q", e.ID, e.FoldedFrom)
		}
	}
	for _, res := range []*core.DomainListing{direct, sub} {
		if res.DirectCount != 6 || res.SubtreeCount != 11 || res.DirectCount > res.SubtreeCount {
			t.Errorf("counts = %d/%d, want 6/11", res.DirectCount, res.SubtreeCount)
		}
	}
	if direct.Matched != 6 || sub.Matched != 11 {
		t.Errorf("matched = %d and %d, want 6 and 11", direct.Matched, sub.Matched)
	}
}

// Spec: §7.3.6 (Domain listing) — in a listing of the subtree set each
// element's domain is the domain of its canonical home where that domain's
// direct set, taken without folding, holds it, and otherwise the first domain
// in byte-wise order whose direct set holds it.
func TestDomainListing_SubtreeDomain(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), foldWorld())
	got := map[string]string{}
	for _, e := range listing(t, reg, publicID, core.DomainListingQuery{Path: "x", IncludeSubdomains: true}).Artifacts {
		got[e.ID] = e.Domain
	}
	want := map[string]string{
		"x/a1": "x", "y/ext": "x",
		// x imports x/big/b1 and sorts first, but x/big is its home.
		"x/big/b1": "x/big", "x/big/b2": "x/big", "x/big/b3": "x/big", "x/big/b4": "x/big", "x/big/b5": "x/big", "x/big/b6": "x/big",
		"x/s/keep": "x/s", "x/s/t/t1": "x/s/t",
		// Its home x/s/u is unlisted, so the importing domain names it.
		"x/s/u/imported": "x/s/t",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("domains = %v, want %v", got, want)
	}
}

// Spec: §7.3.6 (Domain listing), §4.5.5 — featured is true exactly where the
// merged discovery.featured list of the element's domain names the artifact,
// and absent under discovery.allow_per_domain_overrides: false.
func TestDomainListing_Featured(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), foldWorld())
	featured := func(reg *core.Registry, subtree bool) []string {
		var out []string
		for _, e := range listing(t, reg, publicID, core.DomainListingQuery{Path: "x", IncludeSubdomains: subtree}).Artifacts {
			if e.Featured {
				out = append(out, e.ID)
			}
		}
		return out
	}
	if got := featured(reg, false); !reflect.DeepEqual(got, []string{"x/a1"}) {
		t.Errorf("featured in the direct set = %v, want [x/a1]", got)
	}
	// x/big/b2 is featured by x, whose list does not decide an element of
	// domain x/big.
	if got := featured(reg, true); !reflect.DeepEqual(got, []string{"x/a1", "x/big/b3"}) {
		t.Errorf("featured in the subtree set = %v, want [x/a1 x/big/b3]", got)
	}
	off := seedListing(t, store.NewMemory(), foldWorld()).WithDiscoveryDefaults(core.DiscoveryDefaults{}, false)
	if got := featured(off, false); got != nil {
		t.Errorf("featured under allow_per_domain_overrides false = %v, want none", got)
	}
	if got := featured(off, true); got != nil {
		t.Errorf("featured in the subtree set under allow_per_domain_overrides false = %v, want none", got)
	}
	raw, _ := json.Marshal(listing(t, off, publicID, core.DomainListingQuery{Path: "x"}).Artifacts[0])
	if strings.Contains(string(raw), "featured") {
		t.Errorf("an element that is not featured carries the member: %s", raw)
	}
}

// layeredWorld holds an ID with a copy in org and a higher copy in team, a
// copy in the secret layer that only bob sees, an all-deprecated copy, and a
// root-level artifact.
func layeredWorld(withSecret bool) listingWorld {
	w := listingWorld{
		layers: []layer.Layer{
			{ID: "org", Visibility: layer.Visibility{Public: true}, Precedence: 1},
			{ID: "team", Visibility: layer.Visibility{Public: true}, Precedence: 2},
			{ID: "secret", Visibility: layer.Visibility{Users: []string{"bob"}}, Precedence: 3},
		},
		rows: []listingRow{
			{layer: "org", id: "p/a", version: "1.0.0", name: "Alpha", tags: []string{"Billing"}, at: 1},
			{layer: "team", id: "p/a", version: "2.0.0", name: "Alpha", tags: []string{"Billing"}, at: 2},
			{layer: "team", id: "p/a", version: "2.1.0", name: "Alpha", deprecated: true, at: 3},
			{layer: "org", id: "p/old", version: "1.0.0", deprecated: true, at: 1},
			{layer: "org", id: "p/old", version: "1.1.0", deprecated: true, at: 2},
			{layer: "org", id: "p/q/c", at: 1},
			{layer: "org", id: "r1", at: 1},
		},
	}
	if withSecret {
		w.rows = append(w.rows,
			listingRow{layer: "secret", id: "p/a", version: "9.0.0", at: 9},
			listingRow{layer: "secret", id: "p/h", at: 9},
			listingRow{layer: "secret", id: "p/hidden/z", at: 9},
		)
	}
	return w
}

var (
	listingAlice = layer.Identity{Sub: "alice", IsAuthenticated: true}
	listingBob   = layer.Identity{Sub: "bob", IsAuthenticated: true}
)

// Spec: §7.3.6 (Domain listing), §4.6 (Same-ID copies), §4.7.6, §6.3.1 —
// each ID appears once as the caller's serving copy at its latest version,
// which passes over a deprecated newest version, and an overridden copy, a
// copy in a layer the caller cannot see, and an ID that the read scopes
// exclude appear nowhere and change no count. A copy whose versions are all
// deprecated is listed with deprecated true.
func TestDomainListing_ServingCopyAndVisibility(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), layeredWorld(true))
	res := listing(t, reg, listingAlice, core.DomainListingQuery{Path: "p", IncludeSubdomains: true})
	by := entryBy(res.Artifacts)
	if got := entryIDs(res.Artifacts); !reflect.DeepEqual(got, []string{"p/a", "p/old", "p/q/c"}) {
		t.Fatalf("alice's subtree = %v, want [p/a p/old p/q/c]", got)
	}
	if a := by["p/a"]; a.Layer != "team" || a.Version != "2.0.0" || a.Deprecated || a.Name != "Alpha" || !reflect.DeepEqual(a.Tags, []string{"Billing"}) {
		t.Errorf("p/a = %+v, want team 2.0.0, not deprecated, named Alpha", a)
	}
	if old := by["p/old"]; old.Version != "1.1.0" || !old.Deprecated {
		t.Errorf("p/old = %+v, want 1.1.0 deprecated", old)
	}
	if c := by["p/q/c"]; c.Name != "" || c.Tags == nil || len(c.Tags) != 0 {
		t.Errorf("p/q/c = %+v, want no name and an empty tags array", c)
	}
	raw, _ := json.Marshal(by["p/q/c"])
	if strings.Contains(string(raw), `"name"`) || !strings.Contains(string(raw), `"tags":[]`) {
		t.Errorf("p/q/c encodes as %s, want no name member and an empty tags array", raw)
	}

	// The hidden layer's rows change no byte of alice's answers.
	plain := seedListing(t, store.NewMemory(), layeredWorld(false))
	for _, q := range []core.DomainListingQuery{
		{Path: "p"}, {Path: "p", IncludeSubdomains: true}, {Path: ""}, {Path: "", IncludeSubdomains: true},
		{Path: "p", IncludeSubdomains: true, Sort: core.ListingSortVersion, Order: "desc", Limit: 1},
	} {
		with, _ := json.Marshal(listing(t, reg, listingAlice, q))
		without, _ := json.Marshal(listing(t, plain, listingAlice, q))
		if string(with) != string(without) {
			t.Errorf("%+v: the hidden layer changes alice's answer:\n with:    %s\n without: %s", q, with, without)
		}
	}
	// A folder only the hidden layer establishes does not exist for alice.
	if _, err := reg.DomainListing(context.Background(), listingAlice, core.DomainListingQuery{Path: "p/hidden"}); !errors.Is(err, core.ErrDomainNotFound) {
		t.Errorf("alice's p/hidden = %v, want domain.not_found", err)
	}

	// bob sees the secret layer, whose copy of p/a ranks above team's.
	bob := entryBy(listing(t, reg, listingBob, core.DomainListingQuery{Path: "p"}).Artifacts)
	if a := bob["p/a"]; a.Layer != "secret" || a.Version != "9.0.0" {
		t.Errorf("bob's p/a = %+v, want secret 9.0.0", a)
	}
	if _, ok := bob["p/h"]; !ok {
		t.Errorf("bob's direct set lacks p/h")
	}

	// A read scope narrows both sets and both counts.
	scoped := listingAlice
	scoped.Scopes = []string{"podium:read:p/q/*"}
	s := listing(t, reg, scoped, core.DomainListingQuery{Path: "p", IncludeSubdomains: true})
	if got := entryIDs(s.Artifacts); !reflect.DeepEqual(got, []string{"p/q/c"}) || s.DirectCount != 0 || s.SubtreeCount != 1 {
		t.Errorf("scoped subtree = %v (counts %d/%d), want [p/q/c] and 0/1", got, s.DirectCount, s.SubtreeCount)
	}
}

// Spec: §7.3.6 (Domain listing) — the root path lists the root's direct set,
// its canonical children, and its subtree set, every listed artifact.
func TestDomainListing_Root(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), layeredWorld(false))
	direct := listing(t, reg, listingAlice, core.DomainListingQuery{})
	if got := entryIDs(direct.Artifacts); !reflect.DeepEqual(got, []string{"r1"}) || direct.Path != "" || direct.Artifacts[0].Domain != "" {
		t.Errorf("root direct set = %v (path %q), want [r1] in domain \"\"", got, direct.Path)
	}
	sub := listing(t, reg, listingAlice, core.DomainListingQuery{IncludeSubdomains: true})
	if got := entryIDs(sub.Artifacts); !reflect.DeepEqual(got, []string{"p/a", "p/old", "p/q/c", "r1"}) {
		t.Errorf("root subtree set = %v", got)
	}
	if sub.DirectCount != 1 || sub.SubtreeCount != 4 {
		t.Errorf("root counts = %d/%d, want 1/4", sub.DirectCount, sub.SubtreeCount)
	}
	by := entryBy(sub.Artifacts)
	if by["p/q/c"].Domain != "p/q" || by["r1"].Domain != "" {
		t.Errorf("root subtree domains = %q and %q, want p/q and the root", by["p/q/c"].Domain, by["r1"].Domain)
	}
}

// Spec: §7.3.6 (Domain listing) — query matches the ID, the name, or a tag
// without regard to case; direct_count and subtree_count do not depend on it,
// and matched counts the matches across every page.
func TestDomainListing_QueryAndCounts(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), layeredWorld(false))
	for query, want := range map[string][]string{
		"ALPHA":   {"p/a"},   // name
		"billing": {"p/a"},   // tag
		"Q/C":     {"p/q/c"}, // ID
		"nothing": {},
	} {
		res := listing(t, reg, listingAlice, core.DomainListingQuery{Path: "p", IncludeSubdomains: true, Query: query, Limit: 1})
		all := entryIDs(listAll(t, reg, listingAlice, core.DomainListingQuery{Path: "p", IncludeSubdomains: true, Query: query, Limit: 1}))
		if !reflect.DeepEqual(all, want) {
			t.Errorf("query %q lists %v, want %v", query, all, want)
		}
		if res.Matched != len(want) || res.DirectCount != 2 || res.SubtreeCount != 3 {
			t.Errorf("query %q: matched %d, counts %d/%d; want %d and 2/3", query, res.Matched, res.DirectCount, res.SubtreeCount, len(want))
		}
	}
}

// sortWorld holds artifacts whose sort keys tie in pairs, so the tie break by
// ID shows in each order.
func sortWorld() listingWorld {
	return listingWorld{
		rows: []listingRow{
			{id: "s/a", typ: "skill", version: "1.10.0", desc: "beta"},
			{id: "s/b", typ: "agent", version: "1.2.0", desc: "alpha"},
			{id: "s/c", typ: "skill", version: "1.2.0", desc: "alpha"},
			{id: "s/d/e", typ: "agent", version: "0.9.0", desc: "gamma"},
			{id: "s/d/f", typ: "rule", version: "2.0.0", desc: "beta"},
			{id: "s/g/h", typ: "rule", version: "1.10.0", desc: "gamma"},
		},
	}
}

// Spec: §7.3.6 (Domain listing) — each sort key in each order orders the list
// with ties in ascending byte-wise order of ID, version compares by semver
// precedence, and following next_cursor lists every artifact once.
func TestDomainListing_SortAndCursor(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), sortWorld())
	want := map[string][]string{
		"id/asc":           {"s/a", "s/b", "s/c", "s/d/e", "s/d/f", "s/g/h"},
		"id/desc":          {"s/g/h", "s/d/f", "s/d/e", "s/c", "s/b", "s/a"},
		"domain/asc":       {"s/a", "s/b", "s/c", "s/d/e", "s/d/f", "s/g/h"},
		"domain/desc":      {"s/g/h", "s/d/e", "s/d/f", "s/a", "s/b", "s/c"},
		"type/asc":         {"s/b", "s/d/e", "s/d/f", "s/g/h", "s/a", "s/c"},
		"type/desc":        {"s/a", "s/c", "s/d/f", "s/g/h", "s/b", "s/d/e"},
		"version/asc":      {"s/d/e", "s/b", "s/c", "s/a", "s/g/h", "s/d/f"},
		"version/desc":     {"s/d/f", "s/a", "s/g/h", "s/b", "s/c", "s/d/e"},
		"description/asc":  {"s/b", "s/c", "s/a", "s/d/f", "s/d/e", "s/g/h"},
		"description/desc": {"s/d/e", "s/g/h", "s/a", "s/d/f", "s/b", "s/c"},
		"loads/asc":        {"s/a", "s/b", "s/c", "s/d/e", "s/d/f", "s/g/h"},
		"loads/desc":       {"s/a", "s/b", "s/c", "s/d/e", "s/d/f", "s/g/h"},
	}
	for key, ids := range want {
		sortKey, order, _ := strings.Cut(key, "/")
		for _, limit := range []int{0, 1, 4} {
			q := core.DomainListingQuery{Path: "s", IncludeSubdomains: true, Sort: sortKey, Order: order, Limit: limit}
			if got := entryIDs(listAll(t, reg, publicID, q)); !reflect.DeepEqual(got, ids) {
				t.Errorf("%s with limit %d = %v, want %v", key, limit, got, ids)
			}
		}
	}
	first := listing(t, reg, publicID, core.DomainListingQuery{Path: "s", IncludeSubdomains: true, Limit: 6})
	if first.NextCursor != nil {
		t.Errorf("a page that holds the last artifact carries next_cursor %q", *first.NextCursor)
	}
}

// Spec: §7.3.6 (Domain listing), §8.7 — the loads key is the sum of the §8.7
// loads counts of the ID in every layer of the caller's effective view under
// its read scopes over the default window, which equals the loads figure the
// usage report gives the artifact with no window, layer, or copy_layer.
func TestDomainListing_LoadsKeyEqualsUsageReport(t *testing.T) {
	t.Parallel()
	f := newUsageFixture(t)
	seedUsage(t, f)
	ctx := context.Background()
	if err := f.st.AddUsageCounts(ctx, "t", []store.UsageCount{
		// Outside the 30-day default window, so neither figure counts it.
		{Day: "2026-09-01", Layer: "team", ArtifactID: "ops/farewell", Client: "mcp", Harness: "claude-code", Loads: 100},
	}); err != nil {
		t.Fatal(err)
	}
	rep, err := f.reg.UsageReport(ctx, usageAlice, core.UsageQuery{Retention: 365})
	if err != nil {
		t.Fatal(err)
	}
	figures := map[string]int64{}
	for _, a := range rep.Artifacts {
		figures[a.ArtifactID] = a.Loads
	}
	// ops/greet loads 3 and ops/farewell loads 3 in the window, and the report
	// orders by loads then ID.
	res, err := f.reg.DomainListing(ctx, usageAlice, core.DomainListingQuery{Path: "ops", Sort: core.ListingSortLoads, Order: "desc", Retention: 365})
	if err != nil {
		t.Fatal(err)
	}
	got := entryIDs(res.Artifacts)
	ordered := append([]string(nil), got...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if figures[ordered[i]] != figures[ordered[j]] {
			return figures[ordered[i]] > figures[ordered[j]]
		}
		return ordered[i] < ordered[j]
	})
	if !reflect.DeepEqual(got, ordered) || len(got) != 2 {
		t.Errorf("loads order = %v, want %v by the report's figures %v", got, ordered, figures)
	}
	if figures["ops/farewell"] != 3 || figures["ops/greet"] != 3 {
		t.Fatalf("report figures = %v, want 3 and 3", figures)
	}
	// One more load in the window moves ops/greet ahead.
	if err := f.st.AddUsageCounts(ctx, "t", []store.UsageCount{
		{Day: "2026-11-18", Layer: "team", ArtifactID: "ops/greet", Client: "mcp", Harness: "claude-code", Loads: 1},
	}); err != nil {
		t.Fatal(err)
	}
	asc, err := f.reg.DomainListing(ctx, usageAlice, core.DomainListingQuery{Path: "ops", Sort: core.ListingSortLoads, Retention: 365})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(asc.Artifacts); !reflect.DeepEqual(got, []string{"ops/farewell", "ops/greet"}) {
		t.Errorf("ascending loads = %v, want [ops/farewell ops/greet]", got)
	}
}

// Spec: §7.3.6 (Domain listing), §8.1, §8.7 — the listing changes no usage
// count, records no audit event, and does not depend on a session.
func TestDomainListing_RecordsNothing(t *testing.T) {
	t.Parallel()
	f := newUsageFixture(t)
	before := f.rows(t)
	for _, q := range []core.DomainListingQuery{{Path: "ops"}, {Path: "ops", IncludeSubdomains: true, Sort: core.ListingSortLoads}, {Path: "nope"}, {Path: "ops", Sort: "bad"}} {
		_, _ = f.reg.DomainListing(clientCtx("sdk", "claude-code"), usageAlice, q)
	}
	if after := f.rows(t); !reflect.DeepEqual(before, after) {
		t.Errorf("usage rows changed: %v -> %v", before, after)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) != 0 {
		t.Errorf("the listing recorded events: %+v", f.events)
	}
}

// Spec: §7.3.6 (Domain listing), §4.5.5 (Unknown paths) — a path that
// resolves to no domain the caller can see, including a path under an
// unlisted folder and a folder that holds only an unlisted subtree, receives
// the domain.not_found answer load_domain gives it, and an existing domain
// receives no such answer.
func TestDomainListing_NotFound(t *testing.T) {
	t.Parallel()
	w := foldWorld()
	w.rows = append(w.rows, listingRow{id: "z/u/hidden"})
	w.domains["L1\x00z/u"] = "---\nunlisted: true\n---\n"
	w.domains["L1\x00only"] = "---\ndescription: a domain with no artifact\n---\n"
	reg := seedListing(t, store.NewMemory(), w)
	ctx := context.Background()
	for _, path := range []string{"nope", "x/s/u", "x/s/u/deeper", "z", "z/u", "x/a1"} {
		_, err := reg.DomainListing(ctx, publicID, core.DomainListingQuery{Path: path})
		_, lerr := reg.LoadDomain(ctx, publicID, path, core.LoadDomainOptions{})
		if !errors.Is(err, core.ErrDomainNotFound) || !errors.Is(lerr, core.ErrDomainNotFound) || err.Error() != lerr.Error() {
			t.Errorf("%s: listing %v, load_domain %v; want the same domain.not_found", path, err, lerr)
		}
	}
	for _, path := range []string{"", "x", "x/s", "x/s/t", "only", "y"} {
		if _, err := reg.DomainListing(ctx, publicID, core.DomainListingQuery{Path: path}); err != nil {
			t.Errorf("%s: listing %v, want an answer", path, err)
		}
		if _, err := reg.LoadDomain(ctx, publicID, path, core.LoadDomainOptions{}); err != nil {
			t.Errorf("%s: load_domain %v, want an answer", path, err)
		}
	}
}

// Spec: §4.5.5 (Unknown paths), §7.3.6 (Domain listing) — a domain that exists
// is not answered with domain.not_found when the response budget empties its
// load_domain notable list, or when the §5 bridge filter removes every
// artifact it holds; the listing answers both paths.
func TestDomainListing_ExistenceIgnoresBudgetAndBridge(t *testing.T) {
	t.Parallel()
	w := listingWorld{rows: []listingRow{
		{id: "x/leaf/one"},
		{id: "m/srv", typ: "mcp-server"},
	}}
	reg := seedListing(t, store.NewMemory(), w).WithDiscoveryDefaults(core.DiscoveryDefaults{TargetResponseTokens: 1}, true)
	ctx := context.Background()
	res, err := reg.LoadDomain(ctx, publicID, "x/leaf", core.LoadDomainOptions{})
	if err != nil {
		t.Fatalf("load_domain of a domain the budget empties: %v", err)
	}
	if len(res.Notable) != 0 {
		t.Errorf("the budget left %d notable entries, want none", len(res.Notable))
	}
	bridge := clientCtx("mcp", "")
	if res, err := reg.LoadDomain(bridge, publicID, "m", core.LoadDomainOptions{}); err != nil || len(res.Notable) != 0 {
		t.Errorf("bridge load_domain of a domain of mcp-server artifacts = %+v, %v; want an empty answer", res, err)
	}
	for _, ctx := range []context.Context{ctx, bridge} {
		if l, err := reg.DomainListing(ctx, publicID, core.DomainListingQuery{Path: "x/leaf"}); err != nil || len(l.Artifacts) != 1 {
			t.Errorf("listing x/leaf = %+v, %v; want one artifact", l, err)
		}
		if l, err := reg.DomainListing(ctx, publicID, core.DomainListingQuery{Path: "m"}); err != nil || len(l.Artifacts) != 1 {
			t.Errorf("listing m = %+v, %v; want the mcp-server artifact", l, err)
		}
	}
}

// Spec: §7.3.6 (Domain listing), §6.10 — each parameter outside its values is
// refused with registry.invalid_argument whatever the caller's view holds,
// including on a path that resolves to no domain the caller can see.
func TestDomainListing_RefusesParameters(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), sortWorld())
	ctx := context.Background()
	page := listing(t, reg, publicID, core.DomainListingQuery{Path: "s", Limit: 1})
	if page.NextCursor == nil {
		t.Fatal("no cursor")
	}
	cur := *page.NextCursor
	long := strings.Repeat("é", core.DomainListingMaxQuery+1)
	refused := func(name string, q core.DomainListingQuery) {
		t.Helper()
		if _, err := reg.DomainListing(ctx, publicID, q); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%s: %v, want registry.invalid_argument", name, err)
		}
	}
	for _, path := range []string{"s", "nope"} {
		refused("sort on "+path, core.DomainListingQuery{Path: path, Sort: "name"})
		refused("order on "+path, core.DomainListingQuery{Path: path, Order: "up"})
		refused("limit 201 on "+path, core.DomainListingQuery{Path: path, Limit: 201})
		refused("limit -1 on "+path, core.DomainListingQuery{Path: path, Limit: -1})
		refused("long query on "+path, core.DomainListingQuery{Path: path, Query: long})
		refused("unparsable cursor on "+path, core.DomainListingQuery{Path: path, Cursor: "%%%"})
		refused("non-JSON cursor on "+path, core.DomainListingQuery{Path: path, Cursor: "bm90LWpzb24"})
		refused("another path's cursor on "+path, core.DomainListingQuery{Path: path + "x", Cursor: cur})
	}
	refused("cursor of the direct set", core.DomainListingQuery{Path: "s", IncludeSubdomains: true, Cursor: cur})
	refused("cursor of another query", core.DomainListingQuery{Path: "s", Query: "a", Cursor: cur})
	refused("cursor of another sort", core.DomainListingQuery{Path: "s", Sort: core.ListingSortType, Cursor: cur})
	refused("cursor of another order", core.DomainListingQuery{Path: "s", Order: "desc", Cursor: cur})
	if _, err := reg.DomainListing(ctx, publicID, core.DomainListingQuery{Path: "s", Query: strings.Repeat("é", core.DomainListingMaxQuery), Limit: 200}); err != nil {
		t.Errorf("a query of 200 characters and a limit of 200: %v, want an answer", err)
	}
	if _, err := reg.DomainListing(ctx, publicID, core.DomainListingQuery{Path: "s", Cursor: cur, Order: "asc", Sort: "id"}); err != nil {
		t.Errorf("the cursor with the default sort and order named: %v, want an answer", err)
	}
}

// Spec: §4.5.5 (Folding mechanics) — load_domain folds no artifact under an
// unlisted folder that no listed domain of the folded subtree imports, and no
// artifact that the folded subdomain's own exclude: removes, while an
// artifact of an unlisted folder that a listed domain of the subtree imports
// still folds. Its notable list holds what the listing's direct set holds.
func TestLoadDomain_FoldingFollowsSubtreeMembership(t *testing.T) {
	t.Parallel()
	reg := seedListing(t, store.NewMemory(), foldWorld())
	res, err := reg.LoadDomain(context.Background(), publicID, "x", core.LoadDomainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, n := range res.Notable {
		got[n.ID] = n.FoldedFrom
	}
	for _, id := range []string{"x/s/gone", "x/s/u/hidden", "x/excl"} {
		if _, ok := got[id]; ok {
			t.Errorf("load_domain folds %s, which the subtree set of x/s does not hold", id)
		}
	}
	want := map[string]string{"x/a1": "", "x/big/b1": "", "y/ext": "", "x/s/keep": "s", "x/s/t/t1": "s/t", "x/s/u/imported": "s/u"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("notable = %v, want %v", got, want)
	}
}

// Spec: §7.3.6 (Domain listing), §4.5.5 — the direct and subtree sets hold the
// same artifacts on every store backend, and the loads key reads the stored
// usage counts of each backend.
func TestDomainListing_StoreBackends(t *testing.T) {
	for name, open := range rekeyCopiesStores(t) {
		t.Run(name, func(t *testing.T) {
			st := open(t)
			reg := seedListing(t, st, foldWorld())
			counter := core.NewUsageCounter(clock.NewFrozen(listingBase.Add(10 * 24 * time.Hour)))
			reg = reg.WithUsageCounts(counter)
			if err := st.AddUsageCounts(context.Background(), "t", []store.UsageCount{
				{Day: "2026-11-05", Layer: "L1", ArtifactID: "x/big/b4", Client: "mcp", Harness: "claude-code", Loads: 7},
				{Day: "2026-11-06", Layer: "L1", ArtifactID: "x/s/keep", Client: "mcp", Harness: "claude-code", Loads: 2},
			}); err != nil {
				t.Fatal(err)
			}
			direct := listing(t, reg, publicID, core.DomainListingQuery{Path: "x"})
			if got := entryIDs(direct.Artifacts); !reflect.DeepEqual(got, []string{"x/a1", "x/big/b1", "x/s/keep", "x/s/t/t1", "x/s/u/imported", "y/ext"}) {
				t.Errorf("direct set = %v", got)
			}
			sub := listAll(t, reg, publicID, core.DomainListingQuery{Path: "x", IncludeSubdomains: true, Sort: core.ListingSortLoads, Order: "desc", Limit: 3, Retention: 365})
			got := entryIDs(sub)
			if len(got) != 11 || got[0] != "x/big/b4" || got[1] != "x/s/keep" {
				t.Errorf("subtree by loads = %v, want 11 artifacts led by x/big/b4 and x/s/keep", got)
			}
		})
	}
}

// Spec: §7.3.6 (Domain listing) — version compares by semver precedence; a
// version that does not parse as semver compares below every version that
// does, and two such versions compare byte for byte, so the order is total:
// following next_cursor at limit=1 lists every artifact once in either order,
// ascending with the unparsable versions first and descending with them last.
func TestDomainListing_VersionOrderOfAnUnparsableVersion(t *testing.T) {
	t.Parallel()
	versions := []string{"1.2.0", "1.10.0", "1.1z", "1.3.0", "1.20.0", "1.2z", "2.0.0", "1.0z", "10.0.0", "1.9.0", "1.1z", "0.0.0-auto.3"}
	w := listingWorld{}
	for i, v := range versions {
		w.rows = append(w.rows, listingRow{id: fmt.Sprintf("v/a%02d", i), version: v})
	}
	reg := seedListing(t, store.NewMemory(), w)
	// a02 and a10 tie on 1.1z and break by id.
	asc := []string{"v/a07", "v/a02", "v/a10", "v/a05", "v/a11", "v/a00", "v/a03", "v/a09", "v/a01", "v/a04", "v/a06", "v/a08"}
	desc := []string{"v/a08", "v/a06", "v/a04", "v/a01", "v/a09", "v/a03", "v/a00", "v/a11", "v/a05", "v/a02", "v/a10", "v/a07"}
	for order, want := range map[string][]string{"asc": asc, "desc": desc} {
		for _, limit := range []int{1, 3, 0} {
			q := core.DomainListingQuery{Path: "v", Sort: core.ListingSortVersion, Order: order, Limit: limit}
			if got := entryIDs(listAll(t, reg, publicID, q)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s with limit %d = %v, want %v", order, limit, got, want)
			}
		}
	}
}
