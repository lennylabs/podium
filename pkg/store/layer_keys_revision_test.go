package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// guardedWritesAfterKeyMigration drives the guarded layer writes over a
// store that the key migrations rewrote: each layer row of the earlier
// release reads with revision zero, a write built from the row it read
// applies once and increments the revision, and a write, a reorder, or a
// registration built from the row read before it writes nothing and
// returns ErrLayerChanged. The layer's own copy of an artifact version that
// another layer holds stores under its per-layer key afterwards as before.
func guardedWritesAfterKeyMigration(t *testing.T, s Store, tenant string) string {
	t.Helper()
	ctx := context.Background()
	read, err := s.GetLayerConfig(ctx, tenant, "team-finance")
	if err != nil {
		t.Fatal(err)
	}
	next := read
	next.Ref = "release"
	first := s.PutLayerConfigKeepingVisibility(ctx, next)
	fresh, err := s.GetLayerConfig(ctx, tenant, "team-finance")
	if err != nil {
		t.Fatal(err)
	}
	stale := read
	stale.Ref = "stale"
	again := s.PutLayerConfigKeepingVisibility(ctx, stale)
	_, reorder := s.ReorderLayerConfigs(ctx, tenant, []LayerOrderWrite{{ID: "team-finance", Order: 99, CreatedAt: read.CreatedAt, Revision: read.Revision}})
	_, register := s.RegisterLayerConfig(ctx, stale, &read, false)
	held, err := s.GetLayerConfig(ctx, tenant, "team-finance")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListLayerManifests(ctx, tenant, "org-defaults", false)
	if err != nil || len(rows) == 0 {
		t.Fatalf("org-defaults rows: %v %v", rows, err)
	}
	copyOf := rows[0]
	copyOf.Layer = "team-finance"
	stored := s.PutManifest(ctx, copyOf)
	return fmt.Sprintf("read=%d first=%v fresh=%d stale write=%v reorder=%v register=%v held=%s/%d/%d copy=%v",
		read.Revision, first, fresh.Revision, errors.Is(again, ErrLayerChanged), errors.Is(reorder, ErrLayerChanged),
		errors.Is(register, ErrLayerChanged), held.Ref, held.Order, held.Revision, stored)
}

const wantGuardedAfterMigration = "read=0 first=<nil> fresh=1 stale write=true reorder=true register=true held=release/3/1 copy=<nil>"

// Spec: §7.3.1 (Concurrent writes of a layer), §13.4 (Key migrations), §4.6
// (Same-ID copies) — on a SQLite store that v0.7.0 wrote and the key
// migrations rewrote, the guarded layer writes apply only to the revision
// they read, and a layer still stores its own copy of a version another
// layer holds.
func TestLayerKeys_SQLiteGuardedWritesAfterMigration(t *testing.T) {
	s, err := OpenSQLite(loadSQLiteDump(t, "sqlite-0.7.0.sql"))
	if err != nil {
		t.Fatalf("open the 0.7.0 store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.MigrateKeys(context.Background(), true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	if got := guardedWritesAfterKeyMigration(t, s, legacyTenant); got != wantGuardedAfterMigration {
		t.Errorf("guarded writes after the migration:\n%s\nwant:\n%s", got, wantGuardedAfterMigration)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer), §13.4 (Key migrations), §4.6
// (Same-ID copies) — the Postgres form of the SQLite case above.
func TestLayerKeys_PostgresGuardedWritesAfterMigration(t *testing.T) {
	p := openPG(t, pgDatabase(t, "postgres-0.7.0.sql"))
	if _, err := p.MigrateKeys(context.Background(), true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	if got := guardedWritesAfterKeyMigration(t, p, legacyTenant); got != wantGuardedAfterMigration {
		t.Errorf("guarded writes after the migration:\n%s\nwant:\n%s", got, wantGuardedAfterMigration)
	}
}
