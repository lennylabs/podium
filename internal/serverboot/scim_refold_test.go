package serverboot

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// refoldFaults is a store whose tenant list or directory read fails.
type refoldFaults struct {
	store.Store
	listErr, usersErr error
}

func (r refoldFaults) ListTenants(ctx context.Context) ([]store.Tenant, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.Store.ListTenants(ctx)
}

func (r refoldFaults) ListSCIMUsers(ctx context.Context, tenant string) ([]store.SCIMUser, error) {
	if r.usersErr != nil {
		return nil, r.usersErr
	}
	return r.Store.ListSCIMUsers(ctx, tenant)
}

// Spec: §6.3.1 — the refold runs once per Unicode version: it recomputes the
// keys of every listed tenant and of the sole tenant, records the version,
// and is skipped while the version is recorded. A store failure refuses the
// start.
func TestRefoldSCIMUserNames(t *testing.T) {
	ctx := t.Context()
	buf := captureLog(t)
	st := openTestSQLite(t)
	if err := st.CreateTenant(ctx, store.Tenant{ID: "listed", Name: "listed"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.SCIMUser{
		{TenantID: "listed", ID: "u-1", UserName: "ALICE", UserNameKey: "stale-1"},
		{TenantID: "sole", ID: "u-2", UserName: "BOB", UserNameKey: "stale-2"},
	} {
		if _, err := st.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := refoldSCIMUserNames(ctx, st, "sole"); err != nil {
		t.Fatal(err)
	}
	a, _ := st.GetSCIMUser(ctx, "listed", "u-1")
	b, _ := st.GetSCIMUser(ctx, "sole", "u-2")
	done, _ := st.DataMigrationApplied(ctx, dataMigrationSCIMNameFold+unicode.Version)
	if a.UserNameKey != scim.NameFold("alice") || b.UserNameKey != scim.NameFold("bob") || !done || !strings.Contains(buf.String(), "rekeyed tenants: listed, sole (2 keys); held tenants: none") {
		t.Fatalf("keys %q and %q, marker %t, log %q", a.UserNameKey, b.UserNameKey, done, buf.String())
	}
	if err := refoldSCIMUserNames(ctx, refoldFaults{Store: st, listErr: errors.New("boom")}, "sole"); err != nil {
		t.Fatalf("a recorded version still refolded: %v", err)
	}
	broken := errors.New("store unavailable")
	for name, s := range map[string]store.Store{
		"marker":  markerFaults{Store: openTestSQLite(t), readErr: broken},
		"tenants": refoldFaults{Store: openTestSQLite(t), listErr: broken},
		"users":   refoldFaults{Store: openTestSQLite(t), usersErr: broken},
		"record":  markerFaults{Store: openTestSQLite(t), writeErr: broken},
	} {
		if err := refoldSCIMUserNames(ctx, s, "sole"); err == nil {
			t.Errorf("%s failure: the refold succeeded", name)
		}
	}
}

// Spec: §6.3.1 — a fold collision holds only its tenant. U+A7CB, which
// Unicode 16 assigned, folds to U+0264, so two users stored apart under an
// earlier version collide under this one: the start rekeys every other
// tenant, keeps the colliding tenant's keys, records its hold, logs
// config.scim_name_fold_collision with each user, and names the tenants it
// rekeyed and held. Deleting one of the users with the command resolves the
// collision, rekeys the tenant, and releases the hold. Before the fix the
// collision refused the start and rekeyed no tenant.
func TestRefoldSCIMUserNames_ConfinesACollisionToItsTenant(t *testing.T) {
	ctx := t.Context()
	buf := captureLog(t)
	st := openTestSQLite(t)
	acme, globex := orgIDForName("acme"), orgIDForName("globex")
	for _, tenant := range []store.Tenant{{ID: acme, Name: "acme"}, {ID: globex, Name: "globex"}} {
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []store.SCIMUser{
		{TenantID: acme, ID: "u-1", UserName: "\uA7CBx@acme.com", UserNameKey: "stale-1"},
		{TenantID: acme, ID: "u-2", UserName: "\u0264x@acme.com", UserNameKey: "stale-2"},
		{TenantID: globex, ID: "u-3", UserName: "BOB@globex.com", UserNameKey: "stale-3"},
	} {
		if _, err := st.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := refoldSCIMUserNames(ctx, st, ""); err != nil {
		t.Fatalf("a collision in one tenant refused the start: %v", err)
	}
	held, _ := st.DataMigrationApplied(ctx, "scim-name-fold-held:"+acme)
	u1, _ := st.GetSCIMUser(ctx, acme, "u-1")
	bob, _ := st.GetSCIMUser(ctx, globex, "u-3")
	out := buf.String()
	if !held || u1.UserNameKey != "stale-1" || bob.UserNameKey != scim.NameFold("BOB@globex.com") {
		t.Fatalf("hold %t, acme key %q, globex key %q; want acme held unchanged and globex rekeyed\n%s", held, u1.UserNameKey, bob.UserNameKey, out)
	}
	for _, want := range []string{"config.scim_name_fold_collision", acme, "u-1", "u-2", "rekeyed tenants: " + globex, "held tenants: " + acme} {
		if !strings.Contains(out, want) {
			t.Errorf("log does not name %q:\n%s", want, out)
		}
	}
	var stdout bytes.Buffer
	if err := deleteSCIMUser(ctx, st, "acme", "u-2", &stdout); err != nil {
		t.Fatalf("delete: %v", err)
	}
	held, _ = st.DataMigrationApplied(ctx, "scim-name-fold-held:"+acme)
	u1, _ = st.GetSCIMUser(ctx, acme, "u-1")
	if held || u1.UserNameKey != scim.NameFold("\uA7CBx@acme.com") || !strings.Contains(stdout.String(), "released") {
		t.Fatalf("after the delete: hold %t, u-1 key %q, output %q", held, u1.UserNameKey, stdout.String())
	}
}

// Spec: §6.3.1 — podium admin scim users refuses an org that names no
// tenant and an id that names no user, keeps the hold and names the users
// when a collision remains, exits 2 on a usage error, and fails when the
// configuration does not load.
func TestSCIMUsersCommand_Refusals(t *testing.T) {
	ctx := t.Context()
	captureLog(t)
	st := openTestSQLite(t)
	acme := orgIDForName("acme")
	if err := st.CreateTenant(ctx, store.Tenant{ID: acme, Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.SCIMUser{
		{TenantID: acme, ID: "u-1", UserName: "\uA7CBx", UserNameKey: "k-1"},
		{TenantID: acme, ID: "u-2", UserName: "\u0264x", UserNameKey: "k-2"},
		{TenantID: acme, ID: "u-3", UserName: "\u0264X", UserNameKey: "k-3"},
	} {
		if _, err := st.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := refoldSCIMUserNames(ctx, st, ""); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := deleteSCIMUser(ctx, st, "initech", "u-1", &out); err == nil || !strings.Contains(err.Error(), `"initech"`) {
		t.Errorf("unknown org: %v", err)
	}
	if err := deleteSCIMUser(ctx, st, "acme", "u-9", &out); err == nil || !strings.Contains(err.Error(), "u-9") {
		t.Errorf("unknown user: %v", err)
	}
	err := deleteSCIMUser(ctx, st, "acme", "u-3", &out)
	held, _ := st.DataMigrationApplied(ctx, scim.FoldHoldMarker(acme))
	if err == nil || !strings.Contains(err.Error(), "collision remains") || !strings.Contains(err.Error(), "u-1") || !held {
		t.Errorf("remaining collision: %v, hold %t", err, held)
	}
	var stderr bytes.Buffer
	for args, want := range map[string]int{"": 2, "--org acme": 2, "--delete u-1": 2, "--bogus": 2, "-h": 0, "--org acme --delete u-1 extra": 2} {
		stderr.Reset()
		if got := SCIMUsersExitCode(&stderr, RunSCIMUsers(ctx, strings.Fields(args), &out)); got != want {
			t.Errorf("args %q: exit %d, want %d; stderr %q", args, got, want, stderr.String())
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PODIUM_CONFIG_FILE", filepath.Join(t.TempDir(), "missing.yaml"))
	if err := RunSCIMUsers(ctx, []string{"--org", "acme", "--delete", "u-1"}, &out); err == nil {
		t.Error("a command whose configuration does not load succeeded")
	}
}

// Spec: §6.3.1 — a store that cannot record a tenant's hold, or release one,
// refuses the start rather than serving writes the hold would refuse.
func TestRefoldSCIMUserNames_HoldRecordFailures(t *testing.T) {
	ctx := t.Context()
	captureLog(t)
	broken := errors.New("store unavailable")
	colliding := openTestSQLite(t)
	clean := openTestSQLite(t)
	for _, u := range []store.SCIMUser{
		{TenantID: "sole", ID: "u-1", UserName: "\uA7CBx", UserNameKey: "k-1"},
		{TenantID: "sole", ID: "u-2", UserName: "\u0264x", UserNameKey: "k-2"},
	} {
		if _, err := colliding.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := clean.CreateSCIMUser(ctx, store.SCIMUser{TenantID: "sole", ID: "u-1", UserName: "alice", UserNameKey: "alice"}); err != nil {
		t.Fatal(err)
	}
	for name, st := range map[string]store.Store{"hold": colliding, "release": clean} {
		if err := refoldSCIMUserNames(ctx, markerFaults{Store: st, writeErr: broken}, "sole"); err == nil {
			t.Errorf("%s: a failed marker write was not reported", name)
		}
	}
}

// namedMarkerFaults is a store whose writes of markers with one prefix fail,
// and whose user list or hold resolution fails on demand.
type namedMarkerFaults struct {
	store.Store
	prefix              string
	listErr, resolveErr error
}

func (m namedMarkerFaults) ListSCIMUsers(ctx context.Context, tenant string) ([]store.SCIMUser, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	return m.Store.ListSCIMUsers(ctx, tenant)
}

func (m namedMarkerFaults) ResolveSCIMFoldHold(ctx context.Context, r store.SCIMFoldResolution) error {
	if m.resolveErr != nil {
		return m.resolveErr
	}
	return m.Store.ResolveSCIMFoldHold(ctx, r)
}

func (m namedMarkerFaults) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	if m.prefix != "" && strings.HasPrefix(name, m.prefix) {
		return errors.New("marker write failed")
	}
	return m.Store.SetDataMigrationApplied(ctx, name, applied)
}

// Spec: §6.3.1 — the command runs against the store the registry's
// configuration names; a failed read of the directory and a failed
// transaction are reported and delete nothing; a failed record of the
// Unicode version refuses the start.
func TestSCIMUsersCommand_ConfiguredStoreAndFailures(t *testing.T) {
	ctx := t.Context()
	captureLog(t)
	dir := t.TempDir()
	db := filepath.Join(dir, "podium.db")
	t.Setenv("HOME", dir)
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	t.Setenv("PODIUM_SQLITE_PATH", db)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	acme := orgIDForName("acme")
	st, err := store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTenant(ctx, store.Tenant{ID: acme, Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"u-1", "u-2", "u-3"} {
		if _, err := st.CreateSCIMUser(ctx, store.SCIMUser{TenantID: acme, ID: id, UserName: id, UserNameKey: scim.NameFold(id)}); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := deleteSCIMUser(ctx, namedMarkerFaults{Store: st, resolveErr: errors.New("transaction failed")}, "acme", "u-1", &out); err == nil {
		t.Error("a failed transaction was not reported")
	}
	if err := deleteSCIMUser(ctx, namedMarkerFaults{Store: st, listErr: errors.New("list failed")}, "acme", "u-1", &out); err == nil {
		t.Error("a failed read of the directory was not reported")
	}
	if _, err := st.GetSCIMUser(ctx, acme, "u-1"); err != nil {
		t.Fatalf("a failed run deleted u-1: %v", err)
	}
	if err := refoldSCIMUserNames(ctx, namedMarkerFaults{Store: openTestSQLite(t), prefix: dataMigrationSCIMNameFold}, "sole"); err == nil {
		t.Error("a failed record of the Unicode version was not reported")
	}
	_ = st.Close()
	out.Reset()
	if err := RunSCIMUsers(ctx, []string{"--org", "acme", "--delete", "u-2"}, &out); err != nil || !strings.Contains(out.String(), "deleted user u-2") {
		t.Fatalf("RunSCIMUsers: %v, output %q", err, out.String())
	}
}

// heldAcme stores acme with the U+A7CB and U+0264 users under the keys an
// earlier Unicode version gave them, and holds the tenant.
func heldAcme(t *testing.T, st store.Store) string {
	t.Helper()
	ctx := t.Context()
	acme := orgIDForName("acme")
	if err := st.CreateTenant(ctx, store.Tenant{ID: acme, Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.SCIMUser{
		{TenantID: acme, ID: "u-1", UserName: "\uA7CBx", UserNameKey: "k-1"},
		{TenantID: acme, ID: "u-2", UserName: "\u0264x", UserNameKey: "k-2"},
	} {
		if _, err := st.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := refoldSCIMUserNames(ctx, st, ""); err != nil {
		t.Fatal(err)
	}
	return acme
}

// Spec: §6.3.1 — the command deletes the user, rekeys the tenant, and
// releases the hold in one transaction, so a store failure on the way never
// leaves the user deleted with the hold in place. Before the fix the delete
// was committed and a failed release stranded the hold.
func TestSCIMUsersCommand_DeleteAndReleaseTogether(t *testing.T) {
	ctx := t.Context()
	captureLog(t)
	st := openTestSQLite(t)
	acme := heldAcme(t, st)
	var out bytes.Buffer
	err := deleteSCIMUser(ctx, namedMarkerFaults{Store: st, prefix: "scim-name-fold-held:"}, "acme", "u-2", &out)
	_, getErr := st.GetSCIMUser(ctx, acme, "u-2")
	held, _ := st.DataMigrationApplied(ctx, scim.FoldHoldMarker(acme))
	if errors.Is(getErr, store.ErrNotFound) && held {
		t.Fatalf("the user was deleted and the hold stranded (err %v)", err)
	}
}

// Spec: §6.3.1 — a run whose id names no user, such as a repeat after a
// deletion succeeded, still rekeys the tenant and releases its hold. Before
// the fix it answered that the user was not found and left the hold.
func TestSCIMUsersCommand_RepeatAfterTheDeletion(t *testing.T) {
	ctx := t.Context()
	captureLog(t)
	st := openTestSQLite(t)
	acme := heldAcme(t, st)
	if err := st.DeleteSCIMUser(ctx, acme, "u-2"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := deleteSCIMUser(ctx, st, "acme", "u-2", &out)
	held, _ := st.DataMigrationApplied(ctx, scim.FoldHoldMarker(acme))
	u1, _ := st.GetSCIMUser(ctx, acme, "u-1")
	if err != nil || held || u1.UserNameKey != scim.NameFold("\uA7CBx") {
		t.Fatalf("repeat run: %v, hold %t, u-1 key %q, output %q", err, held, u1.UserNameKey, out.String())
	}
}
