package serverboot

import (
	"context"
	"errors"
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
	if a.UserNameKey != scim.NameFold("alice") || b.UserNameKey != scim.NameFold("bob") || !done || !strings.Contains(buf.String(), "recomputed 2 folded userName keys") {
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
