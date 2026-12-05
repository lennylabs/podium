package lint

import (
	"context"
	"reflect"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// inLayer returns r as the copy of layer.
func inLayer(r filesystem.ArtifactRecord, layer string) filesystem.ArtifactRecord {
	r.Layer = filesystem.Layer{ID: layer}
	return r
}

// lintCopies runs only the advisories AdvisoryRules returns over kept and the
// overridden copies.
func lintCopies(kept, copies []filesystem.ArtifactRecord) []Diagnostic {
	l := &Linter{Rules: (&Linter{}).AdvisoryRules(), OverriddenCopies: copies}
	return l.Lint(context.Background(), nil, kept)
}

// diagLines returns "<artifact id>|<code>|<message>" for each diagnostic.
func diagLines(diags []Diagnostic) []string {
	out := make([]string, 0, len(diags))
	for _, d := range diags {
		out = append(out, d.ArtifactID+"|"+d.Code+"|"+d.Message)
	}
	return out
}

// Spec: §7.3.1 (Catalog advisories) — lint.thin_description runs over each
// overridden copy as well as the kept copy. The copy's warning carries the
// canonical ID and names the copy's layer in the message. The §4.2
// lint.non_portable_name warning is not a catalog advisory and stays one per
// ID.
func TestCatalogCopies_ThinDescriptionPerCopy(t *testing.T) {
	t.Parallel()
	kept := []filesystem.ArtifactRecord{inLayer(rec("shared/clash", "from-team"), "team")}
	copies := []filesystem.ArtifactRecord{inLayer(rec("shared/clash", "from-org"), "org")}
	got := diagLines(lintCopies(kept, copies))
	want := []string{
		`shared/clash|lint.thin_description|description is thin (9 chars, 1 words); answer "when should I use this?" in one or two sentences (want at least 15 chars and 3 words)`,
		`shared/clash|lint.thin_description|overridden copy in layer "org": description is thin (8 chars, 1 words); answer "when should I use this?" in one or two sentences (want at least 15 chars and 3 words)`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("diagnostics =\n%q\nwant\n%q", got, want)
	}

	// A copy's own lint_suppress silences only that copy.
	suppressed := inLayer(rec("shared/clash", "from-org"), "org")
	suppressed.Artifact.LintSuppress = []string{"lint.thin_description"}
	if got := lintCopies(kept, []filesystem.ArtifactRecord{suppressed}); len(got) != 1 || got[0].Message != want[0][len("shared/clash|lint.thin_description|"):] {
		t.Errorf("suppressed copy: diagnostics = %q, want the kept copy's warning alone", diagLines(got))
	}

	// One non-portable ID held by two layers draws one warning.
	odd := []filesystem.ArtifactRecord{inLayer(rec("shared/CON", "A long enough description of the artifact."), "team")}
	oddCopy := []filesystem.ArtifactRecord{inLayer(rec("shared/CON", "A long enough description of the artifact."), "org")}
	n := 0
	for _, d := range lintCopies(odd, oddCopy) {
		if d.Code == NonPortableNameCode {
			n++
		}
	}
	if n != 1 {
		t.Errorf("lint.non_portable_name count = %d, want 1", n)
	}
}

// Spec: §7.3.1 (Catalog advisories), §4.2 (Layer-qualified references) — two
// copies of one ID are one artifact, so lint.colliding_descriptions never
// pairs them, and a peer that is an overridden copy is named
// <id>@layer:<layer-ref> in the message and in the structured peer list.
func TestCatalogCopies_CollidingDescriptions(t *testing.T) {
	t.Parallel()
	const desc = "Reconcile vendor invoices against purchase orders at month end close."
	const remedy = "; give each artifact a distinct summary so search and load_domain can tell them apart"
	kept := []filesystem.ArtifactRecord{
		inLayer(rec("finance/reconcile", desc), "team"),
		inLayer(rec("ops/reconcile-copy", desc), "team"),
	}
	copies := []filesystem.ArtifactRecord{inLayer(rec("finance/reconcile", desc), "org")}
	diags := lintCopies(kept, copies)
	got := diagLines(diags)
	want := []string{
		"finance/reconcile|lint.colliding_descriptions|description overlaps ops/reconcile-copy (100%)" + remedy,
		`finance/reconcile|lint.colliding_descriptions|overridden copy in layer "org": description overlaps ops/reconcile-copy (100%)` + remedy,
		"ops/reconcile-copy|lint.colliding_descriptions|description overlaps finance/reconcile (100%), finance/reconcile@layer:org (100%)" + remedy,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diagnostics =\n%q\nwant\n%q", got, want)
	}
	wantPeers := []Peer{{ArtifactID: "finance/reconcile", Similarity: 1}, {ArtifactID: "finance/reconcile@layer:org", Similarity: 1}}
	if !reflect.DeepEqual(diags[2].Peers, wantPeers) {
		t.Errorf("peers = %+v, want %+v", diags[2].Peers, wantPeers)
	}

	// The two copies alone draw no collision.
	if got := lintCopies(kept[:1], copies); hasCode(got, "lint.colliding_descriptions") {
		t.Errorf("two copies of one ID collide: %q", diagLines(got))
	}
}

// Spec: §7.3.1 (Catalog advisories), §4.2 (Layer-qualified references) — the
// units of two copies of one ID are never compared by
// lint.near_duplicate_content, and a peer unit of an overridden copy is named
// with the copy's layer-qualified reference.
func TestCatalogCopies_NearDuplicateContent(t *testing.T) {
	t.Parallel()
	body := prose("word", 80)
	kept := []filesystem.ArtifactRecord{inLayer(skillRec("ops/rotate", body), "team")}
	copies := []filesystem.ArtifactRecord{inLayer(skillRec("ops/rotate", body), "org")}
	if got := nearDupMessages(lintCopies(kept, copies)); len(got) != 0 {
		t.Fatalf("two copies of one ID draw near duplicates: %v", got)
	}

	kept = append(kept, inLayer(skillRec("ops/rotate-b", body), "team"))
	got := nearDupMessages(lintCopies(kept, copies))
	want := map[string][]string{
		"ops/rotate": {
			"SKILL.md body nearly duplicates ops/rotate-b SKILL.md body (100%); " + nearDuplicateRemedy,
			`overridden copy in layer "org": SKILL.md body nearly duplicates ops/rotate-b SKILL.md body (100%); ` + nearDuplicateRemedy,
		},
		"ops/rotate-b": {
			"SKILL.md body nearly duplicates ops/rotate SKILL.md body (100%), ops/rotate@layer:org SKILL.md body (100%); " + nearDuplicateRemedy,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("near-duplicate messages =\n%q\nwant\n%q", got, want)
	}
}

// Spec: §7.3.1 (Catalog advisories) — registry ingest passes one layer's
// records and no overridden copy, so each record is its own artifact and the
// rules behave as before: Check over the records alone matches Lint with no
// copies.
func TestCatalogCopies_CheckWithoutCopies(t *testing.T) {
	t.Parallel()
	records := []filesystem.ArtifactRecord{rec("a/one", "short"), rec("a/two", "short")}
	var viaCheck []Diagnostic
	for _, r := range (&Linter{}).AdvisoryRules() {
		viaCheck = append(viaCheck, r.Check(context.Background(), nil, records)...)
	}
	SortDiagnostics(viaCheck)
	if got, want := diagLines(viaCheck), diagLines(lintCopies(records, nil)); !reflect.DeepEqual(got, want) {
		t.Errorf("Check = %q, Lint = %q", got, want)
	}
	if !hasCode(viaCheck, "lint.colliding_descriptions") {
		t.Errorf("two artifacts with one description do not collide: %q", diagLines(viaCheck))
	}
}

// Spec: §4.6 (Same-ID copies), §7.3.1 — OverriddenCopies picks the record of
// each overridden copy from every layer's records, in the order of the
// shadows, and skips a shadow whose record the walk did not read.
func TestOverriddenCopies(t *testing.T) {
	t.Parallel()
	walked := []filesystem.ArtifactRecord{
		inLayer(rec("x", "l1 x"), "l1"),
		inLayer(rec("y", "l1 y"), "l1"),
		inLayer(rec("x", "l2 x"), "l2"),
		inLayer(rec("x", "l3 x"), "l3"),
		inLayer(rec("y", "l3 y"), "l3"),
	}
	shadows := []filesystem.Shadow{
		{ArtifactID: "x", Layer: "l3", Overridden: "l2"},
		{ArtifactID: "x", Layer: "l3", Overridden: "l1"},
		{ArtifactID: "y", Layer: "l3", Overridden: "l1"},
		{ArtifactID: "z", Layer: "l3", Overridden: "l1"},
	}
	var got []string
	for _, c := range OverriddenCopies(walked, shadows) {
		got = append(got, c.Layer.ID+":"+c.Artifact.Description)
	}
	if want := []string{"l2:l2 x", "l1:l1 x", "l1:l1 y"}; !reflect.DeepEqual(got, want) {
		t.Errorf("copies = %q, want %q", got, want)
	}
}

// Spec: §4.2 (Layer-qualified references), §7.3.1 — the reference of an
// overridden copy writes its layer ID as the layer-ref, as it is. A
// directory-derived layer name that breaks the layer ID rule, which lint
// accepts, is written unencoded too, so the peer name matches the layer that
// the copy's own message names.
func TestCatalogName_LayerRef(t *testing.T) {
	t.Parallel()
	c := newCatalog(
		[]filesystem.ArtifactRecord{{ID: "a/b", Layer: filesystem.Layer{ID: "team"}}},
		[]filesystem.ArtifactRecord{{ID: "a/b", Layer: filesystem.Layer{ID: "org"}}, {ID: "a/b", Layer: filesystem.Layer{ID: "Odd Layer"}}},
	)
	got := []string{c.name(0), c.name(1), c.name(2)}
	if want := []string{"a/b", "a/b@layer:org", "a/b@layer:Odd Layer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("names = %q, want %q", got, want)
	}
	if c.owner(1) != 0 || c.owner(2) != 0 {
		t.Errorf("owners = %v, want every copy owned by record 0", c.owners)
	}
}
