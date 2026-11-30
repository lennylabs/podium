package scim_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/scim"
)

// Spec: §6.3.1 — a tenant's first write that the store file cannot hold is
// undone together with the directory it created, so the tenant reads empty
// and a later successful save writes no trace of it.
func TestFileStore_FailedFirstWriteOfTenantIsUndone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "scim.json")
	fs, err := scim.LoadFileStore(path, "")
	if err != nil {
		t.Fatalf("LoadFileStore: %v", err)
	}
	if _, err := fs.CreateUser(t.Context(), "acme", scim.User{UserName: "alice", Active: true}); err != nil {
		t.Fatalf("acme alice: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	_, err = fs.CreateUser(t.Context(), "globex", scim.User{UserName: "bob", Active: true})
	if !errors.Is(err, scim.ErrPersist) {
		t.Fatalf("globex CreateUser on an unwritable directory = %v, want ErrPersist", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if users, _ := fs.ListUsers(t.Context(), "globex", scim.Filter{}); len(users) != 0 {
		t.Fatalf("globex holds %v after an undone write", users)
	}
	if _, err := fs.CreateUser(t.Context(), "acme", scim.User{UserName: "carol", Active: true}); err != nil {
		t.Fatalf("acme carol: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "globex") || strings.Contains(string(raw), `"bob"`) {
		t.Fatalf("store file holds the undone globex write:\n%s", raw)
	}
}

// Spec: §4.7.1, §6.3.1 — a request on one tenant's directory does not wait
// for a write to another tenant's directory. The test holds a PATCH on acme
// inside its apply function, which runs while the store holds acme's
// directory, and checks that globex's group expansion, reads, and (on the
// memory store) writes complete meanwhile. Before the fix one lock covered
// every tenant, so each of them waited until acme's PATCH returned.
func TestStore_TenantWriteDoesNotBlockOtherTenant(t *testing.T) {
	t.Parallel()
	stores := map[string]func(t *testing.T) (scim.Store, bool){
		"memory": func(*testing.T) (scim.Store, bool) { return scim.NewMemory(), true },
		"file": func(t *testing.T) (scim.Store, bool) {
			fs, err := scim.LoadFileStore(filepath.Join(t.TempDir(), "scim.json"), "")
			if err != nil {
				t.Fatalf("LoadFileStore: %v", err)
			}
			// The file holds every tenant, so file-store writes are
			// serialized; reads and group expansion are not.
			return fs, false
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
