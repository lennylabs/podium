package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScaleLayerOrders_StoreFailures pins that a rescale whose transaction
// cannot begin, or whose record claim fails, reports the error, multiplies
// nothing, and reports that it did not run.
//
// Spec: §7.3.1 (Declared layers)
func TestScaleLayerOrders_StoreFailures(t *testing.T) {
	ctx := context.Background()
	var got []string
	note := func(name string, s Store) {
		_, ran, err := s.ScaleLayerOrders(ctx)
		got = append(got, fmt.Sprintf("%s ran=%v err=%v", name, ran, err != nil))
	}
	closed, err := OpenSQLite(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	note("sqlite-closed", closed)
	noTable, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = noTable.Close() })
	if _, err := noTable.db.ExecContext(ctx, `DROP TABLE data_migrations`); err != nil {
		t.Fatal(err)
	}
	note("sqlite-claim", noTable)
	if p, conn := postgresIfConfigured(t); p != nil {
		if err := p.SetDataMigrationApplied(ctx, DataMigrationLayerOrderScale, false); err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE OR REPLACE FUNCTION public.fail_scale_claim() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'transient store failure'; END $$`,
			`CREATE TRIGGER fail_scale_claim BEFORE INSERT ON public.data_migrations
				FOR EACH ROW WHEN (NEW.name = 'layer-order-scale') EXECUTE FUNCTION public.fail_scale_claim()`,
		} {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			_, _ = conn.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS fail_scale_claim ON public.data_migrations`)
			_, _ = conn.ExecContext(context.Background(), `DROP FUNCTION IF EXISTS public.fail_scale_claim()`)
		})
		note("postgres-claim", p)
		closedPG, err := OpenPostgres(os.Getenv("PODIUM_POSTGRES_DSN"))
		if err != nil {
			t.Fatal(err)
		}
		_ = closedPG.Close()
		note("postgres-closed", closedPG)
	}
	for _, line := range got {
		if !strings.HasSuffix(line, "ran=false err=true") {
			t.Errorf("rescale store failures: %q, want each ran=false err=true", got)
			break
		}
	}
}

// postgresIfConfigured opens a Postgres store and a tenant connection on it
// when PODIUM_POSTGRES_DSN is set, and returns nil otherwise.
func postgresIfConfigured(t *testing.T) (*Postgres, *sql.Conn) {
	t.Helper()
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return nil, nil
	}
	return openPostgresOrg(t, "order-scale-failures")
}
