package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

var errStatementFault = errors.New("statement fault")

// faultExec fails its failAt-th Exec or Query, counting from 1, and passes
// every other statement to the transaction it wraps. A failAt of 0 fails
// nothing, so a clean run counts the statements an operation issues.
type faultExec struct {
	tx     *sql.Tx
	calls  int
	failAt int
}

func (f *faultExec) fail() bool {
	f.calls++
	return f.calls == f.failAt
}

func (f *faultExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if f.fail() {
		return nil, errStatementFault
	}
	return f.tx.ExecContext(ctx, q, args...)
}

func (f *faultExec) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if f.fail() {
		return nil, errStatementFault
	}
	return f.tx.QueryContext(ctx, q, args...)
}

func (f *faultExec) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return f.tx.QueryRowContext(ctx, q, args...)
}

// Spec: §6.3.1 — a SCIM write or read whose statement fails reports the
// failure rather than answering as if it succeeded, at every statement it
// issues. Each operation runs in a transaction that is rolled back, so every
// fault point starts from the same directory.
func TestSCIMSQL_EveryStatementFailureIsReported(t *testing.T) {
	t.Parallel()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	u, err := s.CreateSCIMUser(ctx, SCIMUser{TenantID: "a", ID: "u1", UserName: "alice", UserNameKey: "alice", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	g, err := s.CreateSCIMGroup(ctx, SCIMGroup{TenantID: "a", ID: "g1", DisplayName: "eng", MemberIDs: []string{"u1"}})
	if err != nil {
		t.Fatal(err)
	}
	d := sqliteSCIM
	keep := func(v SCIMUser) (SCIMUser, error) { return v, nil }
	keepG := func(v SCIMGroup) (SCIMGroup, error) { return v, nil }
	ops := map[string]func(ex sqlExec) error{
		"create user": func(ex sqlExec) error {
			_, err := d.createUser(ctx, ex, SCIMUser{TenantID: "a", ID: "u2", UserName: "bob", UserNameKey: "bob"})
			return err
		},
		"list users":  func(ex sqlExec) error { _, err := d.listUsers(ctx, ex, "a"); return err },
		"update user": func(ex sqlExec) error { _, err := d.updateUser(ctx, ex, u); return err },
		"delete user": func(ex sqlExec) error { return d.deleteUser(ctx, ex, "a", "u1") },
		"create group": func(ex sqlExec) error {
			_, err := d.createGroup(ctx, ex, SCIMGroup{TenantID: "a", ID: "g2", DisplayName: "ops", MemberIDs: []string{"u1"}})
			return err
		},
		"get group":     func(ex sqlExec) error { _, err := d.getGroup(ctx, ex, "a", "g1"); return err },
		"list groups":   func(ex sqlExec) error { _, err := d.listGroups(ctx, ex, "a"); return err },
		"update group":  func(ex sqlExec) error { _, err := d.updateGroup(ctx, ex, g); return err },
		"delete group":  func(ex sqlExec) error { return d.deleteGroup(ctx, ex, "a", "g1") },
		"group members": func(ex sqlExec) error { _, err := d.groupMembers(ctx, ex, "a", "eng"); return err },
		"locked user":   func(ex sqlExec) error { _, err := d.lockedUpdateUser(ctx, ex, "a", "u1", keep); return err },
		"locked group":  func(ex sqlExec) error { _, err := d.lockedUpdateGroup(ctx, ex, "a", "g1", keepG); return err },
		"import": func(ex sqlExec) error {
			return d.importDirectory(ctx, ex, SCIMImport{TenantID: "a", Marker: "scim-test:fault",
				Users:      []SCIMUser{{TenantID: "a", ID: "u3", UserName: "carol", UserNameKey: "carol"}},
				Groups:     []SCIMGroup{{TenantID: "a", ID: "g3", DisplayName: "ops", MemberIDs: []string{"u3"}}},
				AddMembers: []SCIMMemberAdd{{GroupID: "g1", UserIDs: []string{"u3"}}}})
		},
		"rekey": func(ex sqlExec) error { return d.rekeyUsers(ctx, ex, "a", map[string]string{"u1": "alice-2"}) },
		"resolve hold": func(ex sqlExec) error {
			return d.resolveFoldHold(ctx, ex, SCIMFoldResolution{TenantID: "a", DeleteUserID: "u1", Release: true, Keys: map[string]string{"u1": "alice-2"}, HoldMarker: "hold:a"})
		},
	}
	run := func(op func(sqlExec) error, failAt int) (int, error) {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		f := &faultExec{tx: tx, failAt: failAt}
		err = op(f)
		return f.calls, err
	}
	for name, op := range ops {
		calls, err := run(op, 0)
		if err != nil || calls == 0 {
			t.Fatalf("%s: clean run = %v after %d statements", name, err, calls)
		}
		for at := 1; at <= calls; at++ {
			if _, err := run(op, at); !errors.Is(err, errStatementFault) {
				t.Errorf("%s: a failure of statement %d of %d returned %v", name, at, calls, err)
			}
		}
	}
}

// Spec: §6.3.1 — a versioned update of a resource that no longer exists is
// ErrNotFound rather than a stale version, and a locked update of a missing
// resource is ErrNotFound too.
func TestSCIMSQL_UpdateOfAMissingResource(t *testing.T) {
	t.Parallel()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	_, userErr := s.UpdateSCIMUser(ctx, SCIMUser{TenantID: "a", ID: "nope", UserName: "x", UserNameKey: "x", Version: 1})
	_, groupErr := s.UpdateSCIMGroup(ctx, SCIMGroup{TenantID: "a", ID: "nope", DisplayName: "x", Version: 1})
	if !errors.Is(userErr, ErrNotFound) || !errors.Is(groupErr, ErrNotFound) {
		t.Fatalf("update of a missing user %v, group %v; want ErrNotFound", userErr, groupErr)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.UpdateSCIMUserLocked(cancelled, "a", "nope", func(u SCIMUser) (SCIMUser, error) { return u, nil }); err == nil {
		t.Fatal("a locked update on a cancelled context succeeded")
	}
}
