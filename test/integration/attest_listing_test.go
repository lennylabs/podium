package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// listingFixture serves a catalog whose versions hold each attestation
// outcome, over HTTP. The layer org is public, team is visible to alice,
// broken is public with a trust policy the installed check calls invalid,
// and secret, present only when the fixture is built with it, is visible to
// bob alone. failPolicy makes the policy check fail.
type listingFixture struct {
	ts         *httptest.Server
	failPolicy *atomic.Bool
}

// listingEvaluated is the evaluation time of every evaluated version.
var listingEvaluated = time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC)

// listingRequirement is the requirement position of the fixture's artifact
// failures.
var listingRequirement = 0

// listingRow is one version the fixture stores.
type listingRow struct {
	layer, id, version, typ, outcome string
}

// listingRows are the versions of the fixture's visible layers. Every
// description names an invoice, so the query "invoice" matches each one.
var listingRows = []listingRow{
	{"org", "finance/ap/pay-invoice", "1.0.0", "skill", store.OutcomeFailed},
	{"org", "finance/ap/pay-invoice", "1.2.0", "skill", store.OutcomeVerified},
	{"org", "finance/ap/match-po", "2.0.1", "skill", store.OutcomeVerified},
	{"org", "finance/ap/archive", "1.0.0", "rule", store.OutcomeNotEvaluated},
	{"org", "finance/ops/rotate-keys", "1.0.0", "hook", store.OutcomeFailed},
	{"team", "finance/ap/team-review", "1.0.0", "agent", store.OutcomeVerified},
	{"broken", "finance/ap/legacy-export", "1.0.0", "skill", store.OutcomeVerified},
}

// listingHiddenRows are the versions of the secret layer, under the same
// domains as the visible ones and with every outcome.
var listingHiddenRows = []listingRow{
	{"secret", "finance/ap/secret-pay", "1.0.0", "skill", store.OutcomeVerified},
	{"secret", "finance/ap/secret-hook", "1.0.0", "hook", store.OutcomeFailed},
	{"secret", "finance/ap/secret-plain", "1.0.0", "rule", store.OutcomeNotEvaluated},
}

// newListingFixture stores the fixture's layers and versions in st, with the
// secret layer when hidden is set, and serves them.
func newListingFixture(t *testing.T, st store.Store, hidden bool) *listingFixture {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatal(err)
	}
	layers := []store.LayerConfig{
		{ID: "org", Public: true},
		{ID: "team", Users: []string{"alice"}},
		{ID: "broken", Public: true},
	}
	rows := listingRows
	if hidden {
		layers = append(layers, store.LayerConfig{ID: "secret", Users: []string{"bob"}})
		rows = append(append([]listingRow{}, listingRows...), listingHiddenRows...)
	}
	for _, l := range layers {
		l.TenantID, l.SourceType, l.LocalPath = "default", "local", t.TempDir()
		if err := st.PutLayerConfig(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range rows {
		if err := st.PutManifest(ctx, listingRecord(r)); err != nil {
			t.Fatalf("PutManifest %s@%s: %v", r.id, r.version, err)
		}
	}
	fail := &atomic.Bool{}
	reg := core.New(st, "default", nil).WithAttestationPolicyCheck(func(_ context.Context, lc store.LayerConfig) (string, error) {
		if fail.Load() {
			return "", errors.New("tenant floor unreadable")
		}
		if lc.ID == "broken" {
			return "below_floor", nil
		}
		return "", nil
	})
	srv := server.New(reg, server.WithIdentityResolver(func(r *http.Request) layer.Identity {
		sub := r.Header.Get(asUserHeader)
		var scopes []string
		if v := r.Header.Get(asScopesHeader); v != "" {
			scopes = strings.Split(v, ",")
		}
		return layer.Identity{Sub: sub, IsAuthenticated: sub != "", Scopes: scopes}
	}))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &listingFixture{ts: ts, failPolicy: fail}
}

// listingRecord is the stored row of r, with the failure of a failed row.
func listingRecord(r listingRow) store.ManifestRecord {
	name := r.id[strings.LastIndex(r.id, "/")+1:]
	fm := "---\ntype: " + r.typ + "\nversion: " + r.version + "\ndescription: Handles the invoice step " + name + "\n---\n"
	rec := store.ManifestRecord{
		TenantID: "default", ArtifactID: r.id, Version: r.version, ContentHash: "sha256:" + strings.Repeat("0", 56) + name[:min(8, len(name))],
		Type: r.typ, Description: "Handles the invoice step " + name, Layer: r.layer,
		IngestedAt: listingEvaluated, Frontmatter: []byte(fm), Body: []byte(fm + "\nBody.\n"),
		AttestationOutcome: r.outcome,
	}
	if r.outcome != store.OutcomeNotEvaluated {
		rec.AttestationEvaluatedAt = &listingEvaluated
	}
	if r.outcome == store.OutcomeFailed {
		rec.AttestationFailure = &store.AttestationFailure{Code: "ingest.attestation_missing", Scope: "artifact",
			Constraint: "no_accepted_bundle", Requirement: &listingRequirement}
	}
	return rec
}

// get sends a GET as user with the read scopes in scopes, when set, and
// returns the status and the body.
func (f *listingFixture) get(t *testing.T, path, user, scopes string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(asUserHeader, user)
	if scopes != "" {
		req.Header.Set(asScopesHeader, scopes)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// listedEntry is the part of a search result or a notable entry the listing
// tests read.
type listedEntry struct {
	ID                 string              `json:"id"`
	Version            string              `json:"version"`
	Layer              string              `json:"layer"`
	AttestationOutcome *core.ServedOutcome `json:"attestation_outcome"`
}

// searchListing is the part of a search response the listing tests read.
type searchListing struct {
	TotalMatched int           `json:"total_matched"`
	Results      []listedEntry `json:"results"`
}

// search runs a search as alice and decodes it.
func (f *listingFixture) search(t *testing.T, query string) searchListing {
	t.Helper()
	st, body := f.get(t, "/v1/search_artifacts?"+query, "alice", "")
	if st != http.StatusOK {
		t.Fatalf("search %s: %d %s", query, st, body)
	}
	var out searchListing
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

// outcomesByID maps each listed ID to its served outcome, "not_evaluated"
// for an entry that carries none, and the failure code and constraint of a
// failed entry after a slash.
func outcomesByID(entries []listedEntry) map[string]string {
	out := map[string]string{}
	for _, e := range entries {
		o := "not_evaluated"
		if e.AttestationOutcome != nil {
			o = e.AttestationOutcome.Outcome
			if f := e.AttestationOutcome.Failure; f != nil {
				o += "/" + f.Code + "/" + f.Scope + "/" + f.Constraint
			}
		}
		out[e.ID+"@"+e.Version] = o
	}
	return out
}

// equalOutcomes reports whether got and want hold the same entries.
func equalOutcomes(got, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// listingWant is the served outcome of each artifact alice sees, at its
// latest version.
var listingWant = map[string]string{
	"finance/ap/pay-invoice@1.2.0":   "verified",
	"finance/ap/match-po@2.0.1":      "verified",
	"finance/ap/archive@1.0.0":       "not_evaluated",
	"finance/ops/rotate-keys@1.0.0":  "failed/ingest.attestation_missing/artifact/no_accepted_bundle",
	"finance/ap/team-review@1.0.0":   "verified",
	"finance/ap/legacy-export@1.0.0": "failed/ingest.attestation_policy_invalid/layer/below_floor",
}

// Spec: §7.2 (Attestation outcome of a listed artifact), §4.7.11 (Served
// outcome) — each search result carries the outcome the registry serves for
// its latest version: a verified latest version over a failed older one
// reads verified, a not_evaluated version carries no member, and a verified
// version of a layer whose policy is invalid reads failed with
// ingest.attestation_policy_invalid and the scope layer.
func TestAttestListing_SearchResultsCarryServedOutcome(t *testing.T) {
	t.Parallel()
	for _, s := range ingestConvergenceStores(t) {
		t.Run(s.name, func(t *testing.T) {
			f := newListingFixture(t, s.open(t), false)
			res := f.search(t, "query=invoice&top_k=50")
			if got := outcomesByID(res.Results); !equalOutcomes(got, listingWant) || res.TotalMatched != len(listingWant) {
				t.Errorf("total %d, outcomes %v, want %v", res.TotalMatched, got, listingWant)
			}
			_, body := f.get(t, "/v1/search_artifacts?query=archive&type=rule", "alice", "")
			if strings.Contains(body, "attestation_outcome") {
				t.Errorf("a not_evaluated result carries attestation_outcome: %s", body)
			}
			for _, e := range res.Results {
				if o := e.AttestationOutcome; o != nil && o.EvaluatedAt != listingEvaluated.Format(time.RFC3339Nano) {
					t.Errorf("%s evaluated_at = %q", e.ID, o.EvaluatedAt)
				}
			}
		})
	}
}

// Spec: §7.2 (Attestation outcome filter) — the attestation_outcome filter
// matches the served outcome of the latest version before the top_k cut, so
// total_matched counts the matching artifacts alone, and the policy-invalid
// version matches failed.
func TestAttestListing_SearchFilterNarrowsTotalMatched(t *testing.T) {
	t.Parallel()
	f := newListingFixture(t, store.NewMemory(), false)
	for outcome, want := range map[string][]string{
		"verified":      {"finance/ap/match-po@2.0.1", "finance/ap/pay-invoice@1.2.0", "finance/ap/team-review@1.0.0"},
		"failed":        {"finance/ap/legacy-export@1.0.0", "finance/ops/rotate-keys@1.0.0"},
		"not_evaluated": {"finance/ap/archive@1.0.0"},
	} {
		res := f.search(t, "query=invoice&top_k=50&attestation_outcome="+outcome)
		got := outcomesByID(res.Results)
		if res.TotalMatched != len(want) || len(got) != len(want) {
			t.Errorf("%s: total %d, results %v, want %v", outcome, res.TotalMatched, got, want)
		}
		for _, id := range want {
			if !strings.HasPrefix(got[id], outcome) {
				t.Errorf("%s: %s reads %q", outcome, id, got[id])
			}
		}
		cut := f.search(t, "query=invoice&top_k=1&attestation_outcome="+outcome)
		if cut.TotalMatched != len(want) || len(cut.Results) != 1 {
			t.Errorf("%s with top_k=1: total %d, %d results, want total %d and one result",
				outcome, cut.TotalMatched, len(cut.Results), len(want))
		}
	}
	browse := f.search(t, "scope=finance/ap&attestation_outcome=verified&top_k=50")
	if browse.TotalMatched != 3 {
		t.Errorf("browse with the filter: total %d, want 3", browse.TotalMatched)
	}
}

// Spec: §7.2 (Attestation outcome filter), §6.10 — a filter value that names
// no outcome is refused with registry.invalid_argument.
// Matrix: §6.10 (registry.invalid_argument)
func TestAttestListing_SearchFilterRefusesUnknownOutcome(t *testing.T) {
	t.Parallel()
	f := newListingFixture(t, store.NewMemory(), false)
	for _, v := range []string{"passed", "Verified", "unverified"} {
		st, body := f.get(t, "/v1/search_artifacts?query=invoice&attestation_outcome="+v, "alice", "")
		if st != http.StatusBadRequest || !strings.Contains(body, `"registry.invalid_argument"`) {
			t.Errorf("%s: %d %s, want 400 registry.invalid_argument", v, st, body)
		}
	}
}

// Spec: §7.2 (Attestation outcome of a listed artifact) — each load_domain
// notable entry carries the served outcome of the version it names.
func TestAttestListing_LoadDomainNotableCarriesServedOutcome(t *testing.T) {
	t.Parallel()
	f := newListingFixture(t, store.NewMemory(), false)
	st, body := f.get(t, "/v1/load_domain?path=finance/ap", "alice", "")
	if st != http.StatusOK {
		t.Fatalf("load_domain: %d %s", st, body)
	}
	var res struct {
		Notable []listedEntry `json:"notable"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for k, v := range listingWant {
		if strings.HasPrefix(k, "finance/ap/") {
			want[k] = v
		}
	}
	if got := outcomesByID(res.Notable); !equalOutcomes(got, want) {
		t.Errorf("notable outcomes %v, want %v", got, want)
	}
}

// Spec: §7.2 (Attestation outcome of a listed artifact), §7.3.5 (Attestation
// coverage), §4.6 (Same-ID copies) — when two layers alice sees each hold a
// copy of one ID, at a version and with an outcome of its own, a search
// result and a notable entry carry the outcome of the copy their layer
// member names, search and load_domain name the same copy, and the coverage
// report counts the artifact once, under that layer and with that outcome.
// The test checks the agreement of the three reads. A store keeps one
// layer's row of a version, so the copies differ in version, and the keying
// of the outcome lookup is pinned by TestWithOutcomes_ReadsTheCopyTheEntryNames
// in pkg/registry/core.
func TestAttestListing_SameIDCopiesCarryTheirOwnOutcome(t *testing.T) {
	t.Parallel()
	for _, s := range ingestConvergenceStores(t) {
		t.Run(s.name, func(t *testing.T) {
			st := s.open(t)
			f := newListingFixture(t, st, false)
			outcomes := map[string]string{"org": store.OutcomeVerified, "team": store.OutcomeFailed}
			versions := map[string]string{"org": "1.0.0", "team": "1.1.0"}
			for l, o := range outcomes {
				if err := st.PutManifest(context.Background(), listingRecord(listingRow{l, "finance/ap/shared-copy", versions[l], "skill", o})); err != nil {
					t.Fatalf("PutManifest %s: %v", l, err)
				}
			}
			check := func(where string, entries []listedEntry) string {
				t.Helper()
				for _, e := range entries {
					if e.ID != "finance/ap/shared-copy" {
						continue
					}
					got := store.OutcomeNotEvaluated
					if e.AttestationOutcome != nil {
						got = e.AttestationOutcome.Outcome
					}
					if want, ok := outcomes[e.Layer]; !ok || got != want || e.Version != versions[e.Layer] {
						t.Errorf("%s: the entry of layer %q at %s carries %s, want the version and the outcome of that copy, %s at %s",
							where, e.Layer, e.Version, got, want, versions[e.Layer])
					}
					return e.Layer
				}
				t.Fatalf("%s lists no finance/ap/shared-copy", where)
				return ""
			}
			served := check("search", f.search(t, "query=invoice&top_k=50").Results)
			code, body := f.get(t, "/v1/load_domain?path=finance/ap", "alice", "")
			if code != http.StatusOK {
				t.Fatalf("load_domain: %d %s", code, body)
			}
			var dom struct {
				Notable []listedEntry `json:"notable"`
			}
			if err := json.Unmarshal([]byte(body), &dom); err != nil {
				t.Fatal(err)
			}
			if l := check("load_domain", dom.Notable); l != served {
				t.Errorf("load_domain serves the copy of %s, search the copy of %s", l, served)
			}
			code, body = f.get(t, "/v1/attestation_coverage", "alice", "")
			if code != http.StatusOK {
				t.Fatalf("coverage: %d %s", code, body)
			}
			r := coverageReport(t, body)
			if r.Totals.Artifacts != len(listingWant)+1 {
				t.Errorf("coverage counts %d artifacts, want %d: the shared ID counts once", r.Totals.Artifacts, len(listingWant)+1)
			}
			for _, l := range r.Layers {
				failed := false
				for _, fa := range l.FailedArtifacts {
					failed = failed || fa.ID == "finance/ap/shared-copy"
				}
				if want := l.Layer == served && outcomes[served] == store.OutcomeFailed; failed != want {
					t.Errorf("layer %s lists the shared ID as failed: %v, want %v", l.Layer, failed, want)
				}
			}
		})
	}
}

// compact returns body without the indentation the registry writes.
func compact(t *testing.T, body string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(body)); err != nil {
		t.Fatalf("compact %s: %v", body, err)
	}
	return b.String()
}

// coverageReport decodes a coverage response into the core type.
func coverageReport(t *testing.T, body string) core.AttestationCoverage {
	t.Helper()
	var r core.AttestationCoverage
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("decode coverage %s: %v", body, err)
	}
	return r
}

// Spec: §7.3.5 (Attestation coverage), §4.7.11 (Served outcome) — the report
// counts each artifact alice sees at its latest version by its served
// outcome, for the catalog, per layer in the order of the usage report, and
// per type, and lists each layer's failed artifacts with their failure.
func TestAttestCoverage_CountsServedOutcomesPerLayerAndType(t *testing.T) {
	t.Parallel()
	for _, s := range ingestConvergenceStores(t) {
		t.Run(s.name, func(t *testing.T) {
			f := newListingFixture(t, s.open(t), false)
			st, body := f.get(t, "/v1/attestation_coverage", "alice", "")
			if st != http.StatusOK {
				t.Fatalf("coverage: %d %s", st, body)
			}
			r := coverageReport(t, body)
			wantTotals := core.CoverageCounts{Artifacts: 6, Verified: 3, Failed: 2, NotEvaluated: 1}
			if r.Totals.CoverageCounts != wantTotals ||
				r.Totals.ByType["skill"] != (core.CoverageCounts{Artifacts: 3, Verified: 2, Failed: 1}) ||
				r.Totals.ByType["hook"] != (core.CoverageCounts{Artifacts: 1, Failed: 1}) ||
				r.Totals.ByType["rule"] != (core.CoverageCounts{Artifacts: 1, NotEvaluated: 1}) ||
				r.Totals.ByType["agent"] != (core.CoverageCounts{Artifacts: 1, Verified: 1}) || len(r.Totals.ByType) != 4 {
				t.Errorf("totals = %+v", r.Totals)
			}
			_, usage := f.get(t, "/v1/usage", "alice", "")
			var u struct {
				Layers []struct {
					Layer string `json:"layer"`
				} `json:"layers"`
			}
			if err := json.Unmarshal([]byte(usage), &u); err != nil {
				t.Fatal(err)
			}
			if len(r.Layers) != len(u.Layers) || len(r.Layers) != 3 {
				t.Fatalf("layers = %+v, usage layers = %+v", r.Layers, u.Layers)
			}
			byLayer := map[string]core.LayerCoverage{}
			for i, l := range r.Layers {
				if l.Layer != u.Layers[i].Layer {
					t.Errorf("layer %d is %s, the usage report lists %s", i, l.Layer, u.Layers[i].Layer)
				}
				byLayer[l.Layer] = l
			}
			org := byLayer["org"]
			if org.CoverageCounts != (core.CoverageCounts{Artifacts: 4, Verified: 2, Failed: 1, NotEvaluated: 1}) ||
				len(org.FailedArtifacts) != 1 || org.FailedArtifacts[0].ID != "finance/ops/rotate-keys" ||
				org.FailedArtifacts[0].Type != "hook" || org.FailedArtifacts[0].Version != "1.0.0" ||
				org.FailedArtifacts[0].Failure == nil || org.FailedArtifacts[0].Failure.Constraint != "no_accepted_bundle" ||
				org.FailedArtifacts[0].Failure.Requirement == nil || *org.FailedArtifacts[0].Failure.Requirement != 0 {
				t.Errorf("org = %+v", org)
			}
			broken := byLayer["broken"]
			if broken.CoverageCounts != (core.CoverageCounts{Artifacts: 1, Failed: 1}) || len(broken.FailedArtifacts) != 1 ||
				broken.FailedArtifacts[0].Failure.Code != "ingest.attestation_policy_invalid" {
				t.Errorf("broken = %+v", broken)
			}
			if team := byLayer["team"]; team.CoverageCounts != (core.CoverageCounts{Artifacts: 1, Verified: 1}) ||
				team.FailedArtifacts == nil || len(team.FailedArtifacts) != 0 {
				t.Errorf("team = %+v", team)
			}
			if !strings.Contains(compact(t, body), `"failed_artifacts":[]`) {
				t.Errorf("a layer with no failure carries no empty failed_artifacts: %s", body)
			}
		})
	}
}

// Spec: §7.3.5 (Attestation coverage), §4.6, §6.3.1 — an anonymous caller is
// counted over the public layers alone, a layer it cannot see is absent, and
// read scopes count only the artifacts they allow while the caller's layers
// stay listed.
func TestAttestCoverage_CountsOnlyWhatTheCallerSees(t *testing.T) {
	t.Parallel()
	f := newListingFixture(t, store.NewMemory(), true)
	_, body := f.get(t, "/v1/attestation_coverage", "", "")
	anon := coverageReport(t, body)
	if anon.Totals.CoverageCounts != (core.CoverageCounts{Artifacts: 5, Verified: 2, Failed: 2, NotEvaluated: 1}) || len(anon.Layers) != 2 {
		t.Errorf("anonymous report = %s", body)
	}
	for _, hidden := range []string{"team", "secret", "secret-pay", "secret-hook"} {
		if strings.Contains(body, hidden) {
			t.Errorf("the anonymous report names %s: %s", hidden, body)
		}
	}
	_, body = f.get(t, "/v1/attestation_coverage", "bob", "")
	if bob := coverageReport(t, body); bob.Totals.Artifacts != 8 || !strings.Contains(compact(t, body), `"layer":"secret"`) {
		t.Errorf("bob's report = %s", body)
	}
	_, body = f.get(t, "/v1/attestation_coverage", "alice", "podium:read:finance/ops/*")
	scoped := coverageReport(t, body)
	if scoped.Totals.CoverageCounts != (core.CoverageCounts{Artifacts: 1, Failed: 1}) || len(scoped.Layers) != 3 ||
		strings.Contains(body, "pay-invoice") {
		t.Errorf("scoped report = %s", body)
	}
}

// Spec: §7.2 (Attestation outcome filter), §7.3.5 (Attestation coverage),
// §4.6 — every listing alice reads is byte-identical whether or not a layer
// she cannot see exists, though the hidden layer holds artifacts with every
// outcome under the same domains: the search and its filters, total_matched,
// the domain map, and the coverage report reveal nothing about it.
func TestAttestListing_HiddenLayerChangesNoByte(t *testing.T) {
	t.Parallel()
	for name, open := range storesUnderTest(t) {
		t.Run(name, func(t *testing.T) {
			hiddenLayerChangesNoByte(t, open)
		})
	}
}

// hiddenLayerChangesNoByte compares the listings of a fixture with the secret
// layer and one without it, each over its own store from open.
func hiddenLayerChangesNoByte(t *testing.T, open func(*testing.T) store.Store) {
	without := newListingFixture(t, open(t), false)
	with := newListingFixture(t, open(t), true)
	for _, path := range []string{
		"/v1/search_artifacts?query=invoice&top_k=50",
		"/v1/search_artifacts?query=invoice&top_k=2",
		"/v1/search_artifacts?query=invoice&top_k=50&attestation_outcome=verified",
		"/v1/search_artifacts?query=invoice&top_k=1&attestation_outcome=failed",
		"/v1/search_artifacts?query=invoice&top_k=50&attestation_outcome=not_evaluated",
		"/v1/search_artifacts?scope=finance/ap&top_k=50&attestation_outcome=verified",
		"/v1/load_domain?path=finance/ap",
		"/v1/attestation_coverage",
	} {
		for _, user := range []string{"alice", ""} {
			s1, b1 := without.get(t, path, user, "")
			s2, b2 := with.get(t, path, user, "")
			if s1 != http.StatusOK || s1 != s2 || b1 != b2 {
				t.Errorf("%s as %q differs with the hidden layer:\nwithout %d %s\nwith    %d %s", path, user, s1, b1, s2, b2)
			}
		}
	}
	if _, body := with.get(t, "/v1/search_artifacts?query=invoice&top_k=50&attestation_outcome=verified", "bob", ""); !strings.Contains(body, "secret-pay") {
		t.Errorf("bob's filtered search misses the secret layer's verified artifact: %s", body)
	}
}

// Spec: §7.2 (Attestation outcome of a listed artifact), §7.3.5 (Attestation
// coverage), §4.7.11 (Served outcome) — a policy check that cannot decide a
// verified version's layer fails the search, the filtered search, the domain
// map, and the coverage report with registry.unavailable rather than serving
// the stored verified outcome.
func TestAttestListing_UndecidablePolicyFailsClosed(t *testing.T) {
	t.Parallel()
	f := newListingFixture(t, store.NewMemory(), false)
	f.failPolicy.Store(true)
	for _, path := range []string{
		"/v1/search_artifacts?query=invoice&top_k=50",
		"/v1/search_artifacts?query=invoice&attestation_outcome=verified",
		"/v1/load_domain?path=finance/ap",
		"/v1/attestation_coverage",
	} {
		if st, body := f.get(t, path, "alice", ""); st != http.StatusInternalServerError || !strings.Contains(body, `"registry.unavailable"`) {
			t.Errorf("%s: %d %s, want 500 registry.unavailable", path, st, body)
		}
	}
}

// Spec: §7.3.5 (Attestation coverage) — the report is a GET.
func TestAttestCoverage_RefusesOtherMethods(t *testing.T) {
	t.Parallel()
	f := newListingFixture(t, store.NewMemory(), false)
	resp, err := http.Post(f.ts.URL+"/v1/attestation_coverage", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(string(body), `"registry.invalid_argument"`) {
		t.Errorf("POST: %d %s", resp.StatusCode, body)
	}
}
