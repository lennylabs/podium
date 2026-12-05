package core

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §7.3.5 (Serving bundles) — a link admits a bundle only through the
// visible row of its own layer, ID, and version: a visible row of the same ID
// and version in another layer does not admit the link of a hidden layer's
// row, and a link that names no layer matches only a row that names none.
func TestLinksVisible_MatchesTheLinkLayer(t *testing.T) {
	t.Parallel()
	visible := []store.ManifestRecord{
		{Layer: "team", ArtifactID: "x", Version: "1.0.0"},
		{ArtifactID: "legacy", Version: "1.0.0"},
	}
	link := func(layerID, id string) []store.AttestationLink {
		return []store.AttestationLink{{Layer: layerID, ArtifactID: id, Version: "1.0.0"}}
	}
	got := fmt.Sprint(
		linksVisible(link("team", "x"), visible),
		linksVisible(link("hidden", "x"), visible),
		linksVisible(link("", "x"), visible),
		linksVisible(link("", "legacy"), visible),
		linksVisible(append(link("hidden", "x"), link("team", "x")...), visible),
		linksVisible(nil, visible),
	)
	if want := "true false false true true false"; got != want {
		t.Errorf("linksVisible = %s, want %s", got, want)
	}
}

// Spec: §7.3.5 (Serving bundles) — the subject check withholds a bundle only
// when a subject names, by ID and package digest, a served row of a layer the
// caller cannot see and no row the caller sees carries that ID and digest. A
// visible row, an overridden copy's row included, that carries the digest
// withholds nothing whatever a hidden layer holds; a row that stores no
// package digest matches no subject; a subject that names no served row
// withholds nothing; a subject whose name breaks the §4.7.11 subject name
// character rule names nothing; and a bundle that does not parse fails
// closed.
func TestNamesHiddenVersion_ComparesVisibleRowsAndHiddenLayers(t *testing.T) {
	t.Parallel()
	dx, dy, dz := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)
	row := func(layerID, id, ver, digest string) store.ManifestRecord {
		m := store.ManifestRecord{Layer: layerID, ArtifactID: id, Version: ver}
		if digest != "" {
			m.PackageDigest = "sha256:" + digest
		}
		return m
	}
	visibleX := row("team", "x", "1.0.0", dx)
	overriddenY := row("alice-personal", "y", "1.0.0", dy)
	hiddenX := row("hidden", "x", "2.0.0", dx)
	hiddenY := row("hidden", "y", "2.0.0", dy)
	hiddenZ := row("hidden", "z", "1.0.0", dz)
	noDigest := row("hidden", "w", "1.0.0", "")
	view := callerView{
		rows:     []store.ManifestRecord{visibleX, overriddenY},
		servable: []store.ManifestRecord{visibleX, overriddenY, hiddenX, hiddenY, hiddenZ, noDigest},
		inView:   func(l string) bool { return l == "team" || l == "alice-personal" },
	}
	h := sh.New(t)
	bundle := func(subjects ...sh.Subject) []byte {
		return h.DSSEBundle(sh.Statement(t, "https://slsa.dev/provenance/v1", subjects...))
	}
	cases := []struct {
		name string
		raw  []byte
		want bool
	}{
		{"x held by a visible and a hidden row", bundle(sh.Subject{Name: "x@1.0.0", SHA256: dx}), false},
		{"y held by an overridden copy and a hidden row", bundle(sh.Subject{Name: "y", SHA256: dy}), false},
		{"z held by a hidden row alone", bundle(sh.Subject{Name: "x", SHA256: dx}, sh.Subject{Name: "z", SHA256: dz}), true},
		{"a hidden row that stores no digest", bundle(sh.Subject{Name: "w", SHA256: ""}), false},
		{"a subject that names no served row", bundle(sh.Subject{Name: "gone", SHA256: dz}), false},
		{"a layer subject alone", bundle(sh.Subject{Name: ".podium/layer", SHA256: dz}), false},
		{"a bundle that does not parse", []byte("not a bundle"), true},
		{"a name with a no-break space after the version", bundle(sh.Subject{Name: "z@1.0.0\u00a0", SHA256: dz}), false},
		{"a name with a line feed", bundle(sh.Subject{Name: "z\n", SHA256: dz}), false},
		{"a name with a space before the version", bundle(sh.Subject{Name: "z @1.0.0", SHA256: dz}), false},
	}
	for _, c := range cases {
		if got := namesHiddenVersion(c.raw, view); got != c.want {
			t.Errorf("%s: namesHiddenVersion = %v, want %v", c.name, got, c.want)
		}
	}
	open := callerView{servable: view.servable, inView: func(string) bool { return true }}
	if namesHiddenVersion(bundle(sh.Subject{Name: "z", SHA256: dz}), open) {
		t.Error("a view of every layer withholds a bundle; it holds no hidden layer")
	}
}

// copyFixture stores two public copies of x, x@1.0.0 in L and x@2.0.0 in M,
// with b in L and c in M, all embedded, so each copy of x has another ID near
// it and the other copy of x nearer still.
func copyFixture(t *testing.T) *overlapFixture {
	t.Helper()
	f := newOverlapFixture(t, []layer.Layer{publicLayer("l"), publicLayer("m")})
	f.put("x", "1.0.0", "l", "alpha copy in L", "", true)
	f.put("x", "2.0.0", "m", "alpha copy in M", "", true)
	f.put("b", "1.0.0", "l", "bravo", "", true)
	f.put("c", "1.0.0", "m", "delta", "", true)
	return f
}

// recordSummary renders records as ownerLayer/owner>peerLayer/peer in store
// order.
func recordSummary(recs []store.OverlapRecord) string {
	parts := make([]string, 0, len(recs))
	for _, r := range recs {
		parts = append(parts, r.OwnerLayer+"/"+r.Owner+">"+r.PeerLayer+"/"+r.Peer)
	}
	return strings.Join(parts, " ")
}

// entrySummary renders computation entries as layer/id@version.
func entrySummary(t *testing.T, f *overlapFixture) string {
	t.Helper()
	runs, err := f.st.ListOverlapComputations(f.ctx, "t")
	if err != nil {
		t.Fatalf("ListOverlapComputations: %v", err)
	}
	parts := make([]string, 0, len(runs))
	for _, c := range runs {
		parts = append(parts, c.Layer+"/"+c.ArtifactID+"@"+c.Version)
	}
	return strings.Join(parts, " ")
}

// Spec: §7.3.1, §4.6 (Same-ID copies) — the check works per copy: each
// layer's copy of an ID is computed at its own current served version, which
// depends only on its own layer's rows, so the copy of the older version is
// computed although another layer serves a newer one. A copy's peers never
// include another copy of its own ID, and each copy keeps its own records and
// computation entry.
func TestComputeOverlap_PerCopy(t *testing.T) {
	t.Parallel()
	f := copyFixture(t)
	keys := []vector.RowKey{
		{Layer: "l", ArtifactID: "x", Version: "1.0.0"},
		{Layer: "m", ArtifactID: "x", Version: "2.0.0"},
		{Layer: "m", ArtifactID: "x", Version: "1.0.0"},
	}
	res, err := f.reg.ComputeOverlap(f.ctx, keys)
	got := fmt.Sprintf("%+v %v | %s | %s", res, err, recordSummary(f.records()), entrySummary(t, f))
	want := "{Computed:2 Failed:0} <nil> | l/x>l/b m/x>l/b l/x>m/c m/x>m/c | l/x@1.0.0 m/x@2.0.0"
	if got != want {
		t.Errorf("per-copy computation:\n got  %s\n want %s", got, want)
	}
}

// Spec: §7.3.1, §4.6 (Same-ID copies) — an ingest diagnostic names the
// subject's peers per copy: b names the two copies of x, which layers whose
// visibility includes public hold, as two peers, each copy of x is a subject
// with a diagnostic of its own, and neither copy of x names the other.
func TestIngestSemanticOverlap_NamesEachPeerCopy(t *testing.T) {
	t.Parallel()
	f := copyFixture(t)
	keys := []vector.RowKey{
		{Layer: "l", ArtifactID: "x", Version: "1.0.0"},
		{Layer: "m", ArtifactID: "x", Version: "2.0.0"},
		{Layer: "l", ArtifactID: "b", Version: "1.0.0"},
	}
	diags := f.reg.IngestSemanticOverlap(f.ctx, "l", keys)
	var got []string
	for _, d := range diags {
		peers := make([]string, 0, len(d.Peers))
		for _, p := range d.Peers {
			peers = append(peers, p.ArtifactID)
		}
		got = append(got, d.ArtifactID+">"+strings.Join(peers, ","))
	}
	if want := "b>x,x,c x>b,c x>b,c"; strings.Join(got, " ") != want {
		t.Errorf("ingest diagnostics = %q, want %q", strings.Join(got, " "), want)
	}
}

// Spec: §7.3.1, §4.6 (Same-ID copies) — the sweep computes each served copy
// and deletes the records and entry of a copy that is no longer served while
// it keeps those of the other copy of the same ID.
func TestRefreshOverlap_PerCopy(t *testing.T) {
	t.Parallel()
	f := copyFixture(t)
	first, err := f.reg.RefreshOverlap(f.ctx)
	if err != nil {
		t.Fatalf("RefreshOverlap: %v", err)
	}
	if err := f.st.SoftDeleteArtifacts(f.ctx, "t", "m", []string{"x"}, overlapNow, ""); err != nil {
		t.Fatalf("SoftDeleteArtifacts: %v", err)
	}
	second, err := f.reg.RefreshOverlap(f.ctx)
	got := fmt.Sprintf("%+v %+v %v | %s | %s", first, second, err, recordSummary(f.records()), entrySummary(t, f))
	want := "{OverlapComputeResult:{Computed:4 Failed:0} Pending:0} {OverlapComputeResult:{Computed:2 Failed:0} Pending:0} <nil> | " +
		"l/b>m/c l/b>l/x m/c>l/b m/c>l/x l/x>l/b l/x>m/c | l/b@1.0.0 m/c@1.0.0 l/x@1.0.0"
	if got != want {
		t.Errorf("per-copy sweep:\n got  %s\n want %s", got, want)
	}
}

// oracleWorld is one run of the overlap oracle: a public layer L holding x,
// b, and c, and a layer H restricted to the eng group that holds, when
// hidden is set, a newer copy of x.
func oracleWorld(t *testing.T, hidden bool) *overlapFixture {
	t.Helper()
	f := newOverlapFixture(t, []layer.Layer{
		publicLayer("l"),
		{ID: "h", Visibility: layer.Visibility{Groups: []string{"eng"}}},
	})
	f.put("x", "1.0.0", "l", "alpha reconciles vendor invoices", "", true)
	f.put("b", "1.0.0", "l", "bravo reconciles vendor invoices", "", true)
	f.put("c", "1.0.0", "l", "charlie files expense reports", "", true)
	if hidden {
		f.put("x", "2.0.0", "h", "delta hidden copy of x", "", true)
	}
	return f
}

// Spec: §7.3.1, §4.6 (Same-ID copies) — the read half of the overlap oracle
// tests over a second copy that exists today: two runs that differ only in
// whether a layer the caller cannot see holds a newer copy of an ID give the
// caller byte-identical ingest diagnostics for the visible layer and a
// byte-identical catalog overlap report, its computed and total counts
// included.
func TestOverlapOracle_HiddenCopyOfAVisibleID(t *testing.T) {
	t.Parallel()
	carol := layer.Identity{Sub: "carol", IsAuthenticated: true}
	run := func(hidden bool) string {
		f := oracleWorld(t, hidden)
		keys := []vector.RowKey{
			{Layer: "l", ArtifactID: "x", Version: "1.0.0"},
			{Layer: "l", ArtifactID: "b", Version: "1.0.0"},
			{Layer: "l", ArtifactID: "c", Version: "1.0.0"},
		}
		if hidden {
			keys = append(keys, vector.RowKey{Layer: "h", ArtifactID: "x", Version: "2.0.0"})
		}
		diags, err := json.Marshal(f.reg.IngestSemanticOverlap(f.ctx, "l", keys))
		if err != nil {
			t.Fatalf("encode diagnostics: %v", err)
		}
		report, err := f.reg.CatalogOverlap(f.ctx, carol, OverlapQuery{})
		if err != nil {
			t.Fatalf("CatalogOverlap: %v", err)
		}
		body, err := json.Marshal(report)
		if err != nil {
			t.Fatalf("encode report: %v", err)
		}
		return string(diags) + "\n" + string(body)
	}
	without, with := run(false), run(true)
	if without != with {
		t.Errorf("a hidden copy changed carol's overlap answers:\n without %s\n with    %s", without, with)
	}
	if !strings.Contains(without, `"computed":3,"total":3`) || !strings.Contains(without, `"artifact_id":"x"`) {
		t.Errorf("carol's report = %s, want x computed and reported", without)
	}
}

// Spec: §7.3.1, §4.6 (Same-ID copies) — the catalog overlap report reads the
// caller's serving copies through the caller's resolved view: a record of a
// copy that another of the caller's layers overrides is not reported, and the
// counts count only the serving copies.
func TestCatalogOverlap_SkipsOverriddenCopies(t *testing.T) {
	t.Parallel()
	f := newOverlapFixture(t, []layer.Layer{
		{ID: "a", Visibility: layer.Visibility{Public: true}},
		{ID: "u", UserDefined: true, Visibility: layer.Visibility{Users: []string{"alice"}}},
	})
	f.put("x", "1.0.0", "a", "alpha admin copy", "", true)
	f.put("x", "2.0.0", "u", "alpha personal copy", "", true)
	f.put("b", "1.0.0", "a", "bravo", "", true)
	if _, err := f.reg.RebuildOverlap(f.ctx); err != nil {
		t.Fatalf("RebuildOverlap: %v", err)
	}
	r, err := f.reg.CatalogOverlap(f.ctx, layer.Identity{Sub: "alice", IsAuthenticated: true}, OverlapQuery{})
	if err != nil {
		t.Fatalf("CatalogOverlap: %v", err)
	}
	var layers []string
	for _, d := range r.Diagnostics {
		for _, p := range d.Peers {
			layers = append(layers, d.ArtifactID+"@"+d.Layer+">"+p.ArtifactID+"@"+p.Layer)
		}
	}
	sort.Strings(layers)
	got := fmt.Sprintf("%s computed=%d total=%d", strings.Join(layers, ","), *r.SemanticOverlap.Computed, *r.SemanticOverlap.Total)
	if want := "b@a>x@a,x@a>b@a computed=2 total=2"; got != want {
		t.Errorf("alice's report = %s, want %s", got, want)
	}
}
