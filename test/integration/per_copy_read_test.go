package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/store"
)

// The package digest that every copy of lwID in the per-copy worlds carries,
// and the one alice's personal copy carries.
var (
	pcDigest         = strings.Repeat("a", 64)
	pcPersonalDigest = strings.Repeat("b", 64)
)

// pcWorld selects what the per-copy worlds hold besides org-defaults, which
// carol sees, and the team-finance and alice-personal registrations.
type pcWorld struct {
	// hidden stores the copies that a layer carol cannot see contributes:
	// team-finance's copy of lwID at another version with the package of
	// org-defaults' copy, linked to the same bundle; team-finance's copy of
	// a source ID that org-defaults also serves, with an edge to tools/bbb;
	// and a team-finance artifact with an edge to tools/bbb.
	hidden bool
	// personal stores alice's personal copies: lwID linked to a bundle of its
	// own, and the source ID with an edge to tools/bbb.
	personal bool
}

// pcEnv is one per-copy world served over HTTP, with the digests of the
// bundle org-defaults' copy links and of the bundle alice's copy links.
type pcEnv struct {
	*lwEnv
	shared, personal string
}

// newPCEnv stores w over a SQLite store and serves it. Every copy of one ID
// in two layers is a second copy that exists today: its versions differ, so
// the store's transitional index admits it.
func newPCEnv(t *testing.T, b pcBundles, w pcWorld) *pcEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: lwTenant, Name: lwTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	base, _ := time.Parse(time.RFC3339, lwRev1)
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-defaults", Order: 1, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "team-finance", Order: 2, Groups: []string{lwFinance}})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "alice-personal", Order: 1, UserDefined: true, Owner: "alice", Users: []string{"alice"}})
	put := func(layerID, id, ver, desc, digest string, at time.Time) {
		m := lwRow(id, layerID, ver, layerID+"\n", at)
		m.Description = desc
		m.Frontmatter = []byte("---\ntype: agent\ndescription: " + desc + "\n---\n" + layerID + "\n")
		if digest != "" {
			m.PackageDigest = "sha256:" + digest
		}
		rlvManifest(t, st, m)
	}
	edge := func(layerID, from string) {
		if err := st.PutDependency(ctx, lwTenant, store.DependencyEdge{From: from, To: "tools/bbb", Kind: "delegates_to", Layer: layerID}, ""); err != nil {
			t.Fatalf("PutDependency: %v", err)
		}
	}
	put("org-defaults", lwID, "1.0.0", "Pay an invoice.", pcDigest, base)
	put("org-defaults", "tools/aaa", "1.0.0", "Shared ledger helper.", "", base)
	put("org-defaults", "tools/bbb", "1.0.0", "Shared ledger helper.", "", base)
	put("org-defaults", "ops/source", "1.0.0", "Routes tickets.", "", base)
	shared, personal := b.shared, b.personal
	links := []store.VersionAttestations{pcLink("org-defaults", lwID, "1.0.0", shared)}
	if w.hidden {
		put("team-finance", lwID, "1.2.0", "Pay an invoice.", pcDigest, base.Add(time.Hour))
		put("team-finance", "ops/source", "2.0.0", "Routes tickets.", "", base.Add(time.Hour))
		put("team-finance", "fin/hidden", "1.0.0", "Files expense reports.", "", base)
		edge("team-finance", "ops/source")
		edge("team-finance", "fin/hidden")
		links = append(links, pcLink("team-finance", lwID, "1.2.0", shared))
	}
	if w.personal {
		put("alice-personal", lwID, "1.3.0", "Pay an invoice.", pcPersonalDigest, base.Add(2*time.Hour))
		put("alice-personal", "ops/source", "3.0.0", "Routes tickets.", "", base.Add(2*time.Hour))
		edge("alice-personal", "ops/source")
		links = append(links, pcLink("alice-personal", lwID, "1.3.0", personal))
	}
	writes := store.AttestationWrites{Versions: links}
	for _, b := range [][]byte{shared, personal} {
		writes.Bundles = append(writes.Bundles, store.StoredAttestation{Digest: attest.AttestationDigest(b), Bundle: b, StoredAt: base})
	}
	if _, err := st.WriteAttestations(ctx, lwTenant, "", "", writes); err != nil {
		t.Fatalf("WriteAttestations: %v", err)
	}
	return &pcEnv{lwEnv: serveLW(t, st), shared: attest.AttestationDigest(shared), personal: attest.AttestationDigest(personal)}
}

// pcBundles are the bundles of the per-copy worlds: shared lists the package
// of lwID that org-defaults' copy carries, and personal the package of
// alice's copy. A signature differs on every signing, so the worlds of one
// comparison store the same bytes.
type pcBundles struct {
	shared, personal []byte
}

// newPCBundles signs the bundles of the per-copy worlds.
func newPCBundles(t *testing.T) pcBundles {
	t.Helper()
	h := sh.New(t)
	bundle := func(name, digest string) []byte {
		return h.DSSEBundle(sh.Statement(t, asPredicateType, sh.Subject{Name: name, SHA256: digest}))
	}
	return pcBundles{shared: bundle(lwID+"@1.0.0", pcDigest), personal: bundle(lwID+"@1.3.0", pcPersonalDigest)}
}

// pcLink links the stored row of id at ver in layerID to bundle.
func pcLink(layerID, id, ver string, bundle []byte) store.VersionAttestations {
	return store.VersionAttestations{Layer: layerID, ArtifactID: id, Version: ver, Links: []store.AttestationLink{{
		PredicateType: asPredicateType, Instance: "github", SignerIssuer: "iss", SignerIdentity: "id",
		Digest: attest.AttestationDigest(bundle), Verdict: store.VerdictUnverified,
	}}}
}

// pcSearchPath is a search whose query matches tools/aaa and tools/bbb with
// equal lexical scores, so the dependency ranking signal decides their order.
const pcSearchPath = "/v1/search_artifacts?query=ledger+helper"

// pcAnswers returns what carol observes from the read channels this PR
// changes: the bundle read of the shared bundle, the same read as a
// revalidation, the search whose order the dependency ranking decides, and
// the audit events those requests record.
func (e *pcEnv) pcAnswers(t *testing.T, user string) string {
	t.Helper()
	e.takeEvents(t)
	var b strings.Builder
	for _, r := range []lwResponse{
		e.do(t, http.MethodGet, "/v1/attestations/"+e.shared, user, nil, nil),
		e.do(t, http.MethodGet, "/v1/attestations/"+e.shared, user, map[string]string{"If-None-Match": `"` + e.shared + `"`}, nil),
		e.do(t, http.MethodGet, pcSearchPath, user, nil, nil),
	} {
		b.WriteString(r.comparable() + "\n---\n")
	}
	b.Write(e.takeEvents(t))
	return b.String()
}

// Spec: §7.3.5 (Serving bundles), §4.7.3 (Visibility), §4.6 (Same-ID copies)
// — the read half of the oracle tests over second copies that exist today:
// two worlds that differ only in whether team-finance, a layer carol cannot
// see, holds a copy of an ID she can load at another version with the same
// package, a copy of a source ID she is served, and an artifact that depends
// on one she can find give carol byte-identical answers from the bundle
// endpoint, its revalidation, and search, and byte-identical audit events.
func TestPerCopyOracle_HiddenLayerChangesNoReadAnswer(t *testing.T) {
	t.Parallel()
	b := newPCBundles(t)
	without := newPCEnv(t, b, pcWorld{}).pcAnswers(t, "carol")
	with := newPCEnv(t, b, pcWorld{hidden: true}).pcAnswers(t, "carol")
	if without != with {
		t.Errorf("a hidden layer changed carol's answers:\n--- without\n%s\n--- with\n%s", without, with)
	}
	if !strings.Contains(without, "OK\n") || !strings.Contains(without, `"bundle":`) {
		t.Errorf("carol is not served the bundle org-defaults links:\n%s", without)
	}
	if aaa, bbb := strings.Index(without, `"tools/aaa"`), strings.Index(without, `"tools/bbb"`); aaa < 0 || bbb < 0 || aaa > bbb {
		t.Errorf("carol's search does not rank tools/aaa first on the identifier tie:\n%s", without)
	}
}

// Spec: §7.3.5 (Serving bundles), §4.6 (Same-ID copies) — the bundle endpoint
// matches a link to the caller's visible rows by layer, ID, and version, and
// the visible rows include an overridden copy: alice, whose personal copy of
// lwID the admin copies override in a bare load, is served the bundle that
// only her copy links, because she can load that copy with a layer
// qualifier. bob, who cannot see her layer, receives registry.not_found.
func TestPerCopyAttestation_OverriddenCopyAdmitsItsLinks(t *testing.T) {
	t.Parallel()
	e := newPCEnv(t, newPCBundles(t), pcWorld{hidden: true, personal: true})
	alice := e.do(t, http.MethodGet, "/v1/attestations/"+e.personal, "alice", nil, nil)
	bob := e.do(t, http.MethodGet, "/v1/attestations/"+e.personal, "bob", nil, nil)
	shared := e.do(t, http.MethodGet, "/v1/attestations/"+e.shared, "carol", nil, nil)
	if alice.status != http.StatusOK || bob.status != http.StatusNotFound || !bytes.Contains(bob.body, []byte(`"registry.not_found"`)) ||
		shared.status != http.StatusOK {
		t.Errorf("alice %d %s; bob %d %s; carol %d %s; want 200, registry.not_found, and 200",
			alice.status, alice.body, bob.status, bob.body, shared.status, shared.body)
	}
}

// pcRanked returns the result IDs of the ranking search for user.
func (e *pcEnv) pcRanked(t *testing.T, user string) []string {
	t.Helper()
	return e.pcRankedPath(t, user, pcSearchPath)
}

// pcRankedPath returns the result IDs of the search at path for user.
func (e *pcEnv) pcRankedPath(t *testing.T, user, path string) []string {
	t.Helper()
	r := e.do(t, http.MethodGet, path, user, nil, nil)
	var body struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatalf("decode search %s: %v", r.body, err)
	}
	ids := make([]string, 0, len(body.Results))
	for _, res := range body.Results {
		ids = append(ids, res.ID)
	}
	return ids
}

// Spec: §4.7.3 (Visibility) — the dependency ranking signal counts, for an
// artifact the caller can resolve, only the edges whose recording layer is
// the caller's serving layer for their source. alice's own personal layer
// serves her ops/source, so its edge raises tools/bbb in her search. erin, a
// tenant admin searching with the diagnostic override, sees alice's layer
// below org-defaults, which serves erin ops/source, so the personal copy's
// edge adds nothing to erin's rank. bob, who sees team-finance, is ranked by
// the team-finance edges.
func TestPerCopyRanking_CountsServingSourcesOnly(t *testing.T) {
	t.Parallel()
	b := newPCBundles(t)
	personal := newPCEnv(t, b, pcWorld{personal: true})
	if err := personal.st.GrantAdmin(context.Background(), store.AdminGrant{UserID: "erin", OrgID: lwTenant}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	alice := personal.pcRanked(t, "alice")
	erin := personal.pcRankedPath(t, "erin", pcSearchPath+"&as_admin=true")
	bob := newPCEnv(t, b, pcWorld{hidden: true, personal: true}).pcRanked(t, "bob")
	if strings.Join(alice, ",") != "tools/bbb,tools/aaa" || strings.Join(erin, ",") != "tools/aaa,tools/bbb" ||
		strings.Join(bob, ",") != "tools/bbb,tools/aaa" {
		t.Errorf("alice ranks %v, want tools/bbb first; erin ranks %v, want tools/aaa first; bob ranks %v, want tools/bbb first", alice, erin, bob)
	}
}
