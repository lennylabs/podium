package integration

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// probeResponse is what a caller observes of one bundle request.
type probeResponse struct {
	status       int
	etag, cache  string
	body         string
	contentType  string
	contentLen   int
	revalidation string
}

// serveProbe stores the public version pub/x linked to bundle, and, when
// hidden is set, the version hid/y of a layer bob cannot see, stored with
// hiddenDigest as its package digest. It serves the store over HTTP and
// returns what bob observes when he requests bundle.
func serveProbe(t *testing.T, bundle []byte, hidden bool, hiddenDigest string) probeResponse {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	rows := []store.ManifestRecord{{TenantID: "default", ArtifactID: "pub/x", Version: "1.0.0", Type: "agent",
		Layer: "pub", PackageDigest: "sha256:" + strings.Repeat("1", 64)}}
	if hidden {
		rows = append(rows, store.ManifestRecord{TenantID: "default", ArtifactID: "hid/y", Version: "1.0.0",
			Type: "agent", Layer: "hid", PackageDigest: hiddenDigest})
	}
	for _, m := range rows {
		if err := st.PutManifest(ctx, storetest.Seal(t, m, nil, nil)); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	d := attest.AttestationDigest(bundle)
	if _, err := st.WriteAttestations(ctx, "default", "", "", store.AttestationWrites{
		Bundles: []store.StoredAttestation{{Digest: d, Bundle: bundle, StoredAt: at}},
		Versions: []store.VersionAttestations{{Layer: "pub", ArtifactID: "pub/x", Version: "1.0.0", Links: []store.AttestationLink{{
			PredicateType: asPredicateType, Instance: "github", SignerIssuer: "iss", SignerIdentity: "id",
			Digest: d, Verdict: store.VerdictUnverified, LinkedAt: at,
		}}}},
	}); err != nil {
		t.Fatal(err)
	}
	reg := core.New(st, "default", []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "hid", Precedence: 2, Visibility: layer.Visibility{Groups: []string{"m-and-a"}}},
	})
	srv := server.New(reg, server.WithIdentityResolver(func(*http.Request) layer.Identity {
		return layer.Identity{Sub: "bob", IsAuthenticated: true}
	}))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	get := func(etag string) *http.Response {
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/v1/attestations/"+d, nil)
		if err != nil {
			t.Fatal(err)
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	resp := get("")
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	again := get(`"` + d + `"`)
	_ = again.Body.Close()
	return probeResponse{
		status: resp.StatusCode, etag: resp.Header.Get("ETag"), cache: resp.Header.Get("Cache-Control"),
		body: string(raw), contentType: resp.Header.Get("Content-Type"), contentLen: len(raw),
		revalidation: again.Status,
	}
}

// Spec: §7.3.5 (Serving bundles), §4.6 — a bundle subject whose sha256 digest
// is empty or absent names no served version, because the match takes the
// package digest as well as the ID. A bundle that lists such a subject under
// the ID of a version in a layer the caller cannot see is answered exactly as
// when no version of that ID exists, including when the hidden version's
// stored row holds no package digest, as a row stored before the §13.4 fill
// does. Otherwise a party that places the bundle in a layer it controls could
// learn whether the hidden ID exists without holding its content.
func TestAttestServing_EmptySubjectDigestRevealsNoHiddenVersion(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	visible := `{"name":"pub/x@1.0.0","digest":{"sha256":"` + strings.Repeat("1", 64) + `"}}`
	statement := func(probe string) []byte {
		return []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[` + visible + `,` + probe +
			`],"predicateType":"` + asPredicateType + `","predicate":{}}`)
	}
	for name, probe := range map[string][]byte{
		"empty sha256 member":  h.DSSEBundle(statement(`{"name":"hid/y@1.0.0","digest":{"sha256":""}}`)),
		"no sha256 member":     h.DSSEBundle(statement(`{"name":"hid/y@1.0.0","digest":{"sha512":"` + strings.Repeat("ab", 64) + `"}}`)),
		"uppercase hex digest": h.DSSEBundle(statement(`{"name":"hid/y@1.0.0","digest":{"sha256":"` + strings.Repeat("AB", 32) + `"}}`)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			missing := serveProbe(t, probe, false, "")
			if missing.status != http.StatusOK {
				t.Fatalf("no hid/y version: status %d %s, want 200", missing.status, missing.body)
			}
			for _, digest := range []string{"", "sha256:", "sha256:" + strings.Repeat("ab", 32)} {
				if got := serveProbe(t, probe, true, digest); got != missing {
					t.Errorf("hidden hid/y with package digest %q answers %d (etag %q, %d bytes, revalidation %s); a missing hid/y answers %d (etag %q, %d bytes, revalidation %s)",
						digest, got.status, got.etag, got.contentLen, got.revalidation,
						missing.status, missing.etag, missing.contentLen, missing.revalidation)
				}
			}
		})
	}
}

// Spec: §7.3.5 (Serving bundles), §4.7.11 (subject rules), §4.6 — a bundle
// subject whose name breaks the subject name character rule names no served
// version, as no verifier's match accepts such a name. A bundle that lists
// one under the ID and package digest of a version in a layer the caller
// cannot see, with a no-break space or a tab after the version, is answered
// exactly as when no version of that ID exists.
func TestAttestServing_InvalidSubjectNameRevealsNoHiddenVersion(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	digest := strings.Repeat("ab", 32)
	visible := `{"name":"pub/x@1.0.0","digest":{"sha256":"` + strings.Repeat("1", 64) + `"}}`
	for name, subject := range map[string]string{
		"no-break space after the version": `hid/y@1.0.0 `,
		"tab after the version":            `hid/y@1.0.0\t`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			probe := h.DSSEBundle([]byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[` + visible +
				`,{"name":"` + subject + `","digest":{"sha256":"` + digest + `"}}],"predicateType":"` + asPredicateType + `","predicate":{}}`))
			missing := serveProbe(t, probe, false, "")
			if missing.status != http.StatusOK {
				t.Fatalf("no hid/y version: status %d %s, want 200", missing.status, missing.body)
			}
			if got := serveProbe(t, probe, true, "sha256:"+digest); got != missing {
				t.Errorf("hidden hid/y answers %d (%d bytes); a missing hid/y answers %d (%d bytes)",
					got.status, got.contentLen, missing.status, missing.contentLen)
			}
		})
	}
}
