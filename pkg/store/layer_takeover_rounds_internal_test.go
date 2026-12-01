package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// Spec: §4.6 (Collisions) — when a user-defined layer's put of the placed
// version lands between a round's deletion and its insert, the next round
// takes that row and stores the version. A refusal by a row of a layer that
// is not user-defined, and a refusal that outlasts the bounded rounds, are
// returned. The test drives the rounds on SQLite, where a real put cannot land
// inside the transaction, by storing the racing row from the place step.
func TestTakeAndPlace_Rounds(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		racer      string // layer of the row stored before each refused put
		races      int    // how many rounds see a racing row
		wantErr    bool
		wantHolder string
	}{
		{name: "user row taken in the next round", racer: "u", races: 1, wantHolder: "org"},
		{name: "admin row refuses", racer: "fin", races: 1, wantErr: true, wantHolder: "fin"},
		{name: "rounds run out", racer: "u", races: takeAttempts, wantErr: true, wantHolder: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				{TenantID: "t", ID: "fin", SourceType: "local"},
				{TenantID: "t", ID: "u", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}},
			} {
				if err := s.PutLayerConfig(ctx, cfg); err != nil {
					t.Fatalf("PutLayerConfig: %v", err)
				}
			}
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("BeginTx: %v", err)
			}
			defer func() { _ = tx.Rollback() }()
			put := ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Layer: "org", ContentHash: "sha256:org"}
			calls := 0
			_, err = takeAndPlace(ctx, tx, sqliteTakeSQL, "t", "x", &put, func() error {
				calls++
				if calls <= tc.races {
					racing := ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Layer: tc.racer, ContentHash: "sha256:" + tc.racer}
					if err := sqlitePlaceManifest(ctx, tx, racing, nil); err != nil {
						return err
					}
				}
				return sqlitePlaceManifest(ctx, tx, put, nil)
			})
			if tc.wantErr != (err != nil) || (err != nil && !errors.Is(err, ErrImmutableViolation)) {
				t.Fatalf("err = %v, want an immutability refusal: %v", err, tc.wantErr)
			}
			var holder string
			if err := tx.QueryRowContext(ctx, `SELECT layer FROM manifests WHERE tenant_id = 't' AND artifact_id = 'x' AND version = '1.0.0'`).Scan(&holder); err != nil {
				holder = ""
			}
			if tc.wantHolder != "" && holder != tc.wantHolder {
				t.Errorf("holder = %q, want %q", holder, tc.wantHolder)
			}
		})
	}
}
