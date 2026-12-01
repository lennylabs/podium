package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// countingExec passes statements to ex and fails the failAt-th Exec,
// counting from 1; a failAt of 0 fails nothing.
type countingExec struct {
	ex     sqlExec
	calls  int
	failAt int
}

func (c *countingExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	c.calls++
	if c.calls == c.failAt {
		return nil, errStatementFault
	}
	return c.ex.ExecContext(ctx, q, args...)
}

func (c *countingExec) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return c.ex.QueryContext(ctx, q, args...)
}

func (c *countingExec) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return c.ex.QueryRowContext(ctx, q, args...)
}

// Spec: §6.3.1 — the deletion, the rekey, and the hold release are one
// transaction: a store error at any of their statements, the release
// included, leaves the user, its keys, and the hold as they were.
func TestSQLiteSCIM_ResolveFoldHoldRollsBack(t *testing.T) {
	t.Parallel()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	for _, u := range []SCIMUser{
		{TenantID: "a", ID: "u-1", UserName: "alice", UserNameKey: "stale-1"},
		{TenantID: "a", ID: "u-2", UserName: "bob", UserNameKey: "stale-2"},
	} {
		if _, err := s.CreateSCIMUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetDataMigrationApplied(ctx, "hold:a", true); err != nil {
		t.Fatal(err)
	}
	r := SCIMFoldResolution{TenantID: "a", DeleteUserID: "u-2", Release: true, Keys: map[string]string{"u-1": "alice"}, HoldMarker: "hold:a"}
	clean := &countingExec{}
	if err := s.immediateTx(ctx, func(ex sqlExec) error {
		clean.ex = ex
		if err := sqliteSCIM.resolveFoldHold(ctx, clean, r); err != nil {
			return err
		}
		return errors.New("roll back the dry run")
	}); err == nil || clean.calls == 0 {
		t.Fatalf("dry run: %v after %d statements", err, clean.calls)
	}
	for at := 1; at <= clean.calls; at++ {
		err := s.immediateTx(ctx, func(ex sqlExec) error {
			return sqliteSCIM.resolveFoldHold(ctx, &countingExec{ex: ex, failAt: at}, r)
		})
		u2, getErr := s.GetSCIMUser(ctx, "a", "u-2")
		u1, _ := s.GetSCIMUser(ctx, "a", "u-1")
		held, _ := s.DataMigrationApplied(ctx, "hold:a")
		if !errors.Is(err, errStatementFault) || getErr != nil || u2.ID != "u-2" || u1.UserNameKey != "stale-1" || !held {
			t.Fatalf("failure at statement %d of %d: err %v, u-2 %v, u-1 key %q, hold %t; want nothing changed", at, clean.calls, err, getErr, u1.UserNameKey, held)
		}
	}
	if err := s.ResolveSCIMFoldHold(ctx, r); err != nil {
		t.Fatal(err)
	}
	_, getErr := s.GetSCIMUser(ctx, "a", "u-2")
	held, _ := s.DataMigrationApplied(ctx, "hold:a")
	if !errors.Is(getErr, ErrNotFound) || held {
		t.Fatalf("after the resolution: u-2 %v, hold %t", getErr, held)
	}
}
