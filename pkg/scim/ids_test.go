package scim_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// idStores returns the directory over the metadata-store backends the tests
// run without a database server: the in-memory store and SQLite. The
// Postgres backend runs the same rules through the store conformance suite.
func idStores() map[string]func(t *testing.T) scim.Store {
	return map[string]func(t *testing.T) scim.Store{
		"memory": func(*testing.T) scim.Store { return scim.NewMemory() },
		"sqlite": func(t *testing.T) scim.Store {
			db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			return scim.NewDirectory(db)
		},
	}
}

func idServer(t *testing.T, st scim.Store) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(&scim.Handler{Store: st, Tokens: map[string]string{"tok": testTenant}})
	t.Cleanup(ts.Close)
	return ts
}

// Spec: §6.3.1 — the receiver assigns every id, and an id the POST body
// carries is ignored. Before the fix the store kept a client-supplied id and
// replaced the user already stored under it, so a group that named the
// earlier user by id resolved to the new user: one POST moved the victim's
// group grants to the intruder.
func TestHandler_CreateIgnoresClientSuppliedID(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ts := idServer(t, st)
			code, victim := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
				map[string]any{"userName": "alice@acme.com", "active": true})
			if code != http.StatusCreated {
				t.Fatalf("create alice: %d", code)
			}
			victimID := victim["id"].(string)
			code, group := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups", map[string]any{
				"displayName": "finance", "members": []map[string]string{{"value": victimID}},
			})
			if code != http.StatusCreated {
				t.Fatalf("create group: %d", code)
			}
			code, intruder := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
				map[string]any{"id": victimID, "userName": "mallory@acme.com", "active": true})
			if code != http.StatusCreated {
				t.Fatalf("create mallory: %d", code)
			}
			if intruder["id"] == victimID {
				t.Fatalf("created user kept the client-supplied id %q", victimID)
			}
			code, _ = scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups",
				map[string]any{"id": group["id"], "displayName": "payroll"})
			if code != http.StatusCreated {
				t.Fatalf("create payroll: %d", code)
			}
			members, err := st.MembersOf(t.Context(), testTenant, "finance")
			if err != nil {
				t.Fatalf("MembersOf: %v", err)
			}
			if !slices.Equal(members, []string{"alice@acme.com"}) {
				t.Fatalf("MembersOf(finance) = %v, want [alice@acme.com]", members)
			}
			got, err := st.GetUser(t.Context(), testTenant, victimID)
			if err != nil || got.UserName != "alice@acme.com" {
				t.Fatalf("GetUser(%s) = %+v, %v; want alice", victimID, got, err)
			}
		})
	}
}

// Spec: §6.3.1 — the receiver assigns ids from a random source. Before the
// fix the id was a nanosecond-formatted clock reading, so two creations in one
// clock tick shared an id and the second replaced the first; on a clock with
// microsecond resolution, back-to-back pushes lost users on every run.
func TestStore_GeneratedIDsAreRandomAndDistinct(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			const workers, perWorker = 4, 100
			errs := make(chan error, workers*perWorker)
			var wg sync.WaitGroup
			for w := range workers {
				wg.Go(func() {
					for i := range perWorker {
						u, err := st.CreateUser(context.Background(), testTenant,
							scim.User{UserName: fmt.Sprintf("user%d-%d@acme.com", w, i), Active: true})
						if err == nil {
							_, err = uuid.Parse(strings.TrimPrefix(u.ID, "u-"))
						}
						if err != nil {
							errs <- fmt.Errorf("user%d-%d (id %q): %w", w, i, u.ID, err)
						}
					}
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}
			users, err := st.ListUsers(context.Background(), testTenant, scim.Filter{})
			if err != nil {
				t.Fatalf("ListUsers: %v", err)
			}
			if len(users) != workers*perWorker {
				t.Fatalf("directory holds %d users after %d creations", len(users), workers*perWorker)
			}
		})
	}
}

// Spec: §6.3.1 — a creation whose id already names a stored resource is
// refused with ErrConflict and leaves the stored resource unchanged. Before
// the fix the store overwrote it.
func TestStore_CreateRefusesTakenID(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ctx := t.Context()
			if _, err := st.CreateUser(ctx, testTenant, scim.User{ID: "u-1", UserName: "alice"}); err != nil {
				t.Fatalf("create alice: %v", err)
			}
			if _, err := st.CreateUser(ctx, testTenant, scim.User{ID: "u-1", UserName: "bob"}); !errors.Is(err, scim.ErrConflict) {
				t.Fatalf("create over u-1: err = %v, want ErrConflict", err)
			}
			if u, _ := st.GetUser(ctx, testTenant, "u-1"); u.UserName != "alice" {
				t.Fatalf("u-1 = %q after refused create, want alice", u.UserName)
			}
			if _, err := st.CreateGroup(ctx, testTenant, scim.Group{ID: "g-1", DisplayName: "eng", MemberIDs: []string{"u-1"}}); err != nil {
				t.Fatalf("create eng: %v", err)
			}
			if _, err := st.CreateGroup(ctx, testTenant, scim.Group{ID: "g-1", DisplayName: "ops"}); !errors.Is(err, scim.ErrConflict) {
				t.Fatalf("create over g-1: err = %v, want ErrConflict", err)
			}
			if g, _ := st.GetGroup(ctx, testTenant, "g-1"); g.DisplayName != "eng" || len(g.MemberIDs) != 1 {
				t.Fatalf("g-1 = %+v after refused create, want eng with one member", g)
			}
		})
	}
}

// Spec: §6.3.1 — userName is unique among users and displayName among groups
// on replacement as on creation: a PUT that would duplicate one answers 409
// with the uniqueness error type and changes nothing. Before the fix a PUT
// gave a second user the first one's userName, and the group expansion then
// returned that name for a member the IdP never placed in the group.
func TestHandler_ReplaceRefusesDuplicateName(t *testing.T) {
	t.Parallel()
	for name, open := range idStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			ts := idServer(t, st)
			_, alice := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
				map[string]any{"userName": "alice@acme.com", "active": true})
			_, bob := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Users",
				map[string]any{"userName": "bob@acme.com", "active": true})
			_, _ = scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups", map[string]any{
				"displayName": "finance", "members": []map[string]string{{"value": bob["id"].(string)}},
			})
			_, eng := scimDo(t, http.MethodPost, ts.URL+"/scim/v2/Groups", map[string]any{"displayName": "eng"})

			code, body := scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+bob["id"].(string),
				map[string]any{"userName": "alice@acme.com", "active": true})
			if code != http.StatusConflict || body["scimType"] != "uniqueness" {
				t.Fatalf("PUT bob as alice: %d %v, want 409 uniqueness", code, body)
			}
			code, body = scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Groups/"+eng["id"].(string),
				map[string]any{"displayName": "finance"})
			if code != http.StatusConflict || body["scimType"] != "uniqueness" {
				t.Fatalf("PUT eng as finance: %d %v, want 409 uniqueness", code, body)
			}
			members, _ := st.MembersOf(t.Context(), testTenant, "finance")
			if !slices.Equal(members, []string{"bob@acme.com"}) {
				t.Fatalf("MembersOf(finance) = %v, want [bob@acme.com]", members)
			}

			// Replacing a resource with its own current name stays allowed.
			code, _ = scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+alice["id"].(string),
				map[string]any{"userName": "alice@acme.com", "active": false})
			if code != http.StatusOK {
				t.Fatalf("PUT alice unchanged name: %d", code)
			}
			code, _ = scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Groups/"+eng["id"].(string),
				map[string]any{"displayName": "eng"})
			if code != http.StatusOK {
				t.Fatalf("PUT eng unchanged name: %d", code)
			}
		})
	}
}
