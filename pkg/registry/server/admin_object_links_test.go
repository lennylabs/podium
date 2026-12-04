package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// adminLinkUser is the request header the fixture resolves the caller from.
const adminLinkUser = "X-Test-User"

// adminLinkCallers are the fixture's callers: erin is a tenant admin outside
// secret-group, frank is an admin inside it, and carol is a verified caller
// with neither.
var adminLinkCallers = map[string]layer.Identity{
	"erin":  {Sub: "erin", IsAuthenticated: true},
	"frank": {Sub: "frank", Groups: []string{"secret-group"}, IsAuthenticated: true},
	"carol": {Sub: "carol", IsAuthenticated: true},
}

// adminLinkEnv is a registry over a filesystem object store whose layer
// secret-ops, visible to secret-group alone, holds finance/big-skill with one
// resource above the inline cutoff.
type adminLinkEnv struct {
	url    string
	mu     sync.Mutex
	events []core.AuditEvent
}

func (e *adminLinkEnv) overrides() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, ev := range e.events {
		if ev.Type == "admin.visibility_override" {
			n++
		}
	}
	return n
}

func newAdminLinkEnv(t *testing.T) *adminLinkEnv {
	t.Helper()
	ctx := context.Background()
	big := []byte(strings.Repeat("b", objectstore.InlineCutoff+1024))
	sum := sha256.Sum256(big)
	key := hex.EncodeToString(sum[:])
	objStore, err := objectstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := objStore.Put(ctx, key, big, "text/plain"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for _, sub := range []string{"erin", "frank"} {
		if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: sub, OrgID: "default"}); err != nil {
			t.Fatalf("GrantAdmin: %v", err)
		}
	}
	for _, c := range []store.LayerConfig{
		{TenantID: "default", ID: "org-defaults", Order: 1, Organization: true},
		{TenantID: "default", ID: "secret-ops", Order: 2, Groups: []string{"secret-group"}},
	} {
		if err := st.PutLayerConfig(ctx, c); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
	}
	if err := st.PutManifest(ctx, storetest.Seal(t, store.ManifestRecord{
		TenantID: "default", ArtifactID: "finance/big-skill", Version: "1.0.0", Type: "agent", Layer: "secret-ops",
		Frontmatter: []byte("---\ntype: agent\ndescription: big\n---\n"),
		Resources: []store.ResourceRef{
			{Path: "references/big.txt", ContentHash: "sha256:" + key, Size: int64(len(big)), ContentType: "text/plain"},
		},
	}, objStore, nil)); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	e := &adminLinkEnv{}
	reg := core.New(st, "default", nil).
		WithAdmission(nil, objStore, objectstore.DefaultReadTimeout).
		WithAudit(func(_ context.Context, ev core.AuditEvent) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.events = append(e.events, ev)
		})
	srv := server.New(reg, server.WithObjectStore(objStore, "placeholder", time.Hour),
		server.WithIdentityResolver(func(r *http.Request) layer.Identity {
			return adminLinkCallers[r.Header.Get(adminLinkUser)]
		}))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	objStore.BaseURL = ts.URL
	e.url = ts.URL
	return e
}

func (e *adminLinkEnv) get(t *testing.T, rawURL, user string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set(adminLinkUser, user)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// bigLink loads finance/big-skill as user with query and returns the link of
// its large resource.
func (e *adminLinkEnv) bigLink(t *testing.T, user, query string) string {
	t.Helper()
	status, body := e.get(t, e.url+"/v1/load_artifact?id=finance/big-skill"+query, user)
	if status != http.StatusOK {
		t.Fatalf("%s load%s = %d %s", user, query, status, body)
	}
	var resp server.LoadArtifactResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	link := resp.LargeResources["references/big.txt"].URL
	if link == "" {
		t.Fatalf("%s load%s carries no large-resource link: %s", user, query, body)
	}
	return link
}

// Spec: §13.12 (Filesystem backend), §4.7.2 — a large-resource link that an
// as_admin load hands out, unqualified or layer-qualified, carries
// as_admin=1, and the object route serves it to the admin who loaded it
// although the layer is outside that admin's own view, recording the
// override. A link from a load without the override carries no parameter.
func TestObjectsRoute_AdminOverrideLinkServesTheAdmin(t *testing.T) {
	t.Parallel()
	e := newAdminLinkEnv(t)
	for _, query := range []string{"&as_admin=1", "&as_admin=true&layer=secret-ops"} {
		link := e.bigLink(t, "erin", query)
		if !strings.HasSuffix(link, "?as_admin=1") {
			t.Errorf("as_admin load%s link = %s, want the as_admin=1 parameter", query, link)
		}
		before := e.overrides()
		if status, body := e.get(t, link, "erin"); status != http.StatusOK || len(body) != objectstore.InlineCutoff+1024 {
			t.Errorf("admin fetch of %s = %d (%d bytes), want 200 with the resource", link, status, len(body))
		}
		if e.overrides() != before+1 {
			t.Errorf("admin fetch of %s recorded %d override events, want 1", link, e.overrides()-before)
		}
	}
	plain := e.bigLink(t, "frank", "")
	if strings.Contains(plain, "as_admin") {
		t.Errorf("load without the override link = %s, want no as_admin parameter", plain)
	}
}

// Spec: §13.12 (Filesystem backend), §4.7.2 — the override on an object link
// widens nothing for a caller without the admin role, who is refused with
// auth.forbidden as the read refuses it, and a link without the override is
// checked against the caller's own view whatever role the caller holds.
func TestObjectsRoute_AdminOverrideLinkWidensNothingElse(t *testing.T) {
	t.Parallel()
	e := newAdminLinkEnv(t)
	link := e.bigLink(t, "erin", "&as_admin=1")
	if status, body := e.get(t, link, "carol"); status != http.StatusForbidden || !strings.Contains(string(body), `"auth.forbidden"`) {
		t.Errorf("non-admin fetch of the admin link = %d %s, want 403 auth.forbidden", status, body)
	}
	bare := strings.TrimSuffix(link, "?as_admin=1")
	if status, body := e.get(t, bare, "carol"); status != http.StatusNotFound || !strings.Contains(string(body), `"registry.not_found"`) {
		t.Errorf("non-admin fetch of the bare link = %d %s, want 404 registry.not_found", status, body)
	}
	if status, _ := e.get(t, bare, "erin"); status != http.StatusNotFound {
		t.Errorf("admin fetch of the bare link outside the admin's view = %d, want 404", status)
	}
	if status, _ := e.get(t, bare, "frank"); status != http.StatusOK {
		t.Errorf("fetch of the bare link inside the caller's view = %d, want 200", status)
	}
	if n := e.overrides(); n != 1 {
		t.Errorf("override events = %d, want the one load", n)
	}
}
