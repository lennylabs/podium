package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pgDatabase creates a database on the server of PODIUM_POSTGRES_DSN and
// returns its DSN. With a dump, the database is a copy of a template that
// holds the SQL dump testdata/layerkeys/<dump>, which pgTemplate loads once
// per test binary; without one, it is empty. The test skips without
// PODIUM_POSTGRES_DSN. The database is dropped on cleanup.
func pgDatabase(t *testing.T, dump string) string {
	t.Helper()
	base := os.Getenv("PODIUM_POSTGRES_DSN")
	if base == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	create := ""
	if dump != "" {
		create = " TEMPLATE " + pgTemplate(t, base, dump)
	}
	name := pgCreateDatabase(t, base, create)
	t.Cleanup(func() { pgDropDatabase(base, name) })
	return pgDatabaseDSN(base, name)
}

// pgDatabaseSeq numbers the databases this binary creates, so the parallel
// fault sweeps, which create many within one clock tick, never reuse a name.
var pgDatabaseSeq atomic.Int64

// pgCreateDatabase creates a database with the CREATE DATABASE options in
// opts and returns its name. The test skips when the server refuses.
func pgCreateDatabase(t *testing.T, base, opts string) string {
	t.Helper()
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	name := fmt.Sprintf("podium_lk_%d_%d", time.Now().UnixNano(), pgDatabaseSeq.Add(1))
	if _, err := admin.Exec("CREATE DATABASE " + name + opts); err != nil {
		t.Skipf("create a database: %v", err)
	}
	return name
}

// pgDropDatabase drops the database name, ending its connections.
func pgDropDatabase(base, name string) {
	if a, err := sql.Open("postgres", base); err == nil {
		_, _ = a.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
		_ = a.Close()
	}
}

// pgDatabaseDSN returns base with its database replaced by name.
func pgDatabaseDSN(base, name string) string {
	slash := strings.LastIndex(base, "/")
	rest := ""
	if q := strings.Index(base[slash:], "?"); q >= 0 {
		rest = base[slash+q:]
	}
	return base[:slash+1] + name + rest
}

// pgTemplates holds, by dump, the template database that pgTemplate loaded
// the dump into. Copying a template is faster than running the dump, and the
// fault sweeps create one database per statement they fail.
var pgTemplates struct {
	sync.Mutex
	base  string
	names map[string]string
}

// pgTemplate returns the template database that holds dump, loading it on
// first use. No connection to the template stays open, because CREATE
// DATABASE refuses a template that has one.
func pgTemplate(t *testing.T, base, dump string) string {
	t.Helper()
	pgTemplates.Lock()
	defer pgTemplates.Unlock()
	if name, ok := pgTemplates.names[dump]; ok {
		return name
	}
	body, err := os.ReadFile(filepath.Join("testdata", "layerkeys", dump))
	if err != nil {
		t.Fatal(err)
	}
	name := pgCreateDatabase(t, base, "")
	db, err := sql.Open("postgres", pgDatabaseDSN(base, name))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(string(body))
	_ = db.Close()
	if err != nil {
		pgDropDatabase(base, name)
		t.Fatalf("load %s: %v", dump, err)
	}
	if pgTemplates.names == nil {
		pgTemplates.names = map[string]string{}
	}
	pgTemplates.base = base
	pgTemplates.names[dump] = name
	return name
}

// DropPGTemplates drops the template databases pgTemplate loaded. TestMain
// calls it after the tests, while the server of PODIUM_POSTGRES_DSN is still
// the one the templates were created on.
func DropPGTemplates() {
	pgTemplates.Lock()
	defer pgTemplates.Unlock()
	for dump, name := range pgTemplates.names {
		pgDropDatabase(pgTemplates.base, name)
		delete(pgTemplates.names, dump)
	}
}

// openPG opens the store at dsn and closes it on cleanup.
func openPG(t *testing.T, dsn string) *Postgres {
	t.Helper()
	p, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// pgForm renders the keys of the keyed tables of each org schema and of
// public, the parts that still need a change, and the key-migration records.
func pgForm(t *testing.T, p *Postgres) string {
	t.Helper()
	ctx := context.Background()
	parts, err := p.pgLayerKeysParts(ctx, p.db)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, pt := range parts {
		changes, err := pt.changes(ctx, p.db)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pt.record+"=["+strings.Join(changes, ",")+"]")
	}
	var transitional []string
	for _, pt := range pgLayerCopiesParts(parts, VectorKeyTarget{}) {
		held, err := pt.metadataChanges(ctx, p.db)
		if err != nil {
			t.Fatal(err)
		}
		transitional = append(transitional, held...)
	}
	out = append(out, "transitional=["+strings.Join(transitional, ",")+"]")
	_, names, err := pgKeyMigrationRecords(ctx, p.db)
	if err != nil {
		t.Fatal(err)
	}
	var recs []string
	for _, n := range names {
		if hasKeyMigrationPrefix(n) {
			recs = append(recs, n)
		}
	}
	sort.Strings(recs)
	return strings.Join(out, " ") + " records=[" + strings.Join(recs, ",") + "]"
}

// Spec: §13.4 (Key migrations) — a store that the v0.7.0 registry wrote opens
// with the additive setup; a run that may not change the store refuses and
// writes nothing; a run that may migrates the org schema and public as two
// parts, keeps every row, and a later run writes nothing.
func TestLayerKeys_PostgresFrom070(t *testing.T) {
	ctx := context.Background()
	p := openPG(t, pgDatabase(t, "postgres-0.7.0.sql"))
	tenant := legacyTenant
	before := rowsView(t, p, tenant)
	formBefore := pgForm(t, p)
	_, refused := p.MigrateKeys(ctx, false, VectorKeyTarget{})
	formRefused := pgForm(t, p)
	report, err := p.MigrateKeys(ctx, true, VectorKeyTarget{})
	if err != nil {
		t.Fatal(err)
	}
	var records []string
	for _, part := range report.Parts {
		records = append(records, part.Record)
	}
	again, againErr := p.MigrateKeys(ctx, false, VectorKeyTarget{})
	got := fmt.Sprintf("refused=%v same=%v\nran=%v\nafter=%s\nrows kept=%v\nagain=%d %v",
		errors.Is(refused, ErrLayerKeysMigrationRequired), formRefused == formBefore, records, pgForm(t, p),
		rowsView(t, p, tenant) == before && before != "", len(again.Parts), againErr)
	want := fmt.Sprintf("refused=true same=true\nran=[layer-keys-1/%[1]s layer-keys-1/public vector-keys-1/%[1]s vector-keys-1/key layer-copies-1/%[1]s layer-copies-1/public]\n"+
		"after=layer-keys-1/%[1]s=[] layer-keys-1/public=[] transitional=[] records=[layer-copies-1/%[1]s,layer-copies-1/public,layer-keys-1/%[1]s,layer-keys-1/public,vector-keys-1/%[1]s,vector-keys-1/key]\nrows kept=true\nagain=0 <nil>", tenant)
	if got != want {
		t.Errorf("migration of the 0.7.0 store:\n%s\nwant:\n%s\nbefore: %s", got, want, formBefore)
	}
}

// Spec: §13.4 (Key migrations), §4.7.11 (Attestation storage) — on Postgres a
// store with attestation links keeps each link under the layer of its row,
// a store that holds tenants and layers and no manifest row is refused like
// any store in the old form, and the parts of several tenants migrate.
func TestLayerKeys_PostgresFromMain(t *testing.T) {
	ctx := context.Background()
	p := openPG(t, pgDatabase(t, "postgres-main.sql"))
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	var linkLayer string
	if err := p.db.QueryRow(`SELECT layer_id FROM org_acme.artifact_attestations WHERE artifact_id = 'finance/close'`).Scan(&linkLayer); err != nil {
		t.Fatal(err)
	}
	keys, err := p.ListVectorPendingKeys(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].ArtifactID+keys[i].Version < keys[j].ArtifactID+keys[j].Version })
	empty := openPG(t, pgDatabase(t, "postgres-main-no-manifests.sql"))
	_, refused := empty.MigrateKeys(ctx, false, VectorKeyTarget{})
	got := fmt.Sprintf("form=%s\nlink=%s\noutbox=%v\nno manifests refused=%v", pgForm(t, p), linkLayer, keys,
		errors.Is(refused, ErrLayerKeysMigrationRequired))
	want := "form=layer-keys-1/acme=[] layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[] records=[layer-copies-1/acme,layer-copies-1/globex,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/globex,layer-keys-1/public,vector-keys-1/acme,vector-keys-1/globex,vector-keys-1/key]\n" +
		"link=team-finance\noutbox=[{org-defaults finance/ap/pay-invoice 1.0.0} {org-defaults finance/ap/pay-invoice 1.2.0} {team-finance finance/close 2.0.0}]\n" +
		"no manifests refused=true"
	if got != want {
		t.Errorf("migration of the store with links:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a run killed after some parts serves
// nothing new: the committed parts keep their records, the part it was in
// rolls back, and the next run migrates only the missing parts. Two runs on
// one store at once commit each part once.
func TestLayerKeys_PostgresKilledAndConcurrentRuns(t *testing.T) {
	ctx := context.Background()
	dsn := pgDatabase(t, "postgres-main.sql")
	p := openPG(t, dsn)
	calls := 0
	keyPartHook = func(record string) error {
		calls++
		if calls == 2 {
			return errors.New("killed")
		}
		return nil
	}
	_, killed := p.MigrateKeys(ctx, true, VectorKeyTarget{})
	keyPartHook = nil
	afterKill := pgForm(t, p)
	q := openPG(t, dsn)
	var wg sync.WaitGroup
	reports := make([]KeyMigrationReport, 2)
	errs := make([]error, 2)
	for i, s := range []*Postgres{p, q} {
		wg.Add(1)
		go func() { defer wg.Done(); reports[i], errs[i] = s.MigrateKeys(ctx, true, VectorKeyTarget{}) }()
	}
	wg.Wait()
	var ran []string
	for _, r := range reports {
		for _, part := range r.Parts {
			ran = append(ran, part.Record)
		}
	}
	sort.Strings(ran)
	got := fmt.Sprintf("killed=%v\nafter kill=%s\nresumed=%v errs=%v %v\nafter=%s", killed, afterKill, ran, errs[0], errs[1], pgForm(t, p))
	want := "killed=killed\n" +
		"after kill=layer-keys-1/acme=[] layer-keys-1/globex=[manifests key,semantic_overlap_records key,semantic_overlap_computations key,artifact_attestations key,idx_deps_from] " +
		"layer-keys-1/public=[vector_pending key] transitional=[\"org_acme\".uq_manifests_artifact_version] records=[layer-keys-1/acme]\n" +
		"resumed=[layer-copies-1/acme layer-copies-1/globex layer-copies-1/public layer-keys-1/globex layer-keys-1/public vector-keys-1/acme vector-keys-1/globex vector-keys-1/key] errs=<nil> <nil>\n" +
		"after=layer-keys-1/acme=[] layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[] records=[layer-copies-1/acme,layer-copies-1/globex,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/globex,layer-keys-1/public,vector-keys-1/acme,vector-keys-1/globex,vector-keys-1/key]"
	if got != want {
		t.Errorf("killed and concurrent runs:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a new store writes only records, a tenant
// created on it records its part in its creation, and a tenant created over
// a schema that an earlier failed creation left in the old form migrates that
// schema before it writes the tenant's records. A schema that holds rows
// refuses the creation until a run of the migrations, which reaches the
// vector store, runs the tenant's vector-keys-1 part.
func TestLayerKeys_PostgresNewStoreAndTenantCreation(t *testing.T) {
	ctx := context.Background()
	dsn := pgDatabase(t, "")
	p := openPG(t, dsn)
	if err := p.CreateTenant(ctx, Tenant{ID: "acme", Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	report, err := p.MigrateKeys(ctx, false, VectorKeyTarget{})
	if err != nil {
		t.Fatal(err)
	}
	old := `CREATE SCHEMA org_globex;
		CREATE TABLE org_globex.manifests (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			content_hash TEXT NOT NULL, type TEXT NOT NULL, layer TEXT NOT NULL DEFAULT '', ingested_at TIMESTAMPTZ NOT NULL,
			PRIMARY KEY (tenant_id, artifact_id, version));
		CREATE TABLE org_globex.semantic_overlap_records (tenant_id TEXT NOT NULL, owner_id TEXT NOT NULL, owner_version TEXT NOT NULL,
			peer_id TEXT NOT NULL, peer_version TEXT NOT NULL, similarity DOUBLE PRECISION NOT NULL, model_id TEXT NOT NULL DEFAULT '',
			computed_at TIMESTAMPTZ NOT NULL, PRIMARY KEY (tenant_id, owner_id, peer_id));
		CREATE TABLE org_globex.semantic_overlap_computations (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			model_id TEXT NOT NULL DEFAULT '', computed_at TIMESTAMPTZ NOT NULL, PRIMARY KEY (tenant_id, artifact_id));
		INSERT INTO org_globex.manifests VALUES ('globex', 'x', '1.0.0', 'h', 'agent', 'team', now());`
	if _, err := p.db.Exec(old); err != nil {
		t.Fatal(err)
	}
	refused := p.CreateTenant(ctx, Tenant{ID: "globex", Name: "globex"})
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	if err := p.CreateTenant(ctx, Tenant{ID: "globex", Name: "globex"}); err != nil {
		t.Fatal(err)
	}
	got, err := p.GetManifest(ctx, "globex", "team", "x", "1.0.0")
	view := fmt.Sprintf("report=%v\nrefused=%v\nform=%s\nglobex x=%s %v", report.Parts,
		errors.Is(refused, ErrLayerKeysMigrationRequired), pgForm(t, p), got.ContentHash, err)
	want := "report=[{layer-keys-1/public []} {vector-keys-1/key []} {layer-copies-1/public []}]\n" +
		"refused=true\n" +
		"form=layer-keys-1/acme=[] layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[] " +
		"records=[layer-copies-1/acme,layer-copies-1/globex,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/globex,layer-keys-1/public,vector-keys-1/acme,vector-keys-1/globex,vector-keys-1/key]\n" +
		"globex x=h <nil>"
	if view != want {
		t.Errorf("new store:\n%s\nwant:\n%s", view, want)
	}
}

// Spec: §13.4 (Key migrations) — each part locks the relations of one org
// schema, so several hundred tenants in the old form migrate under the
// server's default max_locks_per_transaction.
func TestLayerKeys_PostgresManyTenants(t *testing.T) {
	ctx := context.Background()
	dsn := pgDatabase(t, "postgres-main.sql")
	p := openPG(t, dsn)
	const n = 300
	var seeds []vkSeed
	for i := range n {
		seeds = append(seeds, vkSeed{fmt.Sprintf("t%03d", i), "x", "1.0.0"})
	}
	v := pgOldVectors(t, dsn, seeds)
	var b strings.Builder
	for i := range n {
		s := fmt.Sprintf("org_t%03d", i)
		fmt.Fprintf(&b, `CREATE SCHEMA %[1]s;
			CREATE TABLE %[1]s.manifests (LIKE org_globex.manifests INCLUDING DEFAULTS, PRIMARY KEY (tenant_id, artifact_id, version));
			CREATE TABLE %[1]s.dependencies (LIKE org_globex.dependencies INCLUDING DEFAULTS);
			CREATE TABLE %[1]s.semantic_overlap_records (LIKE org_globex.semantic_overlap_records INCLUDING ALL);
			CREATE TABLE %[1]s.semantic_overlap_computations (LIKE org_globex.semantic_overlap_computations INCLUDING ALL);
			CREATE TABLE %[1]s.artifact_attestations (LIKE org_globex.artifact_attestations INCLUDING ALL);
			INSERT INTO %[1]s.manifests (tenant_id, artifact_id, version, content_hash, type, layer, ingested_at)
				VALUES ('t%03[2]d', 'x', '1.0.0', 'h', 'agent', 'team', now());
		`, s, i)
	}
	if _, err := p.db.Exec(b.String()); err != nil {
		t.Fatal(err)
	}
	var locks string
	if err := p.db.QueryRow(`SHOW max_locks_per_transaction`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	report, err := p.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: v}}})
	got, gerr := p.GetManifest(ctx, "t299", "team", "x", "1.0.0")
	var layered int
	if err := v.DB().QueryRow(`SELECT COUNT(*) FROM vec_artifacts WHERE layer = 'team'`).Scan(&layered); err != nil {
		t.Fatal(err)
	}
	if err != nil || len(report.Parts) != 3*(n+3) || gerr != nil || got.ContentHash != "h" || layered != n {
		t.Errorf("%d tenants under max_locks_per_transaction=%s: %d parts, %v; t299 x = %v %v; %d vectors given their layer", n, locks, len(report.Parts), err, got, gerr, layered)
	}
}

// Spec: §13.4 (Key migrations) — a part re-keys the overlap tables in place,
// so a privilege granted on them and a view over them survive the migration.
func TestLayerKeys_PostgresOverlapTablesKeepGrantsAndViews(t *testing.T) {
	ctx := context.Background()
	p := openPG(t, pgDatabase(t, "postgres-main.sql"))
	role := fmt.Sprintf("lk_reader_%d", time.Now().UnixNano())
	for _, stmt := range []string{
		`CREATE ROLE ` + role,
		`GRANT USAGE ON SCHEMA org_acme TO ` + role,
		`GRANT SELECT ON ALL TABLES IN SCHEMA org_acme TO ` + role,
		`CREATE VIEW org_acme.overlap_report AS SELECT owner_id, peer_id FROM org_acme.semantic_overlap_records`,
	} {
		if _, err := p.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = p.db.Exec(`DROP OWNED BY ` + role)
		_, _ = p.db.Exec(`DROP ROLE ` + role)
	})
	_, migrateErr := p.MigrateKeys(ctx, true, VectorKeyTarget{})
	var records, computations, view bool
	if err := p.db.QueryRow(`SELECT has_table_privilege($1, 'org_acme.semantic_overlap_records', 'SELECT'),
		has_table_privilege($1, 'org_acme.semantic_overlap_computations', 'SELECT'),
		to_regclass('org_acme.overlap_report') IS NOT NULL`, role).Scan(&records, &computations, &view); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("migrate=%v grants=%v,%v view=%v form=%s", migrateErr, records, computations, view, pgForm(t, p))
	want := "migrate=<nil> grants=true,true view=true form=layer-keys-1/acme=[] layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[] " +
		"records=[layer-copies-1/acme,layer-copies-1/globex,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/globex,layer-keys-1/public,vector-keys-1/acme,vector-keys-1/globex,vector-keys-1/key]"
	if got != want {
		t.Errorf("overlap tables after the migration:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — the Postgres form of
// TestLayerKeys_MissingIndexesAreChanges: an org schema whose dependency
// index is missing is changed by the run that may change the store, and an
// absent transitional index is no change.
func TestLayerKeys_PostgresMissingIndexesAreChanges(t *testing.T) {
	ctx := context.Background()
	p := openPG(t, pgDatabase(t, ""))
	if err := p.CreateTenant(ctx, Tenant{ID: "acme", Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP INDEX org_acme.` + depsFromIndex, `DELETE FROM public.data_migrations`,
	} {
		if _, err := p.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, refused := p.MigrateKeys(ctx, false, VectorKeyTarget{})
	report, err := p.MigrateKeys(ctx, true, VectorKeyTarget{})
	got := fmt.Sprintf("refused=%v\nran=%v %v\nform=%s", refused, report.Parts, err, pgForm(t, p))
	want := "refused=store: a key migration must change the store: layer-keys-1/acme (idx_deps_from)\n" +
		"ran=[{layer-keys-1/acme [idx_deps_from]} {layer-keys-1/public []} {vector-keys-1/acme []} {vector-keys-1/key []} {layer-copies-1/acme []} {layer-copies-1/public []}] <nil>\n" +
		"form=layer-keys-1/acme=[] layer-keys-1/public=[] transitional=[] records=[layer-copies-1/acme,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/public,vector-keys-1/acme,vector-keys-1/key]"
	if got != want {
		t.Errorf("missing indexes:\n%s\nwant:\n%s", got, want)
	}
}
