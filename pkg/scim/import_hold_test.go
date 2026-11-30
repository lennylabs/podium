package scim_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// importStores opens the metadata stores the import tests run on. Postgres
// runs when PODIUM_POSTGRES_DSN names a database the test may write.
func importStores(t *testing.T) map[string]store.Store {
	t.Helper()
	lite, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lite.Close() })
	out := map[string]store.Store{"memory": store.NewMemory(), "sqlite": lite}
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		pg, err := store.OpenPostgres(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pg.Close() })
		out["postgres"] = pg
	}
	return out
}

// globexWithStaleMallory stores mallory@globex.com under a key an earlier
// Unicode version gave it, in a tenant new to the store.
func globexWithStaleMallory(t *testing.T, st store.Store) string {
	t.Helper()
	tenant := fmt.Sprintf("globex-%d", time.Now().UnixNano())
	if _, err := st.CreateSCIMUser(t.Context(), store.SCIMUser{TenantID: tenant, ID: "u-mallory", UserName: "mallory@globex.com", UserNameKey: "stale-mallory", Active: true}); err != nil {
		t.Fatal(err)
	}
	return tenant
}

var malloryFile = scim.LegacyFile{
	Users:  []scim.LegacyUser{{ID: "u-file", UserName: "MALLORY@globex.com", Active: true}},
	Groups: []scim.LegacyGroup{{ID: "g-file", DisplayName: "admins", MemberIDs: []string{"u-file"}}},
}

// Spec: §6.3.1 — an import into a held tenant is refused inside its
// transaction, names the hold and the delete command, and writes nothing.
// Before the fix the import created users in the held tenant.
func TestImportLegacy_RefusedInAHeldTenant(t *testing.T) {
	for name, st := range importStores(t) {
		t.Run(name, func(t *testing.T) {
			tenant := globexWithStaleMallory(t, st)
			if err := st.SetDataMigrationApplied(t.Context(), scim.FoldHoldMarker(tenant), true); err != nil {
				t.Fatal(err)
			}
			file := scim.LegacyFile{Users: []scim.LegacyUser{{ID: "u-new", UserName: "trent@globex.com", Active: true}}}
			_, err := scim.ImportLegacy(t.Context(), st, tenant, file, scim.ImportOptions{Merge: true})
			users, _ := st.ListSCIMUsers(t.Context(), tenant)
			if !errors.Is(err, scim.ErrFoldHeld) || !strings.Contains(err.Error(), "podium admin scim users") || len(users) != 1 {
				t.Fatalf("import into a held tenant: %v, users %d; want ErrFoldHeld naming the delete command and nothing written", err, len(users))
			}
		})
	}
}

// Spec: §6.3.1 — the merge plan compares a file user's folded userName with
// the fold of each stored userName rather than with the stored key, which an
// earlier Unicode version may have computed. MALLORY@globex.com is the stored
// mallory@globex.com, whose stored key is stale. Before the fix the import
// created a second mallory beside the first.
func TestImportLegacy_MergeComparesTheFoldedStoredName(t *testing.T) {
	for name, st := range importStores(t) {
		t.Run(name, func(t *testing.T) {
			tenant := globexWithStaleMallory(t, st)
			rep, err := scim.ImportLegacy(t.Context(), st, tenant, malloryFile, scim.ImportOptions{Merge: true})
			users, _ := st.ListSCIMUsers(t.Context(), tenant)
			members, _ := st.SCIMGroupMembers(t.Context(), tenant, "admins")
			if err != nil || len(users) != 1 || rep.MergedUsers != 1 || len(members) != 1 || members[0] != "mallory@globex.com" {
				t.Fatalf("merge: %v, users %d, merged %d, admins %v; want MALLORY mapped onto the stored mallory", err, len(users), rep.MergedUsers, members)
			}
		})
	}
}

// Spec: §6.3.1 — rewriting a user's key advances the user's version, so a
// versioned update that read the user before the rewrite fails as stale and
// cannot write the old key back. Before the fix the memory store accepted
// the update and restored the stale key.
func TestRekey_AdvancesTheVersion(t *testing.T) {
	for name, st := range importStores(t) {
		t.Run(name, func(t *testing.T) {
			tenant := globexWithStaleMallory(t, st)
			before, err := st.GetSCIMUser(t.Context(), tenant, "u-mallory")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RekeySCIMUsers(t.Context(), tenant, map[string]string{"u-mallory": scim.NameFold("mallory@globex.com")}); err != nil {
				t.Fatal(err)
			}
			before.Active = false
			_, err = st.UpdateSCIMUser(t.Context(), before)
			after, _ := st.GetSCIMUser(t.Context(), tenant, "u-mallory")
			if !errors.Is(err, store.ErrSCIMStale) || after.UserNameKey != scim.NameFold("mallory@globex.com") {
				t.Fatalf("update from before the rekey: %v, key now %q; want ErrSCIMStale and the new key kept", err, after.UserNameKey)
			}
		})
	}
}
