package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// openVisibilitySQLite opens a SQLite store holding tenant t and the live
// layer L.
func openVisibilitySQLite(t *testing.T) *SQLite {
	t.Helper()
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x", VisibilitySource: VisibilitySourceDeclared}); err != nil {
		t.Fatal(err)
	}
	return s
}

// Spec: §4.7.11 (Visibility of a path-bootstrapped layer), §4.6 — a
// visibility_pending column that does not decode fails the layer read, and
// each visibility write refuses a list entry the SQL stores cannot read back
// as written, in the row it writes or in the members it expects, before it
// changes anything.
func TestLayerVisibility_DecodeAndListFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if _, err := parsePending("not json"); err == nil {
		t.Fatal("a visibility_pending column that is not JSON decoded")
	}
	bad := []string{"a" + layerListSeparator + "b"}
	badState := VisibilityState{Visibility: LayerVisibility{Groups: bad}, Source: VisibilitySourceDeclared}

	m := NewMemory()
	if err := m.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatal(err)
	}
	row := LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x", VisibilitySource: VisibilitySourceDeclared}
	if err := m.PutLayerConfig(ctx, row); err != nil {
		t.Fatal(err)
	}
	held, err := m.GetLayerConfig(ctx, "t", "L")
	if err != nil {
		t.Fatal(err)
	}
	// The live writes act on the registration they read.
	row.CreatedAt = held.CreatedAt
	badRow := row
	badRow.Users = bad
	for name, err := range map[string]error{
		"memory keeping put":        m.PutLayerConfigKeepingVisibility(ctx, badRow),
		"memory set, bad expect":    m.SetLayerVisibilityIf(ctx, "t", "L", badState, held.VisibilityState()),
		"memory put-if, bad row":    m.PutLayerConfigIf(ctx, badRow, held.VisibilityState()),
		"memory put-if, bad expect": m.PutLayerConfigIf(ctx, row, badState),
	} {
		if !errors.Is(err, ErrLayerListEntry) {
			t.Errorf("%s: %v, want ErrLayerListEntry", name, err)
		}
	}

	s := openVisibilitySQLite(t)
	sheld, err := s.GetLayerConfig(ctx, "t", "L")
	if err != nil {
		t.Fatal(err)
	}
	// The live writes act on the registration they read.
	row.CreatedAt, badRow.CreatedAt = sheld.CreatedAt, sheld.CreatedAt
	for name, err := range map[string]error{
		"sqlite set, bad expect":    s.SetLayerVisibilityIf(ctx, "t", "L", sheld.VisibilityState(), badState),
		"sqlite set, bad next":      s.SetLayerVisibilityIf(ctx, "t", "L", badState, sheld.VisibilityState()),
		"sqlite put-if, bad expect": s.PutLayerConfigIf(ctx, row, badState),
		"sqlite put-if, bad row":    s.PutLayerConfigIf(ctx, badRow, sheld.VisibilityState()),
	} {
		if !errors.Is(err, ErrLayerListEntry) {
			t.Errorf("%s: %v, want ErrLayerListEntry", name, err)
		}
	}
	if got, err := s.GetLayerConfig(ctx, "t", "L"); err != nil || len(got.Users) != 0 || len(got.Groups) != 0 {
		t.Fatalf("a refused write changed the row: %+v, %v", got, err)
	}

	if _, err := s.db.ExecContext(ctx, `UPDATE layer_configs SET visibility_pending = 'not json'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetLayerConfig(ctx, "t", "L"); err == nil || !strings.Contains(err.Error(), "decode visibility_pending") {
		t.Fatalf("read of an undecodable visibility_pending column: %v", err)
	}
}

// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Passed layer step,
// Writes that keep the visibility) — a visibility write returns the error
// of a store that cannot run its statement, rather than reading it as a
// superseded cycle, a changed row, or an absent layer.
func TestSQLite_VisibilityCallsThatCannotRunTheirStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openVisibilitySQLite(t)
	held, err := s.GetLayerConfig(ctx, "t", "L")
	if err != nil {
		t.Fatal(err)
	}
	// A trigger that refuses every update of the row stands in for a store
	// that fails the statement after the transaction began.
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER refuse_layer_update BEFORE UPDATE ON layer_configs BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PutLayerConfigIf(ctx, held, held.VisibilityState()); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("put-if under a refusing trigger: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	fails := func(name string, err error) {
		t.Helper()
		if err == nil || errors.Is(err, ErrIngestSuperseded) || errors.Is(err, ErrVisibilityChanged) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a closed store: %v", name, err)
		}
	}
	fails("write", s.WriteLayerVisibility(ctx, "t", "L", "c", time.Now(), "abc", VisibilityWrite{}))
	fails("set", s.SetLayerVisibilityIf(ctx, "t", "L", held.VisibilityState(), held.VisibilityState()))
	fails("put-if", s.PutLayerConfigIf(ctx, held, held.VisibilityState()))
}

// closedPostgres returns a Postgres store whose database handle is closed,
// so every call that reaches the database fails without dialing one.
func closedPostgres(t *testing.T) *Postgres {
	t.Helper()
	db, err := sql.Open("postgres", "postgres://localhost/unused?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return &Postgres{db: db}
}

// Spec: §4.7.11 (Visibility of a path-bootstrapped layer), §4.6 — the
// Postgres visibility writes apply the list rule before they reach the
// database, and a database they cannot reach fails each write with its
// error rather than a superseded cycle, a changed row, or an absent layer.
func TestPostgres_VisibilityWritesWithoutADatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := closedPostgres(t)
	bad := LayerVisibility{Users: []string{"a" + layerListSeparator + "b"}}
	good := VisibilityState{Source: VisibilitySourceDeclared}
	row := LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}
	for name, err := range map[string]error{
		"write":           p.WriteLayerVisibility(ctx, "t", "L", "c", time.Now(), "abc", VisibilityWrite{Visibility: bad}),
		"set, bad next":   p.SetLayerVisibilityIf(ctx, "t", "L", good, VisibilityState{Visibility: bad}),
		"set, bad expect": p.SetLayerVisibilityIf(ctx, "t", "L", VisibilityState{Visibility: bad}, good),
		"record write":    p.WriteLayerAttestation(ctx, "t", "L", "c", AttestationWrite{Visibility: &VisibilityWrite{Visibility: bad}}),
	} {
		if !errors.Is(err, ErrLayerListEntry) {
			t.Errorf("%s: %v, want ErrLayerListEntry", name, err)
		}
	}
	for name, err := range map[string]error{
		"write":        p.WriteLayerVisibility(ctx, "t", "L", "c", time.Now(), "abc", VisibilityWrite{}),
		"set":          p.SetLayerVisibilityIf(ctx, "t", "L", good, good),
		"put-if":       p.PutLayerConfigIf(ctx, row, good),
		"keeping put":  p.PutLayerConfigKeepingVisibility(ctx, row),
		"record write": p.WriteLayerAttestation(ctx, "t", "L", "c", AttestationWrite{Visibility: &VisibilityWrite{}}),
	} {
		if err == nil || errors.Is(err, ErrIngestSuperseded) || errors.Is(err, ErrVisibilityChanged) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s without a database: %v", name, err)
		}
	}
}
