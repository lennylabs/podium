package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLegacyEdges_StoreFailures pins that the legacy edge reads and the
// rebuild return the failure of their transaction or statement: a closed
// store fails each, and a store whose manifests table is gone fails the
// rebuild's delete, which reads it, and changes nothing.
//
// Spec: §8.4
func TestLegacyEdges_StoreFailures(t *testing.T) {
	ctx := context.Background()
	edges := []VersionEdge{{Version: "1.0.0", Edge: DependencyEdge{From: "a", To: "b", Kind: "delegates_to", Layer: "L"}}}
	var got []string
	note := func(name string, s Store) {
		_, hasErr := s.HasLegacyEdges(ctx, "t")
		_, rebuildErr := s.RebuildLegacyEdges(ctx, "t", edges)
		got = append(got, fmt.Sprintf("%s has=%v rebuild=%v", name, hasErr != nil, rebuildErr != nil))
	}
	closed, err := OpenSQLite(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	note("sqlite-closed", closed)
	noManifests, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = noManifests.Close() })
	if _, err := noManifests.db.ExecContext(ctx, `DROP TABLE manifests`); err != nil {
		t.Fatal(err)
	}
	note("sqlite-no-manifests", noManifests)
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		p := freshPostgresDatabase(t, dsn)
		if err := p.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}); err != nil {
			t.Fatal(err)
		}
		conn, release, err := p.org(ctx, "t")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `ALTER TABLE manifests RENAME COLUMN layer TO gone`); err != nil {
			t.Fatal(err)
		}
		release()
		note("postgres-no-layer-column", p)
		_ = p.Close()
		note("postgres-closed", p)
	}
	for _, line := range got {
		if !strings.HasSuffix(line, "has=true rebuild=true") {
			t.Errorf("legacy edge store failures: %q", got)
			break
		}
	}
}

// TestRebuildLegacyEdges_InsertFailure pins that a rebuild whose insert of a
// derived edge fails rolls back its delete of the legacy edges.
//
// Spec: §8.4
func TestRebuildLegacyEdges_InsertFailure(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateTenant(ctx, Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDependency(ctx, "t", DependencyEdge{From: "a", To: "b", Kind: "delegates_to"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE TRIGGER fail_rebuild BEFORE INSERT ON dependencies
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PutManifest(ctx, ManifestRecord{TenantID: "t", ArtifactID: "a", Version: "1.0.0", ContentHash: "h", Layer: "L"}); err != nil {
		t.Fatal(err)
	}
	_, rebuildErr := s.RebuildLegacyEdges(ctx, "t", []VersionEdge{{Version: "1.0.0", Edge: DependencyEdge{From: "a", To: "b", Kind: "delegates_to", Layer: "L"}}})
	has, err := s.HasLegacyEdges(ctx, "t")
	if rebuildErr == nil || err != nil || !has {
		t.Errorf("failed rebuild: err=%v legacy edges kept=%v (%v)", rebuildErr, has, err)
	}
}
