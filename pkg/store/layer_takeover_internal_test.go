package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Spec: §4.6 (Collisions) — each statement of the takeover runs in the
// transaction that stores the version, so a statement that fails fails the
// takeover and leaves the user-defined row in place. Dropping one table makes
// the statement that reaches it fail.
func TestTakeArtifact_StatementFailureChangesNothing(t *testing.T) {
	ctx := context.Background()
	for _, table := range []string{
		"layer_configs", "dependencies", "semantic_overlap_records", "semantic_overlap_computations",
		"vector_pending", "artifact_attestations",
	} {
		t.Run(table, func(t *testing.T) {
			s, err := OpenSQLite(filepath.Join(t.TempDir(), "p.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = s.Close() })
			if err := s.CreateTenant(ctx, Tenant{ID: "t"}); err != nil {
				t.Fatalf("CreateTenant: %v", err)
			}
			if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "bob", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}}); err != nil {
				t.Fatalf("PutLayerConfig: %v", err)
			}
			if err := s.PutManifest(ctx, ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Layer: "bob", ContentHash: "sha256:bob"}); err != nil {
				t.Fatalf("PutManifest: %v", err)
			}
			if _, err := s.db.ExecContext(ctx, `DROP TABLE `+table); err != nil {
				t.Fatalf("drop %s: %v", table, err)
			}
			put := ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "2.0.0", Layer: "org", ContentHash: "sha256:org"}
			if _, err := s.TakeArtifact(ctx, "t", "x", &put, nil, LayerClaim{}); err == nil {
				t.Fatalf("takeover without %s: got nil, want an error", table)
			}
			// The rows are read directly: the served read joins the layer
			// table, which one case drops (§8.4).
			var layers string
			if err := s.db.QueryRowContext(ctx, `SELECT group_concat(version || '@' || layer) FROM manifests
				WHERE tenant_id = 't' AND artifact_id = 'x' AND deleted_at IS NULL`).Scan(&layers); err != nil || layers != "1.0.0@bob" {
				t.Errorf("rows of x after a failed takeover = %q, %v; want bob's row alone", layers, err)
			}
		})
	}
}
