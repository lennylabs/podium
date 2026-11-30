package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/lib/pq"
	"github.com/mattn/go-sqlite3"
)

// Spec: §6.3.1 — every SCIM directory operation reports a metadata-store
// failure instead of answering as if it succeeded. A closed database fails
// each statement.
func TestSQLiteSCIM_StoreFailuresAreReported(t *testing.T) {
	t.Parallel()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := s.CreateSCIMUser(ctx, SCIMUser{TenantID: "a", ID: "u1", UserName: "alice", UserNameKey: "alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSCIMGroup(ctx, SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "eng", MemberIDs: []string{"u1"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	calls := map[string]func() error{
		"create user": func() error {
			_, err := s.CreateSCIMUser(ctx, SCIMUser{TenantID: "a", ID: "u2", UserName: "bob", UserNameKey: "bob"})
			return err
		},
		"get user":   func() error { _, err := s.GetSCIMUser(ctx, "a", "u1"); return err },
		"list users": func() error { _, err := s.ListSCIMUsers(ctx, "a"); return err },
		"update user": func() error {
			_, err := s.UpdateSCIMUser(ctx, SCIMUser{TenantID: "a", ID: "u1", UserName: "x", UserNameKey: "x", Version: 1})
			return err
		},
		"delete user": func() error { return s.DeleteSCIMUser(ctx, "a", "u1") },
		"create group": func() error {
			_, err := s.CreateSCIMGroup(ctx, SCIMGroup{TenantID: "a", ID: "g2", DisplayName: "ops"})
			return err
		},
		"get group":   func() error { _, err := s.GetSCIMGroup(ctx, "a", "g1"); return err },
		"list groups": func() error { _, err := s.ListSCIMGroups(ctx, "a"); return err },
		"update group": func() error {
			_, err := s.UpdateSCIMGroup(ctx, SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "x", Version: 1})
			return err
		},
		"delete group":  func() error { return s.DeleteSCIMGroup(ctx, "a", "g1") },
		"group members": func() error { _, err := s.SCIMGroupMembers(ctx, "a", "eng"); return err },
	}
	for name, call := range calls {
		if err := call(); err == nil || errors.Is(err, ErrSCIMConflict) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a closed database: err = %v, want a store failure", name, err)
		}
	}
}

// Spec: §6.3.1 — a unique violation of either backend is ErrSCIMConflict,
// and any other error passes through.
func TestSCIMConflictMapping(t *testing.T) {
	t.Parallel()
	other := errors.New("other")
	for err, want := range map[error]bool{
		&pq.Error{Code: "23505"}:                                     true,
		&pq.Error{Code: "40001"}:                                     false,
		sqlite3.Error{ExtendedCode: sqlite3.ErrConstraintUnique}:     true,
		sqlite3.Error{ExtendedCode: sqlite3.ErrConstraintPrimaryKey}: true,
		sqlite3.Error{ExtendedCode: sqlite3.ErrConstraintNotNull}:    false,
		other: false,
	} {
		got := conflictOr(err)
		if (got == ErrSCIMConflict) != want || (!want && got != err) {
			t.Errorf("conflictOr(%v) = %v, want conflict %t", err, got, want)
		}
	}
}

// Spec: §4.7.1, §6.3.1 — the SCIM path retries the org provisioning on the
// errors that a CREATE ... IF NOT EXISTS racing another session raises, and
// on no other error.
func TestIsProvisioningRace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  *pq.Error
		want bool
	}{
		{&pq.Error{Code: "23505"}, true},
		{&pq.Error{Code: "42P06"}, true},
		{&pq.Error{Code: "42P07"}, true},
		{&pq.Error{Code: "42710"}, true},
		{&pq.Error{Code: "42601"}, false},
	} {
		if got := isProvisioningRace(fmt.Errorf("provision: %w", c.err)); got != c.want {
			t.Errorf("code %s: %t, want %t", c.err.Code, got, c.want)
		}
	}
	if isProvisioningRace(errors.New("plain")) {
		t.Error("a non-Postgres error read as a provisioning race")
	}
}
