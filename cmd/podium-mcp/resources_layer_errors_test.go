package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// layerErrorRegistry serves a registry over a memory store to alice. The
// organization layer org-defaults and bob's personal layer bob-personal
// each hold a copy of team/x; alice-notes, which alice sees, holds only
// alice/notes. It records the layer parameter of each load it answers.
type layerErrorRegistry struct {
	url    string
	mu     sync.Mutex
	layers []string
}

func (r *layerErrorRegistry) loadLayers() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.layers...)
}

func newLayerErrorRegistry(t *testing.T) *layerErrorRegistry {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []store.LayerConfig{
		{TenantID: "default", ID: "org-defaults", Order: 1, Organization: true},
		{TenantID: "default", ID: "bob-personal", Order: 1, UserDefined: true, Owner: "bob", Users: []string{"bob"}},
		{TenantID: "default", ID: "alice-notes", Order: 2, UserDefined: true, Owner: "alice", Users: []string{"alice"}},
	} {
		if err := st.PutLayerConfig(ctx, c); err != nil {
			t.Fatalf("PutLayerConfig %s: %v", c.ID, err)
		}
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct{ id, layer string }{{"team/x", "org-defaults"}, {"team/x", "bob-personal"}, {"alice/notes", "alice-notes"}} {
		rec := store.ManifestRecord{
			TenantID: "default", ArtifactID: row.id, Version: "1.0.0", Type: "agent", Layer: row.layer,
			Description: "An agent.", IngestedAt: at,
			Frontmatter: []byte("---\ntype: agent\ndescription: An agent.\n---\n"), Body: []byte("body\n"),
		}
		if err := st.PutManifest(ctx, storetest.Seal(t, rec, nil, nil)); err != nil {
			t.Fatalf("PutManifest %s in %s: %v", row.id, row.layer, err)
		}
	}
	srv := server.New(core.New(st, "default", nil), server.WithIdentityResolver(func(*http.Request) layer.Identity {
		return layer.Identity{Sub: "alice", IsAuthenticated: true}
	}))
	r := &layerErrorRegistry{}
	inner := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/load_artifact" {
			r.mu.Lock()
			r.layers = append(r.layers, req.URL.Query().Get("layer"))
			r.mu.Unlock()
		}
		inner.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)
	r.url = ts.URL
	return r
}

// Spec: §5.0, §6.1.1 (Resource requests), §4.6 (Layer-qualified reads) — a
// resources/read of podium://artifact/<id>@layer:<layer-ref> whose layer the
// caller cannot see, whose layer does not exist, or whose visible layer holds
// no copy of the ID reaches the registry with the layer parameter and is
// answered with the registry's not-found answer as a JSON-RPC error: code
// -32002 and the registry.not_found envelope as data. The three answers are
// identical, so the error does not tell a hidden layer that holds the ID
// from a layer that does not exist. A read of the layer that serves the
// caller the ID returns its copy.
func TestResourceErrors_LayerQualifiedURINotFound(t *testing.T) {
	t.Parallel()
	reg := newLayerErrorRegistry(t)
	s := newTestServer(t, &config{registry: reg.url, harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
	var first []byte
	refs := []string{"bob-personal", "no-such-layer", "alice-notes"}
	for _, ref := range refs {
		resp := resourceCall(t, s, "resources/read", `{"uri":"podium://artifact/team/x@layer:`+ref+`"}`)
		wantResourceError(t, ref, resp, rpcResourceNotFound, "", "registry.not_found")
		b, err := json.Marshal(resp.Error)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = b
		} else if string(b) != string(first) {
			t.Errorf("%s: error = %s, want the answer of bob-personal %s", ref, b, first)
		}
	}
	// The contrast: the layer that serves alice the ID answers with its copy.
	if resp := resourceCall(t, s, "resources/read", `{"uri":"podium://artifact/team/x@layer:org-defaults"}`); resp.Error != nil {
		t.Fatalf("org-defaults: error = %+v, want the copy", resp.Error)
	}
	refs = append(refs, "org-defaults")
	got := reg.loadLayers()
	if len(got) != len(refs) {
		t.Fatalf("loads = %v, want one per URI", got)
	}
	for i, ref := range refs {
		if got[i] != ref {
			t.Errorf("load %d layer parameter = %q, want %q", i, got[i], ref)
		}
	}
}

// Spec: §5.0, §6.1.1 (Resource requests), §4.2 (Layer-qualified references)
// — a layer-qualified resource URI that is not one canonical layer
// qualifier, such as a non-canonical percent-encoding, an empty layer, or a
// version pin after the layer, is invalid params: code -32602 and the
// registry.invalid_argument envelope as data, with no registry request.
func TestResourceErrors_MalformedLayerQualifiedURI(t *testing.T) {
	t.Parallel()
	reg := newLayerErrorRegistry(t)
	s := newTestServer(t, &config{registry: reg.url, harness: "none", cacheMode: "always-revalidate", verifyPolicy: "never"})
	for _, uri := range []string{
		"podium://artifact/team/x@layer:org%2ddefaults",
		"podium://artifact/team/x@layer:",
		"podium://artifact/team/x@layer:org-defaults@1.0.0",
		"podium://artifact/@layer:org-defaults",
	} {
		resp := resourceCall(t, s, "resources/read", `{"uri":"`+uri+`"}`)
		wantResourceError(t, uri, resp, rpcInvalidParams,
			"uri must be podium://artifact/<id> or podium://artifact/<id>@layer:<layer-ref>", "registry.invalid_argument")
	}
	if got := reg.loadLayers(); len(got) != 0 {
		t.Errorf("loads = %v, want none", got)
	}
}
