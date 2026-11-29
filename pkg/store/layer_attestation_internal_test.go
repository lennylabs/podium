package store

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §4.7.11 (Reported strings) — the details column keeps <, >, and & as
// written, so a bounded details object is not lengthened by HTML escaping,
// and it decodes back to the same values.
func TestAttestationDetailsColumn_NoHTMLEscaping(t *testing.T) {
	t.Parallel()
	col, err := attestationDetailsColumn(map[string]any{"file": "<a&b>"})
	if err != nil || col != `{"file":"<a&b>"}` || strings.Contains(col, `\u003c`) {
		t.Fatalf("column %q, err %v", col, err)
	}
	if d, err := parseAttestationDetails(col); err != nil || d["file"] != "<a&b>" {
		t.Fatalf("decoded %v, err %v", d, err)
	}
}

// Spec: §4.7.11 (Attestation record) — details that do not encode fail the
// memory record write, a details column that does not decode fails the
// layer read, and a migrated layer whose lists break the list rule is
// refused before the copy rule runs.
func TestAttestationDetails_EncodeAndDecodeFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if _, err := attestationDetailsColumn(map[string]any{"n": math.NaN()}); err == nil {
		t.Fatal("NaN details encoded")
	}
	if _, err := parseAttestationDetails("not json"); err == nil {
		t.Fatal("a column that is not JSON decoded")
	}
	m := NewMemory()
	if err := m.WriteLayerAttestation(ctx, "t", "L", "c", AttestationWrite{Details: map[string]any{"n": math.NaN()}}); err == nil || errors.Is(err, ErrIngestSuperseded) {
		t.Fatalf("memory write of NaN details: %v", err)
	}
	if _, err := m.MigrateLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L", Groups: []string{"a" + layerListSeparator + "b"}}); !errors.Is(err, ErrLayerListEntry) {
		t.Fatalf("migrate with a bad group: %v", err)
	}

	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE layer_configs SET attestation_details = 'not json'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetLayerConfig(ctx, "t", "L"); err == nil || !strings.Contains(err.Error(), "decode attestation details") {
		t.Fatalf("read of an undecodable details column: %v", err)
	}
	if _, _, _, err := s.ClaimLayerIngestWithReset(ctx, "t", "L", "c", ""); err == nil || !strings.Contains(err.Error(), "decode attestation details") {
		t.Fatalf("claim over an undecodable details column: %v", err)
	}
	if err := s.WriteLayerAttestation(ctx, "t", "L", "c", AttestationWrite{Details: map[string]any{"n": math.NaN()}}); err == nil || errors.Is(err, ErrIngestSuperseded) {
		t.Fatalf("SQLite write of NaN details: %v", err)
	}
	if _, err := s.MigrateLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L", Groups: []string{"a" + layerListSeparator + "b"}}); !errors.Is(err, ErrLayerListEntry) {
		t.Fatalf("SQLite migrate with a bad group: %v", err)
	}
}

// Spec: §4.7.11 (Attestation record) — a record write, a claim with a mark
// reset, and a migration each return the error of a store that cannot run
// the statement, rather than reading it as a superseded or absent layer.
func TestSQLite_AttestationCallsOnAClosedStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteLayerAttestation(ctx, "t", "L", "c", AttestationWrite{}); err == nil || errors.Is(err, ErrIngestSuperseded) {
		t.Errorf("write: %v", err)
	}
	if _, _, _, err := s.ClaimLayerIngestWithReset(ctx, "t", "L", "c", ""); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("claim: %v", err)
	}
	if _, err := s.MigrateLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L"}); err == nil {
		t.Error("migrate on a closed store succeeded")
	}
}
