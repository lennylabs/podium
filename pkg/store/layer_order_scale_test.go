package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// scaleOutcome reads the record of the rescale and the stored order of each
// named layer of tenant.
func scaleOutcome(t *testing.T, s Store, tenant string, ids ...string) string {
	t.Helper()
	ctx := context.Background()
	applied, err := s.DataMigrationApplied(ctx, DataMigrationLayerOrderScale)
	if err != nil {
		t.Fatal(err)
	}
	parts := []string{fmt.Sprintf("applied=%v", applied)}
	for _, id := range ids {
		cfg, err := s.GetLayerConfig(ctx, tenant, id)
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, fmt.Sprintf("%s@%d", id, cfg.Order))
	}
	return strings.Join(parts, " ")
}

// TestSQLite_ScaleLayerOrdersFailurePartway fails the rescale at its second
// layer with a trigger: the transaction rolls back the record and the first
// layer's order with it, so the next pass multiplies every order once.
//
// Spec: §7.3.1 (Declared layers)
func TestSQLite_ScaleLayerOrdersFailurePartway(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateTenant(ctx, Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"a-team", "b-team"} {
		if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/x", Order: (i + 1) * 10}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE TRIGGER fail_scale BEFORE UPDATE OF ord ON layer_configs WHEN NEW.id = 'b-team'
		BEGIN SELECT RAISE(ABORT, 'transient store failure'); END`); err != nil {
		t.Fatal(err)
	}
	_, ran, err := s.ScaleLayerOrders(ctx)
	got := []string{fmt.Sprintf("failed ran=%v err=%v %s", ran, err != nil, scaleOutcome(t, s, "t", "a-team", "b-team"))}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER fail_scale`); err != nil {
		t.Fatal(err)
	}
	n, ran, err := s.ScaleLayerOrders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, fmt.Sprintf("retried n=%d ran=%v %s", n, ran, scaleOutcome(t, s, "t", "a-team", "b-team")))
	want := "failed ran=false err=true applied=false a-team@10 b-team@20\nretried n=2 ran=true applied=true a-team@100 b-team@200"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("rescale that fails partway:\n%s\nwant:\n%s", s, want)
	}
}

// TestPostgres_ScaleLayerOrdersFailurePartway fails the rescale in the
// second tenant's schema: the one transaction rolls back the record and the
// first schema's orders with it, and the next pass multiplies each once.
//
// Spec: §7.3.1 (Declared layers)
func TestPostgres_ScaleLayerOrdersFailurePartway(t *testing.T) {
	ctx := context.Background()
	tenants := []string{"order-scale-a", "order-scale-b"}
	var p *Postgres
	var last *sql.Conn
	for i, tenant := range tenants {
		pi, conn := openPostgresOrg(t, tenant)
		p, last = pi, conn
		if err := p.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: "team", SourceType: "local", LocalPath: "/x", Order: 10}); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if _, err := conn.ExecContext(ctx, `
				CREATE FUNCTION fail_scale() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'transient store failure'; END $$`); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.ExecContext(ctx, `
				CREATE TRIGGER fail_scale BEFORE UPDATE OF ord ON layer_configs
				FOR EACH ROW EXECUTE FUNCTION fail_scale()`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := p.SetDataMigrationApplied(ctx, DataMigrationLayerOrderScale, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.SetDataMigrationApplied(context.Background(), DataMigrationLayerOrderScale, false) })
	_, ran, err := p.ScaleLayerOrders(ctx)
	got := []string{fmt.Sprintf("failed ran=%v err=%v %s %s", ran, err != nil,
		scaleOutcome(t, p, tenants[0], "team"), scaleOutcome(t, p, tenants[1], "team"))}
	if _, err := last.ExecContext(ctx, `DROP TRIGGER fail_scale ON layer_configs`); err != nil {
		t.Fatal(err)
	}
	if _, ran, err = p.ScaleLayerOrders(ctx); err != nil {
		t.Fatal(err)
	}
	got = append(got, fmt.Sprintf("retried ran=%v %s %s", ran,
		scaleOutcome(t, p, tenants[0], "team"), scaleOutcome(t, p, tenants[1], "team")))
	want := "failed ran=false err=true applied=false team@10 applied=false team@10\n" +
		"retried ran=true applied=true team@100 applied=true team@100"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("rescale that fails partway:\n%s\nwant:\n%s", s, want)
	}
}
