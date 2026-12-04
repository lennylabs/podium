package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
)

// asUserHeader names the identity of each request of the serving fixture.
const asUserHeader = "X-Test-User"

// asScopesHeader carries the comma-separated read and load scopes of a
// request of the serving fixture.
const asScopesHeader = "X-Test-Scopes"

// asPredicateType is the predicate type the serving fixture signs.
const asPredicateType = "https://slsa.dev/provenance/v1"

// servingFixture is a layer under require, visible to alice alone, whose
// signed content one cycle ingested, served over HTTP.
type servingFixture struct {
	st     store.Store
	cfg    *ingest.AttestationConfig
	ts     *httptest.Server
	bundle []byte
}

// servingPolicy is the trust policy of a serving fixture's layer and the
// bundles of a second signer that its attestation directory holds beside
// the covering bundle, built over the layer's subjects.
type servingPolicy struct {
	mode    string
	reqs    []store.TrustRequirement
	bundles func(h *sh.Harness, subjects []sh.Subject) [][]byte
}

// newServingFixture ingests a signed two-agent layer into st under require
// with one requirement and serves it.
func newServingFixture(t *testing.T, st store.Store) *servingFixture {
	t.Helper()
	return newServingFixtureWith(t, st, servingPolicy{mode: "require", reqs: []store.TrustRequirement{{
		PredicateType: asPredicateType,
		Signers:       []store.TrustSigner{{Issuer: sh.DefaultIssuer, Identity: sh.DefaultSAN, Instance: "github"}},
	}}})
}

// newServingFixtureWith ingests the signed two-agent layer into st under
// the policy p and serves it.
func newServingFixtureWith(t *testing.T, st store.Store, p servingPolicy) *servingFixture {
	t.Helper()
	ctx := context.Background()
	h := sh.New(t)
	root, err := sign.ParseAttestationRoot(h.TrustedRootJSON(sh.GitHubStyleRoot()...))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for p, body := range map[string]string{
		"finance/pay/ARTIFACT.md":   "---\ntype: agent\nversion: 1.0.0\ndescription: Pay an invoice\nsensitivity: low\n---\n\nPay.\n",
		"finance/close/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Close the books\nsensitivity: low\n---\n\nClose.\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	content, err := ingest.LayerContent(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	subjects := []sh.Subject{{Name: ".podium/layer", SHA256: strings.TrimPrefix(attest.LayerDigest(content), "sha256:")}}
	for _, s := range content.Subjects {
		subjects = append(subjects, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:")})
	}
	bundle := h.DSSEBundle(sh.Statement(t, asPredicateType, subjects...),
		sh.WithTimestamp(sh.TSAPrimary, sh.WithGenTime(h.Clock().Add(time.Minute))))
	attDir := filepath.Join(dir, ".podium", "attestations")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, attest.BundleFileName(bundle)), bundle, 0o644); err != nil {
		t.Fatal(err)
	}
	if p.bundles != nil {
		for _, b := range p.bundles(h, subjects) {
			if err := os.WriteFile(filepath.Join(attDir, attest.BundleFileName(b)), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "team", SourceType: "local", LocalPath: dir,
		Users: []string{"alice"}, TrustMode: p.mode, TrustRequirements: p.reqs}); err != nil {
		t.Fatal(err)
	}
	cfg := &ingest.AttestationConfig{Instances: map[string]sign.AttestationInstance{"github": {Name: "github", Root: root}}}
	claim, _, claimed, err := ingest.ClaimLayer(ctx, st, "default", "team")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "default", LayerID: "team", IngestClaim: claim,
		Files: source.ConfinedFS(dir), Attestation: cfg.Cycle(claimed, claim)}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	reg := core.New(st, "default", nil).WithAttestationPolicyCheck(cfg.PolicyConstraint)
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
	return &servingFixture{st: st, cfg: cfg, ts: ts, bundle: bundle}
}

// do sends a request as user and returns the status, the headers, and the
// body.
func (f *servingFixture) do(t *testing.T, method, path, user string, body []byte) (int, http.Header, []byte) {
	t.Helper()
	return f.doIfNoneMatch(t, method, path, user, body, "")
}

// doIfNoneMatch is do with an If-None-Match header, sent when etag is set.
func (f *servingFixture) doIfNoneMatch(t *testing.T, method, path, user string, body []byte, etag string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(asUserHeader, user)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw
}

// provenance is the part of a load response or a batch entry the serving
// tests read.
type provenance struct {
	Attestations       []core.AttestationReference `json:"attestations"`
	AttestationOutcome *core.ServedOutcome         `json:"attestation_outcome"`
}

// storesUnderTest returns the in-memory and the SQLite store.
func storesUnderTest(t *testing.T) map[string]func(*testing.T) store.Store {
	return map[string]func(*testing.T) store.Store{
		"memory": func(*testing.T) store.Store { return store.NewMemory() },
		"sqlite": func(t *testing.T) store.Store {
			s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		},
	}
}

// Spec: §7.2 (Attestation members), §7.6.2, §4.7.11 (Attestation storage,
// Attestation outcome) — a load_artifact response and an ok batch entry carry
// the verified link of the served version, with its signer and attested
// time, and the verified outcome.
func TestAttestServing_LoadAndBatchCarryProvenance(t *testing.T) {
	t.Parallel()
	for name, open := range storesUnderTest(t) {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t, open(t))
			status, _, raw := f.do(t, http.MethodGet, "/v1/load_artifact?id=finance/pay", "alice", nil)
			if status != http.StatusOK {
				t.Fatalf("load = %d: %s", status, raw)
			}
			var load provenance
			if err := json.Unmarshal(raw, &load); err != nil {
				t.Fatal(err)
			}
			digest := attest.AttestationDigest(f.bundle)
			if len(load.Attestations) != 1 {
				t.Fatalf("attestations %+v", load.Attestations)
			}
			a := load.Attestations[0]
			if a.Digest != digest || a.Verdict != "verified" || a.PredicateType != asPredicateType || a.Signer == nil ||
				a.Signer.Instance != "github" || a.Signer.Identity != sh.DefaultSAN || a.Signer.Issuer != sh.DefaultIssuer || a.AttestedAt == "" {
				t.Errorf("attestation %+v signer %+v", a, a.Signer)
			}
			if o := load.AttestationOutcome; o == nil || o.Outcome != "verified" || o.Failure != nil || o.EvaluatedAt == "" {
				t.Errorf("outcome %+v", o)
			}
			status, _, raw = f.do(t, http.MethodPost, "/v1/artifacts:batchLoad", "alice", []byte(`{"ids":["finance/pay"]}`))
			var batch []provenance
			if status != http.StatusOK || json.Unmarshal(raw, &batch) != nil || len(batch) != 1 {
				t.Fatalf("batch = %d: %s", status, raw)
			}
			if len(batch[0].Attestations) != 1 || batch[0].Attestations[0].Digest != digest || batch[0].AttestationOutcome == nil {
				t.Errorf("batch entry %s", raw)
			}
		})
	}
}

// Spec: §7.3.5 (Serving bundles) — GET /v1/attestations/{digest} serves the
// bundle in canonical base64 with the immutable private cache policy to a
// caller who sees a linked version, and answers a caller who sees none, a
// digest the registry does not store, and a malformed digest alike with the
// registry.not_found envelope.
func TestAttestServing_BundleEndpointChecksVisibility(t *testing.T) {
	t.Parallel()
	for name, open := range storesUnderTest(t) {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t, open(t))
			digest := attest.AttestationDigest(f.bundle)
			status, hdr, raw := f.do(t, http.MethodGet, "/v1/attestations/"+digest, "alice", nil)
			var body struct {
				Bundle string `json:"bundle"`
			}
			if status != http.StatusOK || json.Unmarshal(raw, &body) != nil {
				t.Fatalf("alice = %d: %s", status, raw)
			}
			got, err := base64.StdEncoding.DecodeString(body.Bundle)
			if err != nil || !bytes.Equal(got, f.bundle) || hdr.Get("Cache-Control") != "private, no-cache" || hdr.Get("ETag") != `"`+digest+`"` {
				t.Errorf("bundle mismatch (%v), cache control %q, etag %q", err, hdr.Get("Cache-Control"), hdr.Get("ETag"))
			}
			// Spec: §7.2 (Response caching), §7.3.5 — a revalidation is
			// answered 304 only after the visibility check: alice, who sees a
			// linking version, gets 304 with no body, and bob, who sees none,
			// gets the not-found envelope with the same tag.
			if status, _, raw := f.doIfNoneMatch(t, http.MethodGet, "/v1/attestations/"+digest, "alice", nil, `"`+digest+`"`); status != http.StatusNotModified || len(raw) != 0 {
				t.Errorf("alice revalidation = %d %s, want 304 with no body", status, raw)
			}
			if status, _, raw := f.doIfNoneMatch(t, http.MethodGet, "/v1/attestations/"+digest, "bob", nil, `"`+digest+`"`); status != http.StatusNotFound {
				t.Errorf("bob revalidation = %d %s, want 404", status, raw)
			}
			unknown := "sha256:" + strings.Repeat("0", 64)
			for _, tc := range []struct{ user, digest string }{
				{"bob", digest}, {"", digest}, {"alice", unknown}, {"alice", "sha256:XYZ"},
			} {
				status, hdr, raw := f.do(t, http.MethodGet, "/v1/attestations/"+tc.digest, tc.user, nil)
				var env struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(raw, &env)
				// Spec: §7.2 (Response caching) — a refusal is private too.
				if status != http.StatusNotFound || env.Code != "registry.not_found" || hdr.Get("Cache-Control") != "private, no-cache" {
					t.Errorf("%q %s = %d %s %q", tc.user, tc.digest, status, raw, hdr.Get("Cache-Control"))
				}
			}
		})
	}
}

// Spec: §4.7.11 (Served outcome) — while the layer's policy is invalid, a
// verified version is served as failed with
// ingest.attestation_policy_invalid and the constraint of the rule, and the
// stored outcome is unchanged; a repaired policy serves the stored outcome
// again.
func TestAttestServing_InvalidPolicyServesFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newServingFixture(t, store.NewMemory())
	lc, err := f.st.GetLayerConfig(ctx, "default", "team")
	if err != nil {
		t.Fatal(err)
	}
	valid := lc
	lc.TrustRequirements = []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: sh.DefaultIssuer, Identity: sh.DefaultSAN, Instance: "staging"}}}}
	if err := f.st.PutLayerConfig(ctx, lc); err != nil {
		t.Fatal(err)
	}
	outcome := func() *core.ServedOutcome {
		t.Helper()
		status, _, raw := f.do(t, http.MethodGet, "/v1/load_artifact?id=finance/pay", "alice", nil)
		var load provenance
		if status != http.StatusOK || json.Unmarshal(raw, &load) != nil {
			t.Fatalf("load = %d: %s", status, raw)
		}
		return load.AttestationOutcome
	}
	o := outcome()
	if o == nil || o.Outcome != "failed" || o.Failure == nil || o.Failure.Code != "ingest.attestation_policy_invalid" ||
		o.Failure.Constraint != "unknown_instance" || o.Failure.Scope != "layer" || o.Failure.Requirement != nil {
		t.Fatalf("outcome %+v failure %+v", o, o.Failure)
	}
	if rec, _ := f.st.GetManifest(ctx, "default", "team", "finance/pay", "1.0.0"); rec.AttestationOutcome != store.OutcomeVerified {
		t.Errorf("stored outcome %s", rec.AttestationOutcome)
	}
	if err := f.st.PutLayerConfig(ctx, valid); err != nil {
		t.Fatal(err)
	}
	if o := outcome(); o == nil || o.Outcome != "verified" {
		t.Errorf("outcome after the repair %+v", o)
	}
}

// revalidate sends a load of finance/pay with If-None-Match etag and
// returns the status, the entity tag, and the served members.
func (f *servingFixture) revalidate(t *testing.T, method, etag string) (int, string, provenance) {
	t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+"/v1/load_artifact?id=finance/pay", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(asUserHeader, "alice")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var p provenance
	if resp.StatusCode == http.StatusOK && method == http.MethodGet {
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, resp.Header.Get("ETag"), p
}

// Spec: §7.2 (Attestation members, entity tag) — the entity tag of an
// attested version covers its attestation members: an unchanged state is
// answered 304 on a GET and carries the same tag on a HEAD; the
// content-hash tag alone is answered in full; and the served failed outcome
// of an invalid policy, a link downgraded by a policy change, and a new link
// each answer a revalidation with 200 and the new members.
func TestAttestServing_RevalidationCoversTheMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newServingFixture(t, store.NewMemory())
	status, etag, first := f.revalidate(t, http.MethodGet, "")
	rec, err := f.st.GetManifest(ctx, "default", "team", "finance/pay", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || !strings.HasPrefix(etag, `"`+rec.ContentHash+"+") || first.AttestationOutcome == nil {
		t.Fatalf("first load %d %s", status, etag)
	}
	if status, _, _ := f.revalidate(t, http.MethodGet, etag); status != http.StatusNotModified {
		t.Errorf("unchanged state = %d, want 304", status)
	}
	if status, head, _ := f.revalidate(t, http.MethodHead, ""); status != http.StatusOK || head != etag {
		t.Errorf("HEAD = %d %s, want %s", status, head, etag)
	}
	if status, _, _ := f.revalidate(t, http.MethodGet, `"`+rec.ContentHash+`"`); status != http.StatusOK {
		t.Errorf("content-hash tag = %d, want 200", status)
	}

	// The served failed outcome of an invalid policy, and its repair.
	lc, err := f.st.GetLayerConfig(ctx, "default", "team")
	if err != nil {
		t.Fatal(err)
	}
	valid := lc
	invalid := lc
	invalid.TrustRequirements = []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: sh.DefaultIssuer, Identity: sh.DefaultSAN, Instance: "staging"}}}}
	if err := f.st.PutLayerConfig(ctx, invalid); err != nil {
		t.Fatal(err)
	}
	status, failedTag, p := f.revalidate(t, http.MethodGet, etag)
	if status != http.StatusOK || failedTag == etag || p.AttestationOutcome == nil || p.AttestationOutcome.Outcome != "failed" {
		t.Errorf("invalid policy = %d %s %+v", status, failedTag, p.AttestationOutcome)
	}
	if status, _, _ := f.revalidate(t, http.MethodGet, failedTag); status != http.StatusNotModified {
		t.Errorf("unchanged invalid policy = %d, want 304", status)
	}
	if err := f.st.PutLayerConfig(ctx, valid); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.revalidate(t, http.MethodGet, etag); status != http.StatusNotModified {
		t.Errorf("repaired policy = %d, want 304 on the first tag", status)
	}

	// A link downgraded by a policy change.
	changed := valid
	changed.TrustRequirements = []store.TrustRequirement{{PredicateType: asPredicateType,
		Signers: []store.TrustSigner{{Issuer: sh.DefaultIssuer, Identity: "carol@acme.com", Instance: "github"}}}}
	if err := f.st.PutLayerConfig(ctx, changed); err != nil {
		t.Fatal(err)
	}
	if err := f.cfg.Reevaluate(ctx, f.st, changed, nil, nil); err != nil {
		t.Fatal(err)
	}
	status, downTag, p := f.revalidate(t, http.MethodGet, etag)
	if status != http.StatusOK || len(p.Attestations) != 1 || p.Attestations[0].Verdict != "unverified" || p.AttestationOutcome.Outcome != "failed" {
		t.Errorf("downgrade = %d %+v %+v", status, p.Attestations, p.AttestationOutcome)
	}

	// A new link.
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	if _, err := f.st.WriteAttestations(ctx, "default", "", "", store.AttestationWrites{
		Bundles: []store.StoredAttestation{{Digest: "sha256:" + strings.Repeat("e", 64), Bundle: []byte("x"), AttestedAt: at, StoredAt: at}},
		Versions: []store.VersionAttestations{{Layer: "team", ArtifactID: "finance/pay", Version: "1.0.0", Links: []store.AttestationLink{{
			PredicateType: "https://example.com/scan/v1", Instance: "github", SignerIssuer: sh.DefaultIssuer, SignerIdentity: "scanner@acme.com",
			Digest: "sha256:" + strings.Repeat("e", 64), Verdict: store.VerdictUnverified, LinkedAt: at}}}},
	}); err != nil {
		t.Fatal(err)
	}
	if status, _, p := f.revalidate(t, http.MethodGet, downTag); status != http.StatusOK || len(p.Attestations) != 2 {
		t.Errorf("new link = %d %+v", status, p.Attestations)
	}
}

// listCountingStore counts the tenant listings of the manifests.
type listCountingStore struct {
	store.Store
	lists atomic.Int64
}

func (c *listCountingStore) ListManifests(ctx context.Context, tenant string) ([]store.ManifestRecord, error) {
	c.lists.Add(1)
	return c.Store.ListManifests(ctx, tenant)
}

// Spec: §7.3.5 (Serving bundles), §6.3.1 — a caller whose read scope admits
// only some artifact subjects of a bundle's statement is answered as for an
// unknown digest, so it learns no artifact ID or digest outside its scope; a
// scope that admits every artifact subject, and an unscoped caller, are
// served the bundle; and a stored bundle the caller cannot see does the same
// store reads as an unknown digest.
func TestAttestServing_BundleEndpointScopeAndWork(t *testing.T) {
	t.Parallel()
	counting := &listCountingStore{Store: store.NewMemory()}
	f := newServingFixture(t, counting)
	digest := attest.AttestationDigest(f.bundle)
	get := func(user, scopes, d string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, f.ts.URL+"/v1/attestations/"+d, nil)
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
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for _, tc := range []struct {
		scopes string
		want   int
	}{
		{"podium:read:finance/pay,podium:load:finance/pay", http.StatusNotFound},
		{"podium:read:finance/*,podium:load:finance/*", http.StatusOK},
		{"", http.StatusOK},
	} {
		if got := get("alice", tc.scopes, digest); got != tc.want {
			t.Errorf("scopes %q = %d, want %d", tc.scopes, got, tc.want)
		}
	}
	counting.lists.Store(0)
	if got := get("bob", "", "sha256:"+strings.Repeat("0", 64)); got != http.StatusNotFound {
		t.Fatal(got)
	}
	unknown := counting.lists.Load()
	counting.lists.Store(0)
	if got := get("bob", "", digest); got != http.StatusNotFound {
		t.Fatal(got)
	}
	if stored := counting.lists.Load(); stored != unknown {
		t.Errorf("listings: unknown digest %d, stored invisible digest %d", unknown, stored)
	}
}

// Spec: §7.2 (Attestation members), §4.7.11 (Verified links, Attestation
// outcome) — under a policy of a covering requirement, a scan requirement,
// and an optional review requirement, load_artifact serves a verified link
// per signer that accepted a bundle of the version, the optional one
// included, and an artifact the scanner did not list is served under warn
// with the outcome failed naming requirement 1.
func TestAttestServing_SeveralRequirements(t *testing.T) {
	t.Parallel()
	const scanType, reviewType = "https://acme.com/scan/v1", "https://acme.com/review/v1"
	signer := func(id string) []store.TrustSigner {
		return []store.TrustSigner{{Issuer: sh.DefaultIssuer, Identity: id, Instance: "github"}}
	}
	f := newServingFixtureWith(t, store.NewMemory(), servingPolicy{mode: "warn",
		reqs: []store.TrustRequirement{
			{PredicateType: asPredicateType, Signers: signer(sh.DefaultSAN), CoversLayer: true},
			{PredicateType: scanType, Signers: signer("scanner@acme.com")},
			{PredicateType: reviewType, Signers: signer("bob@acme.com"), Optional: true},
		},
		bundles: func(h *sh.Harness, subjects []sh.Subject) [][]byte {
			var pay []sh.Subject
			for _, s := range subjects {
				if strings.HasPrefix(s.Name, "finance/pay@") {
					pay = append(pay, s)
				}
			}
			at := sh.WithTimestamp(sh.TSAPrimary, sh.WithGenTime(h.Clock().Add(2*time.Minute)))
			return [][]byte{
				h.DSSEBundle(sh.Statement(t, scanType, pay...), at, sh.WithLeaf(sh.LeafEmail("scanner@acme.com"))),
				h.DSSEBundle(sh.Statement(t, reviewType, pay...), at, sh.WithLeaf(sh.LeafEmail("bob@acme.com"))),
			}
		}})
	load := func(id string) provenance {
		t.Helper()
		status, _, raw := f.do(t, http.MethodGet, "/v1/load_artifact?id="+id, "alice", nil)
		var p provenance
		if status != http.StatusOK || json.Unmarshal(raw, &p) != nil {
			t.Fatalf("load %s = %d: %s", id, status, raw)
		}
		return p
	}
	pay := load("finance/pay")
	var types []string
	for _, a := range pay.Attestations {
		if a.Verdict != "verified" || a.Signer == nil {
			t.Errorf("attestation %+v", a)
		}
		types = append(types, a.PredicateType)
	}
	if len(types) != 3 || !strings.Contains(strings.Join(types, " "), reviewType) || pay.AttestationOutcome == nil || pay.AttestationOutcome.Outcome != "verified" {
		t.Fatalf("pay: types %v, outcome %+v", types, pay.AttestationOutcome)
	}
	closeP := load("finance/close")
	o := closeP.AttestationOutcome
	if len(closeP.Attestations) != 1 || o == nil || o.Outcome != "failed" || o.Failure == nil || o.Failure.Requirement == nil || *o.Failure.Requirement != 1 ||
		o.Failure.Code != ingest.CodeAttestationMissing {
		t.Fatalf("close: %+v outcome %+v", closeP.Attestations, o)
	}
}
