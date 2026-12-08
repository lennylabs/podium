package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
	"github.com/lennylabs/podium/pkg/version"
)

// ddFixture is a registry over a memory store and a filesystem object store
// that signs delivery hashes with a registry-managed key. It holds a plain
// skill whose SKILL.md exceeds the inline cutoff and that bundles an inline
// resource, a zero-length resource, an object-held resource at or below the
// cutoff, and an object-held resource above it, and a small agent with one
// inline resource.
type ddFixture struct {
	ts     *httptest.Server
	pub    ed25519.PublicKey
	stored map[string]store.ManifestRecord
	bodies map[string]map[string][]byte
}

// ddBig and ddMid are the bodies of the object-held resources.
var (
	ddBig = bytes.Repeat([]byte("large resource line\n"), objectstore.InlineCutoff/20+64)
	ddMid = []byte("object-held, inline-sized\n")
)

func newDDFixture(t *testing.T) *ddFixture {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	objects, err := objectstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("objectstore.Open: %v", err)
	}
	put := func(body []byte) string {
		sum := sha256.Sum256(body)
		key := hex.EncodeToString(sum[:])
		if err := objects.Put(ctx, key, body, "application/octet-stream"); err != nil {
			t.Fatalf("objects.Put: %v", err)
		}
		return "sha256:" + key
	}
	skill := "---\nname: digest-skill\ndescription: A plain skill with links.\n---\n\n" +
		strings.Repeat("skill prose line\n", objectstore.InlineCutoff/17+64)
	records := []store.ManifestRecord{
		{ArtifactID: "team/digest-skill", Type: "skill", SkillRaw: []byte(skill),
			Resources: []store.ResourceRef{
				{Path: "a.md", Inline: []byte("inline\n")},
				{Path: "empty.txt", Inline: []byte{}},
				{Path: "mid.bin", ContentHash: put(ddMid)},
				{Path: "big.bin", ContentHash: put(ddBig)},
			}},
		{ArtifactID: "team/digest-agent", Type: "agent",
			Frontmatter: []byte("---\ntype: agent\nversion: 1.0.0\ndescription: Agent.\nsensitivity: low\n---\n\nagent body\n"),
			Resources:   []store.ResourceRef{{Path: "ref.md", Inline: []byte("reference\n")}}},
	}
	f := &ddFixture{stored: map[string]store.ManifestRecord{}, bodies: map[string]map[string][]byte{}}
	for _, r := range records {
		r.TenantID, r.Version, r.Layer = "default", "1.0.0", "team"
		sealed := storetest.Seal(t, r, objects, nil)
		if err := st.PutManifest(ctx, sealed); err != nil {
			t.Fatalf("PutManifest %s: %v", r.ArtifactID, err)
		}
		f.stored[r.ArtifactID] = sealed
		bodies := map[string][]byte{}
		for _, ref := range sealed.Resources {
			switch {
			case ref.Inline != nil:
				bodies[ref.Path] = ref.Inline
			case ref.Path == "mid.bin":
				bodies[ref.Path] = ddMid
			default:
				bodies[ref.Path] = ddBig
			}
		}
		f.bodies[r.ArtifactID] = bodies
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.pub = pub
	reg := core.New(st, "default", []layer.Layer{{ID: "team", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithAdmission(nil, objects, objectstore.DefaultReadTimeout)
	srv := server.New(reg,
		server.WithObjectStore(objects, "placeholder", time.Hour),
		server.WithDeliverySigner(sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(priv), PublicKey: sign.PublicKey(pub)}))
	f.ts = httptest.NewServer(srv.Handler())
	t.Cleanup(f.ts.Close)
	objects.BaseURL = f.ts.URL
	return f
}

// get issues a request and returns the raw body of a 200 answer.
func (f *ddFixture) get(t *testing.T, method, target string, body []byte, header ...string) []byte {
	t.Helper()
	if !strings.HasPrefix(target, "http") {
		target = f.ts.URL + target
	}
	req, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, target, resp.StatusCode, raw)
	}
	return raw
}

// verifyLoad runs the §4.7.10 consumer procedure on a load_artifact body:
// each link is fetched and checked by step 6, the manifest document is placed,
// and the recomputed delivery hash must equal the served one.
func (f *ddFixture) verifyLoad(t *testing.T, raw []byte) (version.Served, map[string][]byte) {
	t.Helper()
	s, err := version.ParseLoadResponse(raw)
	if err != nil {
		t.Fatalf("ParseLoadResponse: %v", err)
	}
	fetched := map[string][]byte{}
	if s.ManifestLink != nil {
		doc := f.get(t, http.MethodGet, s.ManifestLink.URL, nil)
		if err := version.CheckLinked(doc, s.ManifestLink.ContentHash, s.ManifestLink.ContentDigest); err != nil {
			t.Fatalf("manifest document: %v", err)
		}
		body, _ := manifest.ManifestBodyOf(doc)
		s.PlaceManifestDocument(doc, body)
	}
	for path, l := range s.Links {
		body := f.get(t, http.MethodGet, l.URL, nil)
		if err := version.CheckLinked(body, l.ContentHash, l.ContentDigest); err != nil {
			t.Fatalf("link %s: %v", path, err)
		}
		fetched[path] = body
	}
	if got := version.DeliveryHash(s.Record); got != s.Hash {
		t.Fatalf("recomputed delivery hash %s, served %s", got, s.Hash)
	}
	return s, fetched
}

// Spec: §4.7.10, §7.2, §7.6.2, §4.7.9 — for a plain skill whose manifest
// document and one resource travel through presigned links, beside an inline
// resource, a zero-length resource, and an object-held resource served
// inline, and for an agent with an inline resource, the version 3
// single-load response, the version 3 batch entry, and the consumer's
// recomputation agree on the sha384: delivery hash, the content digest, and
// each resource content digest. The content digest is the SHA-384 digest of
// the §4.7.6 serialization of the stored bytes, each resource content digest
// is the SHA-384 digest of its body, and the registry-managed signature over
// the 48-byte delivery hash verifies.
func TestDeliveryDigest_Version3SingleLoadBatchAndConsumerAgree(t *testing.T) {
	t.Parallel()
	f := newDDFixture(t)
	verifier := sign.RegistryManagedKey{PublicKey: sign.PublicKey(f.pub)}
	for id, rec := range f.stored {
		bodies := f.bodies[id]
		_, wantDigest := version.CanonicalDigests(rec.Frontmatter, rec.SkillRaw, bodies)

		served, fetched := f.verifyLoad(t, f.get(t, http.MethodGet, "/v1/load_artifact?id="+id, nil, "X-Podium-Delivery-Record", "3"))
		if !strings.HasPrefix(served.Hash, "sha384:") || len(served.Hash) != len("sha384:")+96 {
			t.Errorf("%s: version 3 delivery_hash = %q, want sha384: and 96 digits", id, served.Hash)
		}
		if served.Record.ContentDigest != wantDigest {
			t.Errorf("%s: content_digest = %q, want the SHA-384 digest of the stored serialization %q", id, served.Record.ContentDigest, wantDigest)
		}
		for path, body := range bodies {
			if got, want := served.Record.ResourceDigests[path], version.ResourceContentDigest(body); got != want {
				t.Errorf("%s: resource %s content digest = %q, want %q", id, path, got, want)
			}
		}
		if id == "team/digest-skill" {
			if served.ManifestLink == nil || served.ManifestLink.ContentDigest == "" || served.Links["big.bin"].ContentDigest == "" {
				t.Fatalf("%s: the manifest document and big.bin must travel through links that carry content_digest", id)
			}
			if string(fetched["big.bin"]) != string(ddBig) || len(served.Inline["empty.txt"]) != 0 || string(served.Inline["mid.bin"]) != string(ddMid) {
				t.Errorf("%s: served resource bodies differ from the stored bytes", id)
			}
		}
		if err := verifier.Verify(context.Background(), served.Hash, served.Signature); err != nil {
			t.Errorf("%s: delivery signature over the sha384: hash: %v", id, err)
		}

		batch := f.get(t, http.MethodPost, "/v1/artifacts:batchLoad", []byte(`{"ids":["`+id+`"],"delivery_record":3}`))
		entries, err := version.ParseBatchResponse(batch)
		if err != nil || len(entries) != 1 || entries[0].Err != nil {
			t.Fatalf("%s: batch = %v, %v", id, entries, err)
		}
		entry := entries[0].Served
		if entry.Hash != served.Hash || entry.Record.ContentDigest != wantDigest {
			t.Errorf("%s: batch hash %s and digest %s, single load %s and %s", id, entry.Hash, entry.Record.ContentDigest, served.Hash, wantDigest)
		}
		for path, want := range served.Record.ResourceDigests {
			if got := entry.Record.ResourceDigests[path]; got != want {
				t.Errorf("%s: batch reference %s content digest = %q, single load %q", id, path, got, want)
			}
		}
		if got := version.DeliveryHash(entry.Record); got != entry.Hash {
			t.Errorf("%s: batch recomputed hash %s, served %s", id, got, entry.Hash)
		}
	}
}

// Spec: §7.2 (Record fields), §7.6.2 (Delivery record), §4.7.10 — a response
// that carries a version 2 record serves no content_digest member at the top
// level, in a link object, or in a batch reference, and its delivery_hash
// stays a sha256: value.
func TestDeliveryDigest_Version2ServesNoContentDigest(t *testing.T) {
	t.Parallel()
	f := newDDFixture(t)
	for id := range f.stored {
		raw := f.get(t, http.MethodGet, "/v1/load_artifact?id="+id, nil)
		batch := f.get(t, http.MethodPost, "/v1/artifacts:batchLoad", []byte(`{"ids":["`+id+`"]}`))
		for name, body := range map[string][]byte{"load": raw, "batch": batch} {
			if bytes.Contains(body, []byte(`"content_digest"`)) {
				t.Errorf("%s %s: a version 2 response carries content_digest: %s", id, name, body)
			}
		}
		var resp server.LoadArtifactResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(resp.DeliveryHash, "sha256:") || len(resp.DeliveryHash) != len("sha256:")+64 {
			t.Errorf("%s: version 2 delivery_hash = %q, want sha256: and 64 digits", id, resp.DeliveryHash)
		}
		f.verifyLoad(t, raw)
	}
}

// Spec: §4.7.11 (Attestation check, step 5) — the resource content digests a
// version 3 record frames take no part in the package digest, so a consumer
// computes the same candidates from the version 3 record and from the version
// 2 record of the same served version.
func TestDeliveryDigest_PackageDigestIgnoresTheResourceDigests(t *testing.T) {
	t.Parallel()
	f := newDDFixture(t)
	for id := range f.stored {
		v3, _ := f.verifyLoad(t, f.get(t, http.MethodGet, "/v1/load_artifact?id="+id, nil, "X-Podium-Delivery-Record", "3"))
		v2, _ := f.verifyLoad(t, f.get(t, http.MethodGet, "/v1/load_artifact?id="+id, nil))
		a, err := attest.PackageDigestCandidates(v3.Record, attest.Lifecycle{})
		if err != nil {
			t.Fatalf("%s: version 3 candidates: %v", id, err)
		}
		b, err := attest.PackageDigestCandidates(v2.Record, attest.Lifecycle{})
		if err != nil {
			t.Fatalf("%s: version 2 candidates: %v", id, err)
		}
		if strings.Join(a, ",") != strings.Join(b, ",") || len(a) == 0 {
			t.Errorf("%s: version 3 candidates %v, version 2 candidates %v", id, a, b)
		}
	}
}
