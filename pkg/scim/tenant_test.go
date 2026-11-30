package scim_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// Spec: §4.7.1, §6.3.1 — each tenant has its own directory: a userName and a
// displayName are unique per tenant, an id of another tenant's resource is
// not found, and a group expands against its own tenant's users only. A write
// that names no tenant is refused.
func TestStore_DirectoriesArePerTenant(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ctx := t.Context()
			a, err := st.CreateUser(ctx, "acme", scim.User{UserName: "alice", Active: true})
			if err != nil {
				t.Fatalf("acme alice: %v", err)
			}
			g, err := st.CreateUser(ctx, "globex", scim.User{UserName: "alice", Active: true})
			if err != nil {
				t.Fatalf("globex alice (same userName, other tenant): %v", err)
			}
			if a.TenantID != "acme" || g.TenantID != "globex" {
				t.Fatalf("tenant ids = %q, %q", a.TenantID, g.TenantID)
			}
			if _, err := st.CreateGroup(ctx, "acme", scim.Group{DisplayName: "eng", MemberIDs: []string{a.ID, g.ID}}); err != nil {
				t.Fatalf("acme eng: %v", err)
			}
			if _, err := st.CreateGroup(ctx, "globex", scim.Group{DisplayName: "eng"}); err != nil {
				t.Fatalf("globex eng (same displayName, other tenant): %v", err)
			}
			if _, err := st.GetUser(ctx, "acme", g.ID); !errors.Is(err, scim.ErrNotFound) {
				t.Errorf("acme GetUser(globex id) err = %v, want ErrNotFound", err)
			}
			if _, err := st.ReplaceUser(ctx, "acme", g.ID, scim.User{UserName: "x"}); !errors.Is(err, scim.ErrNotFound) {
				t.Errorf("acme ReplaceUser(globex id) err = %v, want ErrNotFound", err)
			}
			if err := st.DeleteUser(ctx, "acme", g.ID); err != nil {
				t.Errorf("acme DeleteUser(globex id): %v", err)
			}
			if _, err := st.GetUser(ctx, "globex", g.ID); err != nil {
				t.Errorf("globex alice after acme's delete: %v", err)
			}
			// acme's eng lists globex's id, which acme's directory does not hold.
			if got, _ := st.MembersOf(ctx, "acme", "eng"); !slices.Equal(got, []string{"alice"}) {
				t.Errorf("acme MembersOf(eng) = %v, want [alice] once", got)
			}
			if got, _ := st.MembersOf(ctx, "globex", "eng"); len(got) != 0 {
				t.Errorf("globex MembersOf(eng) = %v, want none", got)
			}
			if got, _ := st.MembersOf(ctx, "initech", "eng"); got != nil {
				t.Errorf("initech MembersOf(eng) = %v, want nil", got)
			}
			if users, _ := st.ListUsers(ctx, "initech", scim.Filter{}); len(users) != 0 {
				t.Errorf("initech ListUsers = %v, want none", users)
			}
			if err := st.DeleteGroup(ctx, "initech", "g-x"); err != nil {
				t.Errorf("DeleteGroup in a tenant without a directory: %v", err)
			}
			if err := st.DeleteUser(ctx, "initech", "u-x"); err != nil {
				t.Errorf("DeleteUser in a tenant without a directory: %v", err)
			}
			if _, err := st.CreateUser(ctx, "", scim.User{UserName: "bob"}); err == nil {
				t.Error("CreateUser with no tenant succeeded")
			}
			if _, err := st.CreateGroup(ctx, "", scim.Group{DisplayName: "ops"}); err == nil {
				t.Error("CreateGroup with no tenant succeeded")
			}
		})
	}
}

// Spec: §6.3.1, §13.12 — the store file records each record's tenant, so a
// reload restores every tenant's directory, and a record that names no
// tenant loads into the legacy tenant or, with none, refuses the load.
func TestFileStore_PersistsTenants(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "scim.json")
	s1, err := scim.LoadFileStore(path, "")
	if err != nil {
		t.Fatalf("LoadFileStore: %v", err)
	}
	for _, tenant := range []string{"acme", "globex"} {
		u, err := s1.CreateUser(t.Context(), tenant, scim.User{UserName: tenant + "-user", Active: true})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if _, err := s1.CreateGroup(t.Context(), tenant, scim.Group{DisplayName: "eng", MemberIDs: []string{u.ID}}); err != nil {
			t.Fatalf("create group: %v", err)
		}
	}
	s2, err := scim.LoadFileStore(path, "")
	if err != nil {
		t.Fatalf("reload with every record tenanted: %v", err)
	}
	for _, tenant := range []string{"acme", "globex"} {
		if got, _ := s2.MembersOf(t.Context(), tenant, "eng"); !slices.Equal(got, []string{tenant + "-user"}) {
			t.Errorf("%s MembersOf(eng) after reload = %v", tenant, got)
		}
	}

	legacy := filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(legacy, []byte(`{"users":[{"ID":"u-1","UserName":"alice","Active":true}],"groups":[{"ID":"g-1","DisplayName":"eng","MemberIDs":["u-1"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s3, err := scim.LoadFileStore(legacy, "sole")
	if err != nil {
		t.Fatalf("legacy load into sole: %v", err)
	}
	if u, err := s3.GetUser(t.Context(), "sole", "u-1"); err != nil || u.TenantID != "sole" {
		t.Errorf("legacy user = %+v, %v; want it in sole", u, err)
	}
	for _, body := range []string{
		`{"users":[{"ID":"u-1","UserName":"alice"}]}`,
		`{"groups":[{"ID":"g-1","DisplayName":"eng"}]}`,
	} {
		if err := os.WriteFile(legacy, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := scim.LoadFileStore(legacy, "")
		if err == nil || !strings.HasPrefix(err.Error(), "scim: tenant") {
			t.Errorf("load of %s with no legacy tenant = %v, want a scim: tenant error", body, err)
		}
	}
}

// Spec: §6.3.1 — a request acts on the directory of the tenant its token is
// bound to. A missing token, a token without the Bearer scheme, an unlisted
// token, and a token whose organization resolves to no tenant are refused
// with 401, and a handler with no token refuses every request.
func TestHandler_TokenSelectsTenant(t *testing.T) {
	t.Parallel()
	st := scim.NewMemory()
	h := &scim.Handler{
		Store:  st,
		Tokens: map[string]string{"tok-a": "acme", "tok-g": "globex", "tok-x": "initech"},
		ResolveTenant: func(_ context.Context, org string) (string, bool) {
			switch org {
			case "acme", "globex":
				return "tenant-" + org, true
			}
			return "", false
		},
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	send := func(auth string) int {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/scim/v2/Users",
			strings.NewReader(`{"userName":"alice","active":true}`))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := send("Bearer tok-a"); code != http.StatusCreated {
		t.Fatalf("acme create = %d", code)
	}
	if code := send("Bearer tok-g"); code != http.StatusCreated {
		t.Fatalf("globex create of the same userName = %d, want 201", code)
	}
	for _, auth := range []string{"", "tok-a", "Bearer ", "Bearer tok-z", "Bearer tok-x", "Basic tok-a"} {
		if code := send(auth); code != http.StatusUnauthorized {
			t.Errorf("Authorization %q = %d, want 401", auth, code)
		}
	}
	for _, tenant := range []string{"tenant-acme", "tenant-globex"} {
		if users, _ := st.ListUsers(t.Context(), tenant, scim.Filter{}); len(users) != 1 {
			t.Errorf("%s holds %d users, want 1", tenant, len(users))
		}
	}
	empty := httptest.NewServer(&scim.Handler{Store: st})
	t.Cleanup(empty.Close)
	resp, err := http.Get(empty.URL + "/scim/v2/Users")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("handler with no tokens = %d, want 401", resp.StatusCode)
	}
}
