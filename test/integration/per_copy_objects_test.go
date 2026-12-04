package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// objResource is the bundled resource every copy of lwID in the object worlds
// holds in object storage, above the inline cutoff.
const objResource = "data/big.bin"

// objBody returns the resource bytes of layerID's copy, distinct per layer,
// and their object key.
func objBody(layerID string) ([]byte, string) {
	body := bytes.Repeat([]byte(layerID+"\n"), objectstore.InlineCutoff/len(layerID)+64)
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:])
}

// objWorld selects the copies of lwID the object world stores besides
// org-defaults' copy, which carol sees.
type objWorld struct {
	// hidden stores team-finance's copy, which carol cannot see, with its
	// resource in object storage.
	hidden bool
	// personal stores alice's personal copy with its resource in object
	// storage. The admin copies override it in a load that names no layer.
	personal bool
}

// newObjEnv stores w over a SQLite store and a filesystem object store and
// serves it with the authenticated /objects/{content_hash} route.
func newObjEnv(t *testing.T, w objWorld) *lwEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	objects, err := objectstore.Open(filepath.Join(t.TempDir(), "objects"))
	if err != nil {
		t.Fatalf("objectstore.Open: %v", err)
	}
	if err := st.CreateTenant(ctx, store.Tenant{ID: lwTenant, Name: lwTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	base, _ := time.Parse(time.RFC3339, lwRev1)
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-defaults", Order: 1, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "team-finance", Order: 2, Groups: []string{lwFinance}})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "alice-personal", Order: 1, UserDefined: true, Owner: "alice", Users: []string{"alice"}})
	put := func(layerID, ver string, at time.Time) {
		body, key := objBody(layerID)
		if err := objects.Put(ctx, key, body, "application/octet-stream"); err != nil {
			t.Fatalf("objects.Put: %v", err)
		}
		m := lwRow(lwID, layerID, ver, layerID+"\n", at)
		m.Resources = []store.ResourceRef{{Path: objResource, ContentHash: "sha256:" + key, ContentType: "application/octet-stream"}}
		if err := st.PutManifest(ctx, storetest.Seal(t, m, objects, nil)); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
	}
	put("org-defaults", "1.0.0", base)
	if w.hidden {
		put("team-finance", "1.2.0", base.Add(time.Hour))
	}
	if w.personal {
		put("alice-personal", "1.3.0", base.Add(2*time.Hour))
	}
	admit := func(r *core.Registry) *core.Registry { return r.WithAdmission(nil, objects, time.Minute) }
	return serveLWWith(t, st, admit, server.WithObjectStore(objects, "https://objects.invalid", time.Hour))
}

// Spec: §13.12 (Filesystem backend), §4.6 (Same-ID copies) — the object
// route authorizes a fetch by any artifact the caller can see that owns the
// content hash, a copy that another of the caller's layers overrides
// included: alice loads her personal copy by naming its layer and fetches its
// resource, while bob, who cannot see her layer, receives the not-found
// answer.
func TestPerCopyObjects_OverriddenCopyServesItsResource(t *testing.T) {
	t.Parallel()
	e := newObjEnv(t, objWorld{hidden: true, personal: true})
	body, key := objBody("alice-personal")
	loaded := e.do(t, http.MethodGet, lwLoadPath(lwQuery("layer", "alice-personal")), "alice", nil, nil)
	if loaded.status != http.StatusOK {
		t.Fatalf("alice's qualified load: %d %s", loaded.status, loaded.body)
	}
	load := lwDecode(t, loaded)
	link := load.LargeResources[objResource]
	alice := e.do(t, http.MethodGet, "/objects/"+key, "alice", nil, nil)
	bob := e.do(t, http.MethodGet, "/objects/"+key, "bob", nil, nil)
	if load.Layer != "alice-personal" || !strings.HasSuffix(link.URL, "/objects/"+key) {
		t.Fatalf("alice's qualified load served layer %q with resource URL %q, want alice-personal and /objects/%s", load.Layer, link.URL, key)
	}
	if alice.status != http.StatusOK || !bytes.Equal(alice.body, body) || bob.status != http.StatusNotFound ||
		!bytes.Contains(bob.body, []byte(`"registry.not_found"`)) {
		t.Errorf("alice %d (%d bytes, want %d); bob %d %s; want 200 with the bytes and registry.not_found",
			alice.status, len(alice.body), len(body), bob.status, bob.body)
	}
}

// Spec: §13.12 (Filesystem backend), §4.6 (Same-ID copies) — the read half of
// the oracle tests on the object route: the content hash of a resource that
// only team-finance's copy owns, which carol cannot see, answers carol's GET,
// HEAD, and revalidation exactly as a content hash the registry does not
// store.
func TestPerCopyObjects_HiddenResourceAnswersAsMissing(t *testing.T) {
	t.Parallel()
	_, key := objBody("team-finance")
	answers := func(e *lwEnv) string {
		var b strings.Builder
		for _, r := range []lwResponse{
			e.do(t, http.MethodGet, "/objects/"+key, "carol", nil, nil),
			e.do(t, http.MethodHead, "/objects/"+key, "carol", nil, nil),
			e.do(t, http.MethodGet, "/objects/"+key, "carol", map[string]string{"If-None-Match": `"sha256:` + key + `"`}, nil),
		} {
			b.WriteString(r.comparable() + "\n---\n")
		}
		return b.String()
	}
	hidden, missing := answers(newObjEnv(t, objWorld{hidden: true})), answers(newObjEnv(t, objWorld{}))
	if hidden != missing {
		t.Errorf("a hidden layer's resource answers carol differently from a missing one:\n--- hidden\n%s\n--- missing\n%s", hidden, missing)
	}
	if !strings.HasPrefix(missing, "Not Found\n") {
		t.Errorf("a missing content hash answers carol:\n%s", missing)
	}
}
