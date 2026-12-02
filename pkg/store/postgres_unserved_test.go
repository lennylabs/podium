package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// pgForUnserved opens a Postgres store on a database of its own, or skips.
func pgForUnserved(t *testing.T) (*Postgres, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	p := freshPostgresDatabase(t, dsn)
	return p, p.db
}

// TestPostgres_PassAndPurgeSkipAHalfMadeSchema is the reviewer's case: a
// schema another process has created without its tables yet, as an earlier
// release's provisioning leaves it between statements, is skipped by the
// pass and by the purge, which still reach the other schemas.
//
// Spec: §8.4
func TestPostgres_PassAndPurgeSkipAHalfMadeSchema(t *testing.T) {
	ctx := context.Background()
	p, db := pgForUnserved(t)
	if err := p.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := p.PutManifest(ctx, ManifestRecord{TenantID: "t", ArtifactID: "gone/a", Version: "1.0.0", ContentHash: "h", Type: "skill", Layer: "gone"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE SCHEMA org_newtenant`); err != nil {
		t.Fatal(err)
	}
	n, passErr := p.TombstoneUnservedRows(ctx, UnservedManifestRows, time.Now())
	_, purgeErr := purgeExpiredForTest(ctx, p, time.Now().Add(time.Hour))
	_, getErr := p.GetManifest(ctx, "t", "gone", "gone/a", "1.0.0")
	got := fmt.Sprintf("pass=%v %+v purge=%v hidden=%v", passErr, n, purgeErr, getErr != nil)
	if got != "pass=<nil> {OnUnregisteredLayer:0 WithoutLayer:1} purge=<nil> hidden=true" {
		t.Errorf("pass and purge over a half-made schema: %s", got)
	}
}

// TestPostgres_PassFailureInOneSchemaLeavesTheOthers pins that a pass that
// fails in one tenant's schema still applies the rules in the others and
// reports the failing schema.
//
// Spec: §8.4
func TestPostgres_PassFailureInOneSchemaLeavesTheOthers(t *testing.T) {
	ctx := context.Background()
	p, _ := pgForUnserved(t)
	for _, tenant := range []string{"a", "b"} {
		if err := p.CreateTenant(ctx, Tenant{ID: tenant, Name: tenant}); err != nil {
			t.Fatal(err)
		}
		if err := p.PutManifest(ctx, ManifestRecord{TenantID: tenant, ArtifactID: "gone/a", Version: "1.0.0", ContentHash: "h", Type: "skill", Layer: "gone"}); err != nil {
			t.Fatal(err)
		}
	}
	conn, release, err := p.org(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := conn.ExecContext(ctx, `ALTER TABLE manifests RENAME COLUMN deleted_at TO gone`); err != nil {
		t.Fatal(err)
	}
	ident, _ := orgSchemaIdent("b")
	n, passErr := p.TombstoneUnservedRows(ctx, UnservedManifestRows, time.Now())
	_, getErr := p.GetManifest(ctx, "a", "gone", "gone/a", "1.0.0")
	got := fmt.Sprintf("counts=%+v names-b=%v a-hidden=%v", n, passErr != nil && strings.Contains(passErr.Error(), ident), getErr != nil)
	if got != "counts={OnUnregisteredLayer:0 WithoutLayer:1} names-b=true a-hidden=true" {
		t.Errorf("pass with one failing schema: %s (%v)", got, passErr)
	}
}

// TestPostgres_ConcurrentProvisioning pins that two stores provisioning one
// new tenant at once both succeed and leave its tables in place.
//
// Spec: §8.4
func TestPostgres_ConcurrentProvisioning(t *testing.T) {
	ctx := context.Background()
	p, _ := pgForUnserved(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, s := range []*Postgres{p, {db: p.db, provisioned: map[string]bool{}}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.ensureOrg(ctx, "fresh")
		}()
	}
	wg.Wait()
	ident, _ := orgSchemaIdent("fresh")
	ok, holdErr := pgSchemaHolds(ctx, p.db, ident, "layer_configs", "manifests", "dependencies")
	if errs[0] != nil || errs[1] != nil || !ok || holdErr != nil {
		t.Errorf("concurrent provisioning: %v %v holds=%v (%v)", errs[0], errs[1], ok, holdErr)
	}
}

// TestPostgres_PassWaitsForARegistration is the reviewer's case, with the
// registration on its own goroutine so the per-tenant lock can order it: a
// pass statement held back by a row lock, a registration of the unregistered
// layer b, and b's first ingest restoring its version. The registration
// waits for the pass, so the pass tombstones the row under b's earlier
// registration and the ingest then serves it again.
//
// Spec: §8.4
func TestPostgres_PassWaitsForARegistration(t *testing.T) {
	ctx := context.Background()
	p, db := pgForUnserved(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}))
	for _, l := range []string{"a", "b"} {
		must(p.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: l, SourceType: "local", LocalPath: "/" + l}))
	}
	rec := func(id, layer string) ManifestRecord {
		return ManifestRecord{TenantID: "t", ArtifactID: id, Version: "1.0.0", ContentHash: "h-" + id, Type: "skill", Layer: layer}
	}
	must(p.PutManifest(ctx, rec("x", "a")))
	must(p.PutManifest(ctx, rec("r", "b")))
	must(p.DeleteLayerConfig(ctx, "t", "a"))
	must(p.DeleteLayerConfig(ctx, "t", "b"))
	ident, _ := orgSchemaIdent("t")
	for _, id := range []string{"x", "r"} {
		_, err := db.ExecContext(ctx, `UPDATE `+ident+`.manifests SET deleted_at = NULL WHERE artifact_id = $1`, id)
		must(err)
	}
	tx1, err := db.BeginTx(ctx, nil)
	must(err)
	_, err = tx1.ExecContext(ctx, `SELECT 1 FROM `+ident+`.manifests WHERE artifact_id = 'x' FOR UPDATE`)
	must(err)
	passDone := make(chan error, 1)
	go func() {
		_, err := p.TombstoneUnservedRows(ctx, UnservedManifestRows, time.Now())
		passDone <- err
	}()
	time.Sleep(300 * time.Millisecond)
	regDone := make(chan error, 1)
	go func() {
		if err := p.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "b", SourceType: "local", LocalPath: "/b2"}); err != nil {
			regDone <- err
			return
		}
		if _, _, err := p.ClaimLayerIngest(ctx, "t", "b", "c1"); err != nil {
			regDone <- err
			return
		}
		regDone <- p.PutManifestClaimed(ctx, rec("r", "b"), "c1")
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-regDone:
		t.Fatalf("the registration finished while the pass held the tenant lock: %v", err)
	default:
	}
	must(tx1.Commit())
	must(<-passDone)
	must(<-regDone)
	if _, err := p.GetManifest(ctx, "t", "b", "r", "1.0.0"); err != nil {
		t.Errorf("b's version after its re-registration and first ingest: %v", err)
	}
}
