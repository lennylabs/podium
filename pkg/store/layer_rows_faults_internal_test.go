package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// layerRowFaultCase runs the layer-row writes against a store whose
// statements fail, as a dropped table makes them, and reports which ones
// returned an error.
type layerRowFaultCase struct {
	got []string
}

func (c *layerRowFaultCase) note(op string, err error) {
	c.got = append(c.got, fmt.Sprintf("%s=%v", op, err != nil && !errors.Is(err, ErrIngestSuperseded)))
}

// runLayerRowFaults drops the table each scenario names in the store's
// schema through exec, then runs the writes that reach it, and returns what
// each reported. fresh returns a new store with tenant t and a live layer L
// that holds claim c1.
func runLayerRowFaults(t *testing.T, fresh func(t *testing.T) (Store, func(string) error)) string {
	t.Helper()
	ctx := context.Background()
	at := time.Now()
	c := &layerRowFaultCase{}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	s, _ := fresh(t)
	c.note("put-layer-cancelled", s.PutLayerConfig(cancelled, LayerConfig{TenantID: "t", ID: "N", SourceType: "local", LocalPath: "/n"}))
	c.note("put-dependency-cancelled", s.PutDependency(cancelled, "t", DependencyEdge{From: "a", To: "b", Kind: "delegates_to", Layer: "L"}, "c1"))
	c.note("put-claimed-cancelled", s.PutManifestClaimed(cancelled, ManifestRecord{TenantID: "t", ArtifactID: "a", Version: "1", ContentHash: "h", Layer: "L"}, "c1"))
	_, err := s.TombstoneUnservedRows(cancelled, UnservedManifestRows, at)
	c.note("unserved-cancelled", err)
	c.note("delete-cancelled", s.DeleteLayerConfig(cancelled, "t", "L"))
	c.note("put-domain-cancelled", s.PutDomain(cancelled, DomainRecord{TenantID: "t", Layer: "L", Path: "p", Raw: []byte("x")}, "c1"))
	c.note("remove-domains-cancelled", s.SoftDeleteDomains(cancelled, "t", "L", []string{"p"}, at, "c1"))

	// Without the dependencies table, every write over the layer's rows that
	// reaches it fails.
	s, drop := fresh(t)
	if err := drop("dependencies"); err != nil {
		t.Fatal(err)
	}
	c.note("put-dependency", s.PutDependency(ctx, "t", DependencyEdge{From: "a", To: "b", Kind: "delegates_to", Layer: "L"}, "c1"))
	c.note("register-new", s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "N", SourceType: "local", LocalPath: "/n"}))
	c.note("delete", s.DeleteLayerConfig(ctx, "t", "L"))
	c.note("restore", s.RestoreLayerConfig(ctx, "t", "L"))
	_, err = purgeExpiredForTest(ctx, s, at.Add(time.Hour))
	c.note("purge", err)
	_, err = s.DependentsOf(ctx, "t", "b")
	c.note("dependents", err)
	_, err = s.DependencySources(ctx, "t", []string{"b"})
	c.note("in-degree", err)

	// Without the manifests table, a claimed put fails after its claim check,
	// and the pass fails at its first statement.
	s, drop = fresh(t)
	if err := drop("manifests"); err != nil {
		t.Fatal(err)
	}
	c.note("put-claimed", s.PutManifestClaimed(ctx, ManifestRecord{TenantID: "t", ArtifactID: "a", Version: "1", ContentHash: "h", Layer: "L"}, "c1"))
	_, err = s.TombstoneUnservedRows(ctx, UnservedManifestRows, at)
	c.note("unserved", err)
	_, err = s.TombstoneUnservedRows(ctx, UnservedRows("other"), at)
	c.note("unserved-unknown", err)

	// Without the domains table, a claimed DOMAIN.md put fails after its
	// claim check, and so do a removal and a read.
	s, drop = fresh(t)
	if err := drop("domains"); err != nil {
		t.Fatal(err)
	}
	c.note("put-domain", s.PutDomain(ctx, DomainRecord{TenantID: "t", Layer: "L", Path: "p", Raw: []byte("x")}, "c1"))
	c.note("put-domain-unclaimed", s.PutDomain(ctx, DomainRecord{TenantID: "t", Layer: "L", Path: "p", Raw: []byte("x")}, ""))
	c.note("remove-domains", s.SoftDeleteDomains(ctx, "t", "L", []string{"p"}, at, "c1"))
	_, err = s.ListDomains(ctx, "t")
	c.note("list-domains", err)
	_, err = s.TombstoneUnservedRows(ctx, UnservedDomainRows, at)
	c.note("unserved-domains", err)

	// Without the layer table, a registration cannot read the row it would
	// replace, and the purge of a layer's rows cannot name its layers.
	s, drop = fresh(t)
	if err := drop("layer_configs"); err != nil {
		t.Fatal(err)
	}
	c.note("register-read", s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "N", SourceType: "local", LocalPath: "/n"}))
	_, err = purgeExpiredForTest(ctx, s, at.Add(time.Hour))
	c.note("purge-layers", err)
	return strings.Join(c.got, "\n")
}

// layerRowFaultsWant is what every backend reports: each write fails.
var layerRowFaultsWant = strings.Join([]string{
	"put-layer-cancelled=true", "put-dependency-cancelled=true", "put-claimed-cancelled=true",
	"unserved-cancelled=true", "delete-cancelled=true", "put-domain-cancelled=true", "remove-domains-cancelled=true",
	"put-dependency=true", "register-new=true", "delete=true", "restore=true", "purge=true",
	"dependents=true", "in-degree=true",
	"put-claimed=true", "unserved=true", "unserved-unknown=true",
	"put-domain=true", "put-domain-unclaimed=true", "remove-domains=true", "list-domains=true", "unserved-domains=true",
	"register-read=true", "purge-layers=true",
}, "\n")

// faultFixture stores tenant t and the live layer L holding claim c1.
func faultFixture(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	if err := s.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClaimLayerIngest(ctx, "t", "L", "c1"); err != nil {
		t.Fatal(err)
	}
}

// TestLayerRows_StoreFailuresSurface pins that the SQLite layer-row writes
// return a failure of their transaction or of a statement rather than report
// success: a cancelled context fails the transaction's start, and a missing
// table fails the statement that needs it.
//
// Spec: §8.4
func TestLayerRows_StoreFailuresSurface(t *testing.T) {
	got := runLayerRowFaults(t, func(t *testing.T) (Store, func(string) error) {
		s, err := OpenSQLite(t.TempDir() + "/podium.db")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		faultFixture(t, s)
		return s, func(table string) error {
			_, err := s.db.ExecContext(context.Background(), `DROP TABLE `+table)
			return err
		}
	})
	if got != layerRowFaultsWant {
		t.Errorf("SQLite store failures:\n%s\nwant:\n%s", got, layerRowFaultsWant)
	}
}

// TestLayerRows_StoreFailuresSurfacePostgres runs the same failures on
// Postgres, each in a database of its own, so a dropped table reaches no
// other test's schema. It skips without PODIUM_POSTGRES_DSN or without the
// right to create a database.
//
// Spec: §8.4
func TestLayerRows_StoreFailuresSurfacePostgres(t *testing.T) {
	dsn := os.Getenv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset; skipping the Postgres failure check")
	}
	got := runLayerRowFaults(t, func(t *testing.T) (Store, func(string) error) {
		p := freshPostgresDatabase(t, dsn)
		faultFixture(t, p)
		return p, func(table string) error {
			conn, release, err := p.org(context.Background(), "t")
			if err != nil {
				return err
			}
			defer release()
			// The table stays, so the pass and the purge, which skip a
			// schema that lacks one of their tables, reach it and fail. A
			// subquery over layer_configs would resolve tenant_id to the
			// outer row, so that table loses deleted_at instead.
			column := "tenant_id"
			if table == "layer_configs" {
				column = "deleted_at"
			}
			_, err = conn.ExecContext(context.Background(), `ALTER TABLE `+table+` RENAME COLUMN `+column+` TO gone`)
			return err
		}
	})
	if got != layerRowFaultsWant {
		t.Errorf("Postgres store failures:\n%s\nwant:\n%s", got, layerRowFaultsWant)
	}
}

// freshPostgresDatabase creates a database of its own on the server dsn
// names and opens the store on it, dropping the database on cleanup.
func freshPostgresDatabase(t *testing.T, dsn string) *Postgres {
	t.Helper()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	name := fmt.Sprintf("podium_faults_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Skipf("create a database for the failure check: %v", err)
	}
	slash := strings.LastIndex(dsn, "/")
	rest := ""
	if q := strings.Index(dsn[slash:], "?"); q >= 0 {
		rest = dsn[slash+q:]
	}
	p, err := OpenPostgres(dsn[:slash+1] + name + rest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Close()
		if a, err := sql.Open("postgres", dsn); err == nil {
			_, _ = a.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
			_ = a.Close()
		}
	})
	return p
}
