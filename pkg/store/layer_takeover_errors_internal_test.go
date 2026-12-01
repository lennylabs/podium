package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// openTakeoverSQLite opens a SQLite store in tenant t with an admin-defined
// layer org and a user-defined layer u.
func openTakeoverSQLite(t *testing.T) *SQLite {
	t.Helper()
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateTenant(ctx, Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for _, cfg := range []LayerConfig{
		{TenantID: "t", ID: "org", SourceType: "local"},
		{TenantID: "t", ID: "u", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}},
	} {
		if err := s.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
	}
	return s
}

// Spec: §4.6 (Collisions) — a takeover round that cannot read the class of
// the layer holding the refused version fails the takeover rather than
// guessing the class.
func TestTakeAndPlace_HolderClassReadFails(t *testing.T) {
	ctx := context.Background()
	s := openTakeoverSQLite(t)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	put := ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Layer: "org", ContentHash: "sha256:org"}
	_, err = takeAndPlace(ctx, tx, sqliteTakeSQL, "t", "x", &put, func() error {
		if _, err := tx.ExecContext(ctx, `DROP TABLE layer_configs`); err != nil {
			return err
		}
		return ErrImmutableViolation
	})
	if err == nil || errors.Is(err, ErrImmutableViolation) {
		t.Errorf("err = %v, want the failed read of the holder's class", err)
	}
}

// brokenQueryRow runs every statement on tx but answers every single-row
// query with a statement SQLite cannot prepare.
type brokenQueryRow struct{ *sql.Tx }

func (b brokenQueryRow) QueryRowContext(ctx context.Context, _ string, _ ...any) *sql.Row {
	return b.Tx.QueryRowContext(ctx, `SELECT no_such_column FROM manifests`)
}

// Spec: §4.7 — the put the takeover shares with PutManifest returns the
// error of a restore it cannot write and of a holder it cannot read, rather
// than classifying a key it did not read.
func TestSQLitePlaceManifest_StatementErrors(t *testing.T) {
	ctx := context.Background()
	held := ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Layer: "u", ContentHash: "sha256:u"}
	t.Run("restore", func(t *testing.T) {
		s := openTakeoverSQLite(t)
		if err := s.PutManifest(ctx, held); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
		// A tombstoned row of the same layer and hash is what a put restores.
		if err := s.SoftDeleteArtifacts(ctx, "t", "u", []string{"x"}, time.Now(), ""); err != nil {
			t.Fatalf("SoftDeleteArtifacts: %v", err)
		}
		if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER refuse_update BEFORE UPDATE ON manifests BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
			t.Fatalf("CREATE TRIGGER: %v", err)
		}
		if err := s.PutManifest(ctx, held); err == nil || errors.Is(err, ErrImmutableViolation) {
			t.Errorf("err = %v, want the refused restore", err)
		}
	})
	t.Run("holder read", func(t *testing.T) {
		s := openTakeoverSQLite(t)
		if err := s.PutManifest(ctx, held); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := sqlitePlaceManifest(ctx, brokenQueryRow{tx}, held, nil); err == nil || errors.Is(err, ErrImmutableViolation) {
			t.Errorf("err = %v, want the failed read of the holder", err)
		}
	})
}
