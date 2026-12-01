package scim_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.1, §6.3.1 — a request on one tenant's directory does not wait
// for a write to another tenant's directory. The test holds a PATCH on acme
// inside its apply function, which runs while the store holds acme's
// directory, and checks that globex's group expansion and reads complete
// meanwhile, and on the memory store its writes as well. Before the fix one lock covered
// every tenant, so each of them waited until acme's PATCH returned.
func TestStore_TenantWriteDoesNotBlockOtherTenant(t *testing.T) {
	t.Parallel()
	stores := map[string]func(t *testing.T) (scim.Store, bool){
		"memory": func(*testing.T) (scim.Store, bool) { return scim.NewMemory(), true },
		"sqlite": func(t *testing.T) (scim.Store, bool) {
			db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			// SQLite admits one writing transaction at a time, so writes of
			// all tenants are serialized; reads and the expansion still do
			// not wait.
			return scim.NewDirectory(db), false
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, writesIndependent := open(t)
			ctx := t.Context()
			bob, err := st.CreateUser(ctx, "globex", scim.User{UserName: "bob", Active: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.CreateGroup(ctx, "globex", scim.Group{DisplayName: "eng", MemberIDs: []string{bob.ID}}); err != nil {
				t.Fatal(err)
			}
			big, err := st.CreateGroup(ctx, "acme", scim.Group{DisplayName: "big"})
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := st.PatchGroup(ctx, "acme", big.ID, func(g scim.Group) (scim.Group, error) {
					close(entered)
					<-release
					return g, nil
				})
				done <- err
			}()
			<-entered
			defer func() {
				close(release)
				if err := <-done; err != nil {
					t.Errorf("acme PATCH: %v", err)
				}
			}()

			within := func(what string, fn func()) {
				t.Helper()
				finished := make(chan struct{})
				go func() { fn(); close(finished) }()
				select {
				case <-finished:
				case <-time.After(2 * time.Second):
					t.Errorf("%s waited behind acme's write", what)
				}
			}
			within("globex MembersOf", func() {
				if m, _ := st.MembersOf(ctx, "globex", "eng"); len(m) != 1 {
					t.Errorf("globex MembersOf(eng) = %v", m)
				}
			})
			within("globex ListUsers", func() { _, _ = st.ListUsers(ctx, "globex", scim.Filter{}) })
			within("globex ListGroups", func() { _, _ = st.ListGroups(ctx, "globex", scim.Filter{}) })
			if writesIndependent {
				within("globex CreateUser", func() {
					if _, err := st.CreateUser(ctx, "globex", scim.User{UserName: "carol", Active: true}); err != nil {
						t.Errorf("globex CreateUser: %v", err)
					}
				})
				within("initech CreateUser (new directory)", func() {
					if _, err := st.CreateUser(ctx, "initech", scim.User{UserName: "dave", Active: true}); err != nil {
						t.Errorf("initech CreateUser: %v", err)
					}
				})
			}
		})
	}
}
