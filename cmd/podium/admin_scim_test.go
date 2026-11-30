package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §13.12 — `podium admin scim` dispatches its import subcommand,
// prints its subcommand list for a help request or a bare group, and
// refuses an unknown subcommand.
func TestAdminSCIMCmd_Dispatch(t *testing.T) {
	for args, want := range map[string]int{"": 2, "--help": 0, "configure": 2, "import": 2, "import --help": 0} {
		if got := adminCmd(append([]string{"scim"}, strings.Fields(args)...)); got != want {
			t.Errorf("podium admin scim %s = %d, want %d", args, got, want)
		}
	}
}

// failingSCIMTarget is a migration target whose SCIM writes fail.
type failingSCIMTarget struct {
	store.Store
	userErr, groupErr error
}

func (f failingSCIMTarget) CreateSCIMUser(ctx context.Context, u store.SCIMUser) (store.SCIMUser, error) {
	if f.userErr != nil {
		return store.SCIMUser{}, f.userErr
	}
	return f.Store.CreateSCIMUser(ctx, u)
}

func (f failingSCIMTarget) CreateSCIMGroup(ctx context.Context, g store.SCIMGroup) (store.SCIMGroup, error) {
	if f.groupErr != nil {
		return store.SCIMGroup{}, f.groupErr
	}
	return f.Store.CreateSCIMGroup(ctx, g)
}

// Spec: §13.10 — a SCIM directory write the target refuses for a reason
// other than an existing record stops the migration with an error naming
// the record.
func TestCopySCIMDirectory_WriteErrorsStopTheCopy(t *testing.T) {
	ctx := context.Background()
	tp := tenantPlan{
		tenant:     store.Tenant{ID: "a"},
		scimUsers:  []store.SCIMUser{{TenantID: "a", ID: "u-1", UserName: "alice", UserNameKey: scim.NameFold("alice")}},
		scimGroups: []store.SCIMGroup{{TenantID: "a", ID: "g-1", DisplayName: "eng"}},
	}
	disk := errors.New("disk full")
	for name, c := range map[string]struct {
		target failingSCIMTarget
		want   string
	}{
		"user":  {failingSCIMTarget{Store: store.NewMemory(), userErr: disk}, "copy SCIM user a/u-1"},
		"group": {failingSCIMTarget{Store: store.NewMemory(), groupErr: disk}, "copy SCIM group a/g-1"},
	} {
		if err := copySCIMDirectory(ctx, c.target, tp); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}
