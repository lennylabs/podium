package scim_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// rekeyFails is a directory store whose key rewrite fails.
type rekeyFails struct{ store.SCIMDirectoryStore }

func (rekeyFails) RekeySCIMUsers(context.Context, string, map[string]string) error {
	return errInjected
}

// Spec: §6.3.1 — the refold rewrites only the keys NameFold computes
// differently, refuses keys that collide and names every user in the
// collision, and reports store failures.
func TestRefoldUserNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := store.NewMemory()
	for _, u := range []store.SCIMUser{
		{TenantID: "a", ID: "u-1", UserName: "ALICE", UserNameKey: "stale"},
		{TenantID: "a", ID: "u-2", UserName: "bob", UserNameKey: scim.NameFold("bob")},
		{TenantID: "b", ID: "u-3", UserName: "Carol", UserNameKey: "k-3"},
		{TenantID: "b", ID: "u-4", UserName: "carol", UserNameKey: "k-4"},
	} {
		if _, err := mem.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	n, err := scim.RefoldUserNames(ctx, mem, "a")
	alice, _ := mem.GetSCIMUser(ctx, "a", "u-1")
	if err != nil || n != 1 || alice.UserNameKey != scim.NameFold("ALICE") {
		t.Fatalf("refold a = %d, %v; alice key %q", n, err, alice.UserNameKey)
	}
	if n, err := scim.RefoldUserNames(ctx, mem, "a"); err != nil || n != 0 {
		t.Fatalf("second refold = %d, %v; want nothing to change", n, err)
	}
	_, err = scim.RefoldUserNames(ctx, mem, "b")
	var coll *scim.FoldCollisionError
	if !errors.As(err, &coll) || len(coll.Users) != 2 || !strings.Contains(err.Error(), `u-3 ("Carol"), u-4 ("carol")`) {
		t.Fatalf("refold b = %v; want a collision naming u-3 and u-4", err)
	}
	if carol, _ := mem.GetSCIMUser(ctx, "b", "u-3"); carol.UserNameKey != "k-3" {
		t.Fatalf("a refused refold changed u-3's key to %q", carol.UserNameKey)
	}
	if _, err := scim.RefoldUserNames(ctx, &importFaults{SCIMDirectoryStore: mem, failListUsers: true}, "a"); !errors.Is(err, scim.ErrPersist) {
		t.Errorf("unreadable directory: %v, want ErrPersist", err)
	}
	stale := store.NewMemory()
	if _, err := stale.CreateSCIMUser(ctx, store.SCIMUser{TenantID: "a", ID: "u-1", UserName: "ALICE", UserNameKey: "stale"}); err != nil {
		t.Fatal(err)
	}
	if _, err := scim.RefoldUserNames(ctx, rekeyFails{stale}, "a"); !errors.Is(err, scim.ErrPersist) {
		t.Errorf("failed rewrite: %v, want ErrPersist", err)
	}
}
