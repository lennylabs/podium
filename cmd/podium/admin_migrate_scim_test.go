package main

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §6.3.1, §13.10 — migrate-to-standard carries each tenant's SCIM
// directory with its ids, and a record whose id or name the target tenant
// already holds keeps the target's record.
func TestAdminMigrateToStandard_CarriesSCIMDirectory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srcDB, dstDB := filepath.Join(dir, "source.db"), filepath.Join(dir, "dest.db")
	src, err := store.OpenSQLite(srcDB)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func() error{
		func() error { return src.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}) },
		func() error {
			_, err := src.CreateSCIMUser(ctx, store.SCIMUser{TenantID: "default", ID: "u-1", UserName: "alice@acme.com", UserNameKey: scim.NameFold("alice@acme.com"), Active: true})
			return err
		},
		func() error {
			_, err := src.CreateSCIMUser(ctx, store.SCIMUser{TenantID: "default", ID: "u-2", UserName: "bob@acme.com", UserNameKey: scim.NameFold("bob@acme.com"), Active: true})
			return err
		},
		func() error {
			_, err := src.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: "default", ID: "g-1", DisplayName: "finance", MemberIDs: []string{"u-1", "u-2"}})
			return err
		},
	} {
		if err := step(); err != nil {
			t.Fatalf("seed source: %v", err)
		}
	}
	_ = src.Close()
	dst, err := store.OpenSQLite(dstDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.CreateSCIMUser(ctx, store.SCIMUser{TenantID: "default", ID: "u-9", UserName: "BOB@acme.com", UserNameKey: scim.NameFold("BOB@acme.com"), Active: false}); err != nil {
		t.Fatal(err)
	}
	_ = dst.Close()

	if rc := adminMigrateToStandard([]string{"--source-sqlite", srcDB, "--target-store", "sqlite", "--target-sqlite", dstDB}); rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	dst, err = store.OpenSQLite(dstDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dst.Close() })
	users, _ := dst.ListSCIMUsers(ctx, "default")
	var ids []string
	for _, u := range users {
		ids = append(ids, u.ID)
	}
	members, _ := dst.SCIMGroupMembers(ctx, "default", "finance")
	if !slices.Equal(ids, []string{"u-1", "u-9"}) || !slices.Equal(members, []string{"alice@acme.com"}) {
		t.Fatalf("target users %v, finance members %v; want u-1 carried, u-9 kept over the source's bob, and alice in finance", ids, members)
	}
}
