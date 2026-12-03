package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// vkSeed is one vector row a test seeds in the form before the per-layer
// keys: no layer column at 0.7.0, so every row records no layer.
type vkSeed struct{ tenant, id, version string }

// vkSeeds returns, for tenant, the rows of three of the 0.7.0 fixture's
// manifest rows, a vector no manifest row holds, a DOMAIN.md vector at the
// version 0.7.0 wrote, a per-layer DOMAIN.md vector whose record exists, and
// one whose record does not.
func vkSeeds(tenant string) []vkSeed {
	return []vkSeed{
		{tenant, "onboarding/welcome", "1.0.0"},
		{tenant, "finance/ap/pay-invoice", "1.0.0"},
		{tenant, "company-glossary", "1.1.0"},
		{tenant, "ghost", "1.0.0"},
		{tenant, "payment-helpers", vector.LegacyDomainVersion},
		{tenant, "payment-helpers", vector.DomainVersionPrefix + "_shared"},
		{tenant, "gone", vector.DomainVersionPrefix + "_shared"},
	}
}

// vkWant returns the rows vkSeeds(tenant) leaves after vector-keys-1: each
// held artifact vector under its manifest row's layer, read through q, and
// the per-layer DOMAIN.md vector whose record exists.
func vkWant(t *testing.T, q keyTx, dialect, manifests, tenant string) string {
	t.Helper()
	ph := placeholders(dialect, 3)
	var out []string
	for _, s := range vkSeeds(tenant)[:3] {
		var layer string
		if err := q.QueryRowContext(context.Background(), `SELECT layer FROM `+manifests+` WHERE tenant_id = `+ph[0]+
			` AND artifact_id = `+ph[1]+` AND version = `+ph[2], tenant, s.id, s.version).Scan(&layer); err != nil {
			t.Fatalf("layer of %s: %v", s.id, err)
		}
		out = append(out, tenant+" "+layer+"/"+s.id+"@"+s.version)
	}
	out = append(out, tenant+" _shared/payment-helpers@"+vector.DomainVersionPrefix+"_shared")
	sort.Strings(out)
	return strings.Join(out, ",")
}

// vkRows lists the vector rows of table as "tenant layer/id@version", sorted.
func vkRows(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	rows, err := db.Query(`SELECT tenant_id, layer, artifact_id, version FROM ` + table)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var tenant, layer, id, version string
		if err := rows.Scan(&tenant, &layer, &id, &version); err != nil {
			t.Fatal(err)
		}
		out = append(out, tenant+" "+layer+"/"+id+"@"+version)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// vkKeyChanges returns what the key part of v would still change.
func vkKeyChanges(t *testing.T, v vector.KeyMigrator) []string {
	t.Helper()
	tx, err := v.BeginKeyPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	changes, err := tx.KeyChanges(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return changes
}

// sqliteOldVectors gives the SQLite file at path a sqlite-vec index in the
// 0.7.0 form, with the seeds, and returns the backend opened on it by this
// build, whose setup adds the columns and the transitional index.
func sqliteOldVectors(t *testing.T, path string, seeds []vkSeed) *vector.SQLiteVec {
	t.Helper()
	v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: path, Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	db := v.DB()
	for _, stmt := range []string{`DROP TABLE vec_index`, `CREATE TABLE vec_index (
			tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL, rowid INTEGER NOT NULL,
			model_id TEXT NOT NULL DEFAULT '', PRIMARY KEY (tenant_id, artifact_id, version))`} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range seeds {
		res, err := db.Exec(`INSERT INTO vec_artifacts (embedding) VALUES ('[1, 0, 0, 0]')`)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if _, err := db.Exec(`INSERT INTO vec_index (tenant_id, artifact_id, version, rowid) VALUES (?, ?, ?, ?)`,
			s.tenant, s.id, s.version, id); err != nil {
			t.Fatal(err)
		}
	}
	_ = v.Close()
	v, err = vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: path, Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	return v
}

// pgOldVectors gives the database at dsn a pgvector table in the 0.7.0 form,
// with the seeds, and returns the backend opened on it by this build.
func pgOldVectors(t *testing.T, dsn string, seeds []vkSeed) *vector.PgVector {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var b strings.Builder
	b.WriteString(`CREATE EXTENSION IF NOT EXISTS vector;
		CREATE TABLE vec_artifacts (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			embedding vector(4) NOT NULL, PRIMARY KEY (tenant_id, artifact_id, version));
		CREATE INDEX idx_vec_artifacts_tenant ON vec_artifacts(tenant_id);
		ALTER TABLE vec_artifacts ADD COLUMN model_id TEXT NOT NULL DEFAULT '';`)
	for _, s := range seeds {
		fmt.Fprintf(&b, "INSERT INTO vec_artifacts (tenant_id, artifact_id, version, embedding) VALUES ('%s', '%s', '%s', '[1,0,0,0]');\n",
			s.tenant, s.id, s.version)
	}
	if _, err := db.Exec(b.String()); err != nil {
		t.Fatal(err)
	}
	v, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	return v
}

// Spec: §13.4 (Key migrations), §4.7 (Vectors written before per-layer
// keys) — on a SQLite store that the v0.7.0 registry wrote, with sqlite-vec in
// the store's file, a run that may not change the store refuses and changes
// no vector; vector-keys-1 then gives each held vector its manifest row's
// layer, keeps the per-layer DOMAIN.md vector whose record exists, deletes the
// rest, rebuilds the key, and records itself in the same transaction; a later
// run writes nothing.
func TestVectorKeys_SQLiteFrom070(t *testing.T) {
	ctx := context.Background()
	path := loadSQLiteDump(t, "sqlite-0.7.0.sql")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const tenant = "c9339ace-3628-5d75-9fce-9131b6e93305"
	v := sqliteOldVectors(t, path, vkSeeds(tenant))
	target := VectorKeyTarget{Tables: []VectorTable{{Migrator: v, SharesDatabase: true}}}
	before := vkRows(t, v.DB(), "vec_index")
	_, refused := s.MigrateKeys(ctx, false, target)
	unchanged := vkRows(t, v.DB(), "vec_index") == before
	report, err := s.MigrateKeys(ctx, true, target)
	again, againErr := s.MigrateKeys(ctx, false, target)
	var vk KeyPart
	for _, p := range report.Parts {
		if p.Record == KeyMigrationVectorKeys {
			vk = p
		}
	}
	got := fmt.Sprintf("refused=%v unchanged=%v err=%v\nchanges=%v\nrows=%s\nkey=%v records=%s\nagain=%d %v",
		errors.Is(refused, ErrLayerKeysMigrationRequired), unchanged, err,
		vk.Changes, vkRows(t, v.DB(), "vec_index"), vkKeyChanges(t, v), strings.Join(sqliteRecords(t, s), ","), len(again.Parts), againErr)
	want := fmt.Sprintf("refused=true unchanged=true err=<nil>\nchanges=[%s: vector layers (4 assigned, 3 deleted) vec_index key transitional index vector_rekey entries]\nrows=%s\nkey=[] records=layer-copies-1,layer-keys-1,vector-keys-1\nagain=0 <nil>",
		tenant, vkWant(t, s.db, `?`, "manifests", tenant))
	if got != want {
		t.Errorf("vector-keys-1 on the 0.7.0 SQLite store:\n%s\nwant:\n%s", got, want)
	}
}

// sqliteRecords lists the store's key-migration records.
func sqliteRecords(t *testing.T, s *SQLite) []string {
	t.Helper()
	names, err := sqliteKeyMigrationRecords(context.Background(), s.db)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range names {
		if hasKeyMigrationPrefix(n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Spec: §13.4 (Key migrations) — a start that may not change the store
// refuses a vector-keys-1 part that must backfill vectors, writing nothing,
// once layer-keys-1 has nothing to change; and a run killed in the
// vector-keys-1 part leaves the vectors and the records as they were, and the
// next run finishes.
func TestVectorKeys_SQLiteRefusedAndKilledRunResumes(t *testing.T) {
	ctx := context.Background()
	path := loadSQLiteDump(t, "sqlite-0.7.0.sql")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{KeyMigrationVectorKeys, KeyMigrationLayerCopies} {
		if err := s.SetDataMigrationApplied(ctx, m, false); err != nil {
			t.Fatal(err)
		}
	}
	const tenant = "c9339ace-3628-5d75-9fce-9131b6e93305"
	v := sqliteOldVectors(t, path, vkSeeds(tenant))
	target := VectorKeyTarget{Tables: []VectorTable{{Migrator: v, SharesDatabase: true}}}
	before := vkRows(t, v.DB(), "vec_index")
	_, refused := s.MigrateKeys(ctx, false, target)
	var required *KeyMigrationRequiredError
	refusedVK := errors.As(refused, &required) && len(required.Parts) == 1 && required.Parts[0].Record == KeyMigrationVectorKeys
	keyPartHook = func(record string) error {
		if record == KeyMigrationVectorKeys {
			return errors.New("killed")
		}
		return nil
	}
	_, killed := s.MigrateKeys(ctx, true, target)
	keyPartHook = nil
	afterKill := vkRows(t, v.DB(), "vec_index") == before && !slicesContain(sqliteRecords(t, s), KeyMigrationVectorKeys)
	_, resumed := s.MigrateKeys(ctx, true, target)
	got := fmt.Sprintf("refused=%v killed=%v unchanged=%v resumed=%v rows=%s records=%v", refusedVK, killed, afterKill, resumed,
		vkRows(t, v.DB(), "vec_index"), sqliteRecords(t, s))
	want := fmt.Sprintf("refused=true killed=killed unchanged=true resumed=<nil> rows=%s records=[layer-copies-1 layer-keys-1 vector-keys-1]",
		vkWant(t, s.db, `?`, "manifests", tenant))
	if got != want {
		t.Errorf("refused and killed runs:\n%s\nwant:\n%s", got, want)
	}
}

func slicesContain(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// Spec: §13.4 (Key migrations) — on SQLite, whatever the vector backend, the
// one part captures one re-key entry per manifest row, soft-deleted ones
// included, and none for a DOMAIN.md record; a run that may not change the
// store refuses the capture and writes nothing.
func TestVectorKeys_SQLiteManagedCapture(t *testing.T) {
	ctx := context.Background()
	path := loadSQLiteDump(t, "sqlite-0.7.0.sql")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{KeyMigrationVectorKeys, KeyMigrationLayerCopies} {
		if err := s.SetDataMigrationApplied(ctx, m, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`DELETE FROM vector_rekey`); err != nil {
		t.Fatal(err)
	}
	_, refused := s.MigrateKeys(ctx, false, VectorKeyTarget{})
	none, _ := s.ListVectorRekey(ctx, nil, 0)
	report, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	entries, lerr := s.ListVectorRekey(ctx, nil, 0)
	var manifests int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM manifests`).Scan(&manifests); err != nil {
		t.Fatal(err)
	}
	domain := false
	for _, e := range entries {
		domain = domain || strings.HasPrefix(e.Version, vector.LegacyDomainVersion)
	}
	got := fmt.Sprintf("refused=%v none=%d report=%v err=%v entries=%d of %d manifest rows domain=%v %v",
		errors.Is(refused, ErrLayerKeysMigrationRequired), len(none), report.Parts, err, len(entries), manifests, domain, lerr)
	want := fmt.Sprintf("refused=true none=0 report=[{vector-keys-1 [vector_rekey entries]} {layer-copies-1 []}] err=<nil> entries=%d of %d manifest rows domain=false <nil>",
		manifests, manifests)
	if got != want || manifests == 0 {
		t.Errorf("managed capture:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations), §4.7 — on Postgres with pgvector in the
// metadata database, each tenant's part backfills that tenant's vectors and
// the key part rebuilds the key; a later run writes nothing.
func TestVectorKeys_PostgresFrom070(t *testing.T) {
	ctx := context.Background()
	dsn := pgDatabase(t, "postgres-0.7.0.sql")
	p := openPG(t, dsn)
	const tenant = "c9339ace-3628-5d75-9fce-9131b6e93305"
	v := pgOldVectors(t, dsn, vkSeeds(tenant))
	target := VectorKeyTarget{Tables: []VectorTable{{Migrator: v}}}
	_, refused := p.MigrateKeys(ctx, false, target)
	report, err := p.MigrateKeys(ctx, true, target)
	again, againErr := p.MigrateKeys(ctx, false, target)
	var ran []string
	for _, pt := range report.Parts {
		ran = append(ran, fmt.Sprintf("%s%v", pt.Record, pt.Changes))
	}
	got := fmt.Sprintf("refused=%v err=%v\nran=%s\nrows=%s\nkey=%v\nagain=%d %v",
		errors.Is(refused, ErrLayerKeysMigrationRequired), err, strings.Join(ran[2:], " "), vkRows(t, v.DB(), "vec_artifacts"),
		vkKeyChanges(t, v), len(again.Parts), againErr)
	want := fmt.Sprintf("refused=true err=<nil>\nran=vector-keys-1/%[1]s[vector layers (4 assigned, 3 deleted) vector_rekey entries] vector-keys-1/key[vec_artifacts key transitional index] "+
		"layer-copies-1/%[1]s[\"org_%[1]s\".uq_manifests_artifact_version] layer-copies-1/public[vector transitional index public.uq_vector_pending_artifact_version]\nrows=%[2]s\nkey=[]\nagain=0 <nil>",
		tenant, vkWant(t, p.db, `$`, `"org_`+tenant+`".manifests`, tenant))
	if got != want {
		t.Errorf("vector-keys-1 on the 0.7.0 Postgres store:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a run killed after some tenant parts keeps
// the parts it committed, and the next run migrates only the missing ones;
// two runs at once over one pgvector database other than the metadata
// database both finish, the second waiting on the advisory lock of each part.
func TestVectorKeys_PostgresKilledAndConcurrentRunsOnASeparateVectorDatabase(t *testing.T) {
	ctx := context.Background()
	dsn := pgDatabase(t, "postgres-main.sql")
	vdsn := pgDatabase(t, "")
	seeds := []vkSeed{{"acme", "finance/ap/pay-invoice", "1.0.0"}, {"acme", "ghost", "1.0.0"}, {"globex", "ghost", "1.0.0"}}
	v := pgOldVectors(t, vdsn, seeds)
	p := openPG(t, dsn)
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.Exec(`DELETE FROM public.data_migrations WHERE name LIKE 'vector-keys-1/%'`); err != nil {
		t.Fatal(err)
	}
	keyPartHook = func(record string) error {
		if record == "vector-keys-1/globex" {
			return errors.New("killed")
		}
		return nil
	}
	_, killed := p.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: v}}})
	keyPartHook = nil
	afterKill := vkRows(t, v.DB(), "vec_artifacts")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pi := openPG(t, dsn)
			vi, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: vdsn, Dimensions: 4})
			if err != nil {
				errs[i] = err
				return
			}
			defer func() { _ = vi.Close() }()
			_, errs[i] = pi.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: vi}}})
		}()
	}
	wg.Wait()
	got := fmt.Sprintf("killed=%v after kill=%s\nruns=%v\nrows=%s key=%v\nform=%s", killed, afterKill, errors.Join(errs...),
		vkRows(t, v.DB(), "vec_artifacts"), vkKeyChanges(t, v), pgForm(t, p))
	want := "killed=killed after kill=acme org-defaults/finance/ap/pay-invoice@1.0.0,globex /ghost@1.0.0\n" +
		"runs=<nil>\nrows=acme org-defaults/finance/ap/pay-invoice@1.0.0 key=[]\n" +
		"form=layer-keys-1/acme=[] layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[] records=[layer-copies-1/acme,layer-copies-1/globex,layer-copies-1/public,layer-keys-1/acme,layer-keys-1/globex,layer-keys-1/public,vector-keys-1/acme,vector-keys-1/globex,vector-keys-1/key]"
	if got != want {
		t.Errorf("killed and concurrent runs:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — on Postgres with a managed backend each
// tenant's part captures that tenant's re-key entries in its own transaction
// with its record, and the key part writes only its record.
func TestVectorKeys_PostgresManagedCapture(t *testing.T) {
	ctx := context.Background()
	p := openPG(t, pgDatabase(t, "postgres-main.sql"))
	_, refused := p.MigrateKeys(ctx, false, VectorKeyTarget{})
	report, err := p.MigrateKeys(ctx, true, VectorKeyTarget{})
	entries, lerr := p.ListVectorRekey(ctx, nil, 0)
	var parts []string
	for _, pt := range report.Parts {
		if strings.HasPrefix(pt.Record, KeyMigrationVectorKeys) {
			parts = append(parts, fmt.Sprintf("%s%v", pt.Record, pt.Changes))
		}
	}
	var keys []string
	for _, e := range entries {
		keys = append(keys, e.TenantID+" "+e.Layer+"/"+e.ArtifactID+"@"+e.Version)
	}
	got := fmt.Sprintf("refused=%v err=%v parts=%v\nentries=%v %v", errors.Is(refused, ErrLayerKeysMigrationRequired), err, parts, keys, lerr)
	want := "refused=true err=<nil> parts=[vector-keys-1/acme[vector_rekey entries] vector-keys-1/globex[] vector-keys-1/key[]]\n" +
		"entries=[acme org-defaults/finance/ap/pay-invoice@1.0.0 acme org-defaults/finance/ap/pay-invoice@1.2.0 acme team-finance/finance/close@2.0.0] <nil>"
	if got != want {
		t.Errorf("managed capture on Postgres:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations), §6.10 — while a vector-keys-1 part lacks its
// record, a run that cannot reach a database where the migration looks for a
// vector table refuses with config.vector_store_unavailable and writes no
// record; once every part is recorded, a run skips that database.
func TestVectorKeys_UnavailableBackendRecordsNothing(t *testing.T) {
	ctx := context.Background()
	down := VectorKeyTarget{Unreachable: []error{errors.New("pgvector: connection refused")}}
	s := openTestSQLite(t)
	_, sqliteErr := s.MigrateKeys(ctx, true, down)
	_, sqliteCheck := s.MigrateKeys(ctx, false, down)
	records := sqliteRecords(t, s)
	_, recordErr := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	_, skipErr := s.MigrateKeys(ctx, false, down)
	var refusal *VectorUnavailableError
	got := fmt.Sprintf("%v|%v|%v|%v|%v %v", sqliteErr, errors.As(sqliteCheck, &refusal), records, sqliteRecords(t, s), recordErr, skipErr)
	want := "store: vector-keys-1: pgvector: connection refused|true|[]|[layer-copies-1 layer-keys-1 vector-keys-1]|<nil> <nil>"
	if got != want {
		t.Errorf("SQLite: %s, want %s", got, want)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, ""))
	_, pgErr := p.MigrateKeys(ctx, true, down)
	_, pgCheck := p.MigrateKeys(ctx, false, down)
	noRecord := !strings.Contains(pgForm(t, p), "vector-keys-1")
	_, recordErr = p.MigrateKeys(ctx, true, VectorKeyTarget{})
	_, skipErr = p.MigrateKeys(ctx, false, down)
	if !errors.As(pgErr, &refusal) || !errors.As(pgCheck, &refusal) || !noRecord || recordErr != nil || skipErr != nil {
		t.Errorf("Postgres: %v|%v|%v|%v %v; want both refused, no vector-keys-1 record, and a skip once recorded", pgErr, pgCheck, noRecord, recordErr, skipErr)
	}
}
