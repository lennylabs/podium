package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// copyRows stores a copy of x@1.0.0 in layers A and B, with other bytes in
// each, and reads both back.
func copyRows(t *testing.T, s Store, tenant string) string {
	t.Helper()
	ctx := context.Background()
	var out []string
	for _, l := range []string{"A", "B"} {
		err := s.PutManifest(ctx, ManifestRecord{TenantID: tenant, Layer: l, ArtifactID: "x", Version: "1.0.0",
			ContentHash: "sha256:" + l, Type: "agent"})
		rec, gerr := s.GetManifest(ctx, tenant, l, "x", "1.0.0")
		out = append(out, fmt.Sprintf("%s put=%v get=%s %v", l, err, rec.ContentHash, gerr))
	}
	return strings.Join(out, "; ")
}

// copyVectors writes a vector of x@1.0.0 for layers A and B through v and
// reports both writes and the layers a tenant-wide query returns.
func copyVectors(t *testing.T, v vector.Provider, tenant string) string {
	t.Helper()
	ctx := context.Background()
	var errs []string
	for i, l := range []string{"A", "B"} {
		vec := []float32{0, 0, 0, 0}
		vec[i] = 1
		if err := v.Put(ctx, tenant, l, "x", "1.0.0", vec); err != nil {
			errs = append(errs, l+": "+err.Error())
		}
	}
	matches, err := v.Query(ctx, tenant, []float32{1, 1, 0, 0}, 10, vector.Layers("A", "B"))
	if err != nil {
		errs = append(errs, "query: "+err.Error())
	}
	var layers []string
	for _, m := range matches {
		layers = append(layers, m.Layer+"/"+m.ArtifactID+"@"+m.Version)
	}
	sort.Strings(layers)
	return fmt.Sprintf("errs=%v matches=%v", errs, layers)
}

// recreateIndexes runs, on the open handles, the statements an earlier
// build's schema setup runs, which create each transitional index again on a
// store that holds no copy.
func recreateIndexes(t *testing.T, stmts ...[2]any) {
	t.Helper()
	for _, s := range stmts {
		if _, err := s[0].(*sql.DB).Exec(s[1].(string)); err != nil {
			t.Fatalf("%s: %v", s[1], err)
		}
	}
}

// Spec: §13.4 (Key migrations), §4.6 (Same-ID copies) — on SQLite with
// sqlite-vec in the store's file, layer-copies-1 runs after vector-keys-1 on
// a new store and writes only its record. An earlier build's schema setup,
// which a refused start runs before it refuses, creates the transitional
// indexes again; the next run finds them although layer-copies-1 is recorded,
// refuses where it may not change the store, and otherwise drops all three in
// one re-run of the part. Copies of one artifact version are then stored in
// the manifest rows and the vectors, and the vector backend opens again over
// them, through the registry's open and the migration's.
func TestLayerCopies_SQLiteRecheckDropsRecreatedIndexes(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/podium.db"
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	v, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: path, Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	target := VectorKeyTarget{Tables: []VectorTable{{Migrator: v, SharesDatabase: true}}}
	first, err := s.MigrateKeys(ctx, false, target)
	if err != nil {
		t.Fatal(err)
	}
	recreateIndexes(t,
		[2]any{s.db, manifestsTransitionalIndexStmt},
		[2]any{s.db, sqliteVectorPendingTransitionalIndexStmt},
		[2]any{v.DB(), `CREATE UNIQUE INDEX IF NOT EXISTS uq_vec_index_artifact_version ON vec_index(tenant_id, artifact_id, version)`})
	_, refused := s.MigrateKeys(ctx, false, target)
	report, err := s.MigrateKeys(ctx, true, target)
	again, againErr := s.MigrateKeys(ctx, false, target)
	rows := copyRows(t, s, "t")
	vectors := copyVectors(t, v, "t")
	_ = v.Close()
	reopened, reopenErr := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: path, Dimensions: 4})
	if reopenErr == nil {
		_ = reopened.Close()
	}
	forKeys, keysErr := vector.OpenSQLiteVecForKeys(path)
	if keysErr == nil {
		_ = forKeys.Close()
	}
	got := fmt.Sprintf("first=%v\nrefused=%v\nran=%v %v\nagain=%d %v\nform=%s\nrows=%s\nvectors=%s\nreopen=%v keys=%v",
		first.Parts, refused, report.Parts, err, len(again.Parts), againErr, sqliteForm(t, s), rows, vectors, reopenErr, keysErr)
	want := "first=[{layer-keys-1 []} {vector-keys-1 []} {layer-copies-1 []}]\n" +
		"refused=store: a key migration must change the store: layer-copies-1 (uq_manifests_artifact_version, uq_vector_pending_artifact_version, vector transitional index)\n" +
		"ran=[{layer-copies-1 [uq_manifests_artifact_version uq_vector_pending_artifact_version vector transitional index]}] <nil>\n" +
		"again=0 <nil>\n" +
		"form=" + newSQLiteForm + " records=[layer-copies-1,layer-keys-1,vector-keys-1]\n" +
		"rows=A put=<nil> get=sha256:A <nil>; B put=<nil> get=sha256:B <nil>\n" +
		"vectors=errs=[] matches=[A/x@1.0.0 B/x@1.0.0]\n" +
		"reopen=<nil> keys=<nil>"
	if got != want {
		t.Errorf("SQLite re-check:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations), §4.6 (Same-ID copies) — the Postgres form of
// TestLayerCopies_SQLiteRecheckDropsRecreatedIndexes: each org schema and the
// public part, which covers a pgvector table in the metadata database, record
// layer-copies-1, and a pgvector table in a database of its own is the part
// layer-copies-1/vectors. Indexes that an earlier build's setup created again
// in each part are found although every part is recorded, refused where the
// run may not change the store, and dropped by a re-run of each part that
// holds one. Copies are then stored, and both pgvector opens succeed over
// them.
func TestLayerCopies_PostgresRecheckDropsRecreatedIndexes(t *testing.T) {
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	ctx := context.Background()
	dsn, vdsn := pgDatabase(t, ""), pgDatabase(t, "")
	p := openPG(t, dsn)
	if err := p.CreateTenant(ctx, Tenant{ID: "acme", Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	meta, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = meta.Close() })
	sep, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: vdsn, Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sep.Close() })
	target := VectorKeyTarget{Tables: []VectorTable{{Migrator: meta}, {Migrator: sep, SeparateDatabase: true}}}
	first, err := p.MigrateKeys(ctx, false, target)
	if err != nil {
		t.Fatal(err)
	}
	vecIndex := `CREATE UNIQUE INDEX IF NOT EXISTS uq_vec_artifacts_artifact_version ON vec_artifacts(tenant_id, artifact_id, version)`
	recreateIndexes(t,
		[2]any{p.db, strings.Replace(manifestsTransitionalIndexStmt, "ON manifests", "ON org_acme.manifests", 1)},
		[2]any{p.db, pgVectorPendingTransitionalIndexStmt},
		[2]any{meta.DB(), vecIndex}, [2]any{sep.DB(), vecIndex})
	_, refused := p.MigrateKeys(ctx, false, target)
	report, err := p.MigrateKeys(ctx, true, target)
	again, againErr := p.MigrateKeys(ctx, false, target)
	rows := copyRows(t, p, "acme")
	vectors := copyVectors(t, meta, "acme") + " " + copyVectors(t, sep, "acme")
	var opens []string
	for _, d := range []string{dsn, vdsn} {
		r, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: d, Dimensions: 4})
		if err == nil {
			_ = r.Close()
		}
		k, kerr := vector.OpenPgVectorForKeys(ctx, d)
		if kerr == nil {
			_ = k.Close()
		}
		opens = append(opens, fmt.Sprintf("%v %v", err, kerr))
	}
	got := fmt.Sprintf("first=%v\nrefused=%v\nran=%v %v\nagain=%d %v\nform=%s\nrows=%s\nvectors=%s\nopens=%v",
		partRecords(first), refused, report.Parts, err, len(again.Parts), againErr, pgForm(t, p), rows, vectors, opens)
	want := "first=[layer-keys-1/public vector-keys-1/key layer-copies-1/public layer-copies-1/vectors]\n" +
		"refused=store: a key migration must change the store: layer-copies-1/acme (\"org_acme\".uq_manifests_artifact_version); " +
		"layer-copies-1/public (public.uq_vector_pending_artifact_version, vector transitional index); " +
		"layer-copies-1/vectors (vector transitional index)\n" +
		"ran=[{layer-copies-1/acme [\"org_acme\".uq_manifests_artifact_version]} {layer-copies-1/public [vector transitional index public.uq_vector_pending_artifact_version]} " +
		"{layer-copies-1/vectors [vector transitional index]}] <nil>\n" +
		"again=0 <nil>\n" +
		"form=layer-keys-1/acme=[] layer-keys-1/public=[] transitional=[] records=[layer-copies-1/acme,layer-copies-1/public,layer-copies-1/vectors," +
		"layer-keys-1/acme,layer-keys-1/public,vector-keys-1/acme,vector-keys-1/key]\n" +
		"rows=A put=<nil> get=sha256:A <nil>; B put=<nil> get=sha256:B <nil>\n" +
		"vectors=errs=[] matches=[A/x@1.0.0 B/x@1.0.0] errs=[] matches=[A/x@1.0.0 B/x@1.0.0]\n" +
		"opens=[<nil> <nil> <nil> <nil>]"
	if got != want {
		t.Errorf("Postgres re-check:\n%s\nwant:\n%s", got, want)
	}
}

// partRecords lists the records of a report's parts.
func partRecords(r KeyMigrationReport) []string {
	var out []string
	for _, p := range r.Parts {
		out = append(out, p.Record)
	}
	return out
}

// Spec: §13.4 (Key migrations) — a run killed inside layer-copies-1, after
// layer-keys-1 and vector-keys-1 committed, leaves the transitional indexes
// and no layer-copies-1 record, so a start that may not change the store is
// refused and serves nothing, and the next run resumes with layer-copies-1
// alone. On Postgres the kill lands in the public part, after the org part
// committed, and the resumed run runs the public part alone.
func TestLayerCopies_KilledRunServesNothingAndResumes(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { keyPartHook = nil })
	s, err := OpenSQLite(loadSQLiteDump(t, "sqlite-0.7.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	keyPartHook = func(record string) error {
		if record == KeyMigrationLayerCopies {
			return errors.New("killed")
		}
		return nil
	}
	killedReport, killed := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	keyPartHook = nil
	afterKill := sqliteForm(t, s)
	_, refused := s.MigrateKeys(ctx, false, VectorKeyTarget{})
	resumed, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	got := fmt.Sprintf("killed=%v %v\nafter kill=%s\nrefused=%v\nresumed=%v %v\nafter=%s", partRecords(killedReport), killed, afterKill,
		errors.Is(refused, ErrLayerKeysMigrationRequired), resumed.Parts, err, sqliteForm(t, s))
	want := "killed=[layer-keys-1 vector-keys-1] killed\n" +
		"after kill=" + strings.Replace(newSQLiteForm, "transitional=[]", "transitional=[uq_manifests_artifact_version,uq_vector_pending_artifact_version]", 1) +
		" records=[layer-keys-1,vector-keys-1]\n" +
		"refused=true\n" +
		"resumed=[{layer-copies-1 [uq_manifests_artifact_version uq_vector_pending_artifact_version]}] <nil>\n" +
		"after=" + newSQLiteForm + " records=[layer-copies-1,layer-keys-1,vector-keys-1]"
	if got != want {
		t.Errorf("SQLite:\n%s\nwant:\n%s", got, want)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, "postgres-0.7.0.sql"))
	keyPartHook = func(record string) error {
		if record == layerCopiesPublicRecord {
			return errors.New("killed")
		}
		return nil
	}
	killedReport, killed = p.MigrateKeys(ctx, true, VectorKeyTarget{})
	keyPartHook = nil
	afterKill = pgForm(t, p)
	_, refused = p.MigrateKeys(ctx, false, VectorKeyTarget{})
	resumed, err = p.MigrateKeys(ctx, true, VectorKeyTarget{})
	got = fmt.Sprintf("killed=%v %v\nafter kill=%s\nrefused=%v\nresumed=%v %v\nafter=%s", partRecords(killedReport), killed, afterKill,
		errors.Is(refused, ErrLayerKeysMigrationRequired), resumed.Parts, err, pgForm(t, p))
	tenant := legacyTenant
	want = fmt.Sprintf("killed=[layer-keys-1/%[1]s layer-keys-1/public vector-keys-1/%[1]s vector-keys-1/key layer-copies-1/%[1]s] killed\n"+
		"after kill=layer-keys-1/%[1]s=[] layer-keys-1/public=[] transitional=[public.uq_vector_pending_artifact_version] "+
		"records=[layer-copies-1/%[1]s,layer-keys-1/%[1]s,layer-keys-1/public,vector-keys-1/%[1]s,vector-keys-1/key]\n"+
		"refused=true\n"+
		"resumed=[{layer-copies-1/public [public.uq_vector_pending_artifact_version]}] <nil>\n"+
		"after=layer-keys-1/%[1]s=[] layer-keys-1/public=[] transitional=[] "+
		"records=[layer-copies-1/%[1]s,layer-copies-1/public,layer-keys-1/%[1]s,layer-keys-1/public,vector-keys-1/%[1]s,vector-keys-1/key]", tenant)
	if got != want {
		t.Errorf("Postgres:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a vector table that a run reaches only
// after layer-copies-1 is recorded, still in the old form and holding the
// transitional index an earlier build's setup created, runs every
// vector-keys-1 part again: the backfill deletes the layerless vector that
// two layers' copies hold rather than give it either layer, and the key part
// rebuilds the key and adds no transitional index, because layer-copies-1 is
// recorded. On SQLite the rebuild replaces vec_index, which takes the old
// index with it; on Postgres the key changes in place, and the layer-copies-1
// check that follows the re-run drops the index the table held. No
// transitional index remains, and a later run writes nothing.
func TestLayerCopies_VectorRerunAfterCopiesEndsWithoutTheIndex(t *testing.T) {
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
	const tenant = "c9339ace-3628-5d75-9fce-9131b6e93305"
	if got := copyRows(t, s, tenant); !strings.Contains(got, "B put=<nil>") {
		t.Fatalf("copies: %s", got)
	}
	v := sqliteOldVectors(t, path, []vkSeed{{tenant, "x", "1.0.0"}, {tenant, "onboarding/welcome", "1.0.0"}})
	if _, err := v.DB().Exec(`CREATE UNIQUE INDEX uq_vec_index_artifact_version ON vec_index(tenant_id, artifact_id, version)`); err != nil {
		t.Fatal(err)
	}
	target := VectorKeyTarget{Tables: []VectorTable{{Migrator: v, SharesDatabase: true}}}
	report, err := s.MigrateKeys(ctx, true, target)
	again, againErr := s.MigrateKeys(ctx, false, target)
	held, herr := tableCopiesChanges(ctx, v)
	got := fmt.Sprintf("ran=%v %v\nrows=%s key=%v index=%v %v\nagain=%d %v", report.Parts, err, vkRows(t, v.DB(), "vec_index"),
		vkKeyChanges(t, v), held, herr, len(again.Parts), againErr)
	want := "ran=[{vector-keys-1 [" + tenant + ": vector layers (1 assigned, 1 deleted) vec_index key]}] <nil>\n" +
		"rows=" + tenant + " org-defaults/onboarding/welcome@1.0.0 key=[] index=[] <nil>\nagain=0 <nil>"
	if got != want {
		t.Errorf("re-run after copies:\n%s\nwant:\n%s", got, want)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, "postgres-main.sql"))
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	if got := copyRows(t, p, "acme"); !strings.Contains(got, "B put=<nil>") {
		t.Fatalf("copies: %s", got)
	}
	pv := pgOldVectors(t, pgDatabase(t, ""), []vkSeed{{"acme", "x", "1.0.0"}, {"acme", "finance/ap/pay-invoice", "1.0.0"}})
	if _, err := pv.DB().Exec(`CREATE UNIQUE INDEX uq_vec_artifacts_artifact_version ON vec_artifacts(tenant_id, artifact_id, version)`); err != nil {
		t.Fatal(err)
	}
	ptarget := VectorKeyTarget{Tables: []VectorTable{{Migrator: pv, SeparateDatabase: true}}}
	report, err = p.MigrateKeys(ctx, true, ptarget)
	again, againErr = p.MigrateKeys(ctx, false, ptarget)
	held, herr = tableCopiesChanges(ctx, pv)
	var ran []string
	for _, pt := range report.Parts {
		ran = append(ran, fmt.Sprintf("%s%v", pt.Record, pt.Changes))
	}
	got = fmt.Sprintf("ran=%v %v\nrows=%s key=%v index=%v %v\nagain=%d %v", ran, err, vkRows(t, pv.DB(), "vec_artifacts"),
		vkKeyChanges(t, pv), held, herr, len(again.Parts), againErr)
	want = "ran=[vector-keys-1/acme[vector layers (1 assigned, 1 deleted)] vector-keys-1/globex[] vector-keys-1/key[vec_artifacts key] " +
		"layer-copies-1/vectors[vector transitional index]] <nil>\n" +
		"rows=acme org-defaults/finance/ap/pay-invoice@1.0.0 key=[] index=[] <nil>\nagain=0 <nil>"
	if got != want {
		t.Errorf("Postgres re-run after copies:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — every step of a layer-copies-1 part reports
// its failure and records nothing: a vector table that cannot begin its part,
// cannot report its index, or cannot commit; a store transaction that cannot
// begin; a refused part; and the commit hook.
func TestLayerCopies_PartStepFailuresAreReported(t *testing.T) {
	ctx := context.Background()
	steps := map[string]error{}
	s := openTestSQLite(t)
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	_, steps["table begin"] = s.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{failBegin: true}}}})
	_, steps["table index"] = s.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{failIndex: true}}}})
	_, steps["table commit"] = s.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{index: true, failCommit: true}}}})
	_, steps["table refused"] = s.MigrateKeys(ctx, false, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{index: true}}}})
	_, _, steps["shared begin"] = s.runLayerCopiesPart(ctx, true, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{failBegin: true}, SharesDatabase: true}}})
	_, steps["run table begin"] = runCopiesTable(ctx, "x", true, VectorTable{Migrator: &scriptedKeys{failBegin: true}}, nil)
	_, steps["run table index"] = runCopiesTable(ctx, "x", true, VectorTable{Migrator: &scriptedKeys{failIndex: true}}, nil)
	keyPartHook = func(string) error { return errStatementFault }
	_, _, steps["hook"] = s.runLayerCopiesPart(ctx, true, true, VectorKeyTarget{})
	keyPartHook = nil
	closed := openTestSQLite(t)
	_ = closed.Close()
	_, _, steps["record begin"] = closed.runLayerCopiesPart(ctx, true, false, VectorKeyTarget{})
	_, steps["closed check"] = closed.copiesChanges(ctx, VectorKeyTarget{})
	order := []string{"table begin", "table index", "table commit", "table refused", "shared begin", "run table begin", "run table index", "hook", "record begin", "closed check"}
	want := ""
	for _, name := range order {
		want += name + "=true "
	}
	if got := errNote(steps, order...); got != want {
		t.Errorf("SQLite steps that failed:\n%s\nwant:\n%s", got, want)
	}
	dropped := &scriptedKeys{index: true}
	report, err := s.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: dropped}}})
	if err != nil || dropped.dropped != 1 || len(report.Parts) != 1 {
		t.Errorf("separate table drop: %v %v dropped=%d", report.Parts, err, dropped.dropped)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, ""))
	pgSteps := map[string]error{}
	_, pgSteps["table begin"] = p.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{failBegin: true}, SeparateDatabase: true}}})
	_, pgSteps["table index"] = p.migrateCopies(ctx, []pgCopiesPart{{record: layerCopiesVectorsRecord, tables: []VectorTable{{Migrator: &scriptedKeys{failIndex: true}}}}}, nil, true)
	_, pgSteps["table run"] = p.migrateCopies(ctx, []pgCopiesPart{{record: layerCopiesVectorsRecord, tables: []VectorTable{{Migrator: &scriptedKeys{index: true, failCommit: true}}}}}, nil, true)
	_ = p.Close()
	_, pgSteps["closed check"] = p.migrateCopies(ctx, []pgCopiesPart{{record: layerCopiesPublicRecord}}, nil, true)
	_, _, pgSteps["closed run"] = p.runCopiesPart(ctx, pgCopiesPart{record: layerCopiesPublicRecord}, true, false)
	pgSteps["tenant creation"] = p.runTenantKeyParts(ctx, "org_x", "x")
	pgOrder := []string{"table begin", "table index", "table run", "closed check", "closed run", "tenant creation"}
	want = ""
	for _, name := range pgOrder {
		want += name + "=true "
	}
	if got := errNote(pgSteps, pgOrder...); got != want {
		t.Errorf("Postgres steps that failed:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a vector-keys-1 key part adds the
// transitional index beside a key change only while layer-copies-1 is not
// recorded, and a recorded layer-copies-1 is any of its records.
func TestLayerCopies_TransitionalIndexFollowsTheRecord(t *testing.T) {
	got := fmt.Sprintf("%v %v %v %v %v", withTransitionalIndex([]string{"k"}, false), withTransitionalIndex([]string{"k"}, true),
		withTransitionalIndex(nil, false), copiesRecorded([]string{"layer-keys-1", "layer-copies-1/acme"}), copiesRecorded([]string{"layer-copies-10"}))
	if want := "[k transitional index] [k] [] true false"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a tenant creation over a schema that an
// earlier failed creation left in the old form and that holds no manifest
// row runs the tenant's part of each key migration: layer-keys-1 adds the
// per-layer key with the transitional index, vector-keys-1 records itself,
// and layer-copies-1 drops the index again, so the new tenant stores copies.
func TestLayerCopies_TenantCreationOverAnOldSchema(t *testing.T) {
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	ctx := context.Background()
	p := openPG(t, pgDatabase(t, ""))
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	old := `CREATE SCHEMA org_initech;
		CREATE TABLE org_initech.manifests (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			content_hash TEXT NOT NULL, type TEXT NOT NULL, layer TEXT NOT NULL DEFAULT '', ingested_at TIMESTAMPTZ NOT NULL,
			PRIMARY KEY (tenant_id, artifact_id, version));`
	if _, err := p.db.Exec(old); err != nil {
		t.Fatal(err)
	}
	if err := p.CreateTenant(ctx, Tenant{ID: "initech", Name: "initech"}); err != nil {
		t.Fatal(err)
	}
	rows := copyRows(t, p, "initech")
	got := fmt.Sprintf("form=%s\nrows=%s", pgForm(t, p), rows)
	want := "form=layer-keys-1/initech=[] layer-keys-1/public=[] transitional=[] " +
		"records=[layer-copies-1/initech,layer-copies-1/public,layer-keys-1/initech,layer-keys-1/public,vector-keys-1/initech,vector-keys-1/key]\n" +
		"rows=A put=<nil> get=sha256:A <nil>; B put=<nil> get=sha256:B <nil>"
	if got != want {
		t.Errorf("tenant creation over an old schema:\n%s\nwant:\n%s", got, want)
	}
}

// oldOrgSchema creates the org schema of tenant in the form 0.7.0 wrote, as
// an earlier failed creation leaves it, with one manifest row of x@1.0.0 in
// layer team when rows is set.
func oldOrgSchema(t *testing.T, p *Postgres, tenant string, rows bool) {
	t.Helper()
	stmt := fmt.Sprintf(`CREATE SCHEMA org_%[1]s;
		CREATE TABLE org_%[1]s.manifests (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			content_hash TEXT NOT NULL, type TEXT NOT NULL, layer TEXT NOT NULL DEFAULT '', ingested_at TIMESTAMPTZ NOT NULL,
			PRIMARY KEY (tenant_id, artifact_id, version));`, tenant)
	if rows {
		stmt += fmt.Sprintf(`INSERT INTO org_%[1]s.manifests VALUES ('%[1]s', 'x', '1.0.0', 'h', 'agent', 'team', now());`, tenant)
	}
	if _, err := p.db.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

// Spec: §13.4 (Key migrations) — a tenant creation runs the tenant's part of
// each key migration before it writes the tenant's records, so a creation
// whose layer-copies-1 part fails writes no tenant, and the next creation
// runs the part and writes the tenant.
func TestLayerCopies_TenantCreationFailureLeavesNoTenant(t *testing.T) {
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	ctx := context.Background()
	t.Cleanup(func() { keyPartHook = nil })
	p := openPG(t, pgDatabase(t, ""))
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	oldOrgSchema(t, p, "initech", false)
	keyPartHook = func(record string) error {
		if record == KeyMigrationLayerCopies+"/initech" {
			return errors.New("killed")
		}
		return nil
	}
	failed := p.CreateTenant(ctx, Tenant{ID: "initech", Name: "initech"})
	keyPartHook = nil
	_, absent := p.GetTenant(ctx, "initech")
	afterFailure := pgForm(t, p)
	created := p.CreateTenant(ctx, Tenant{ID: "initech", Name: "initech"})
	_, present := p.GetTenant(ctx, "initech")
	got := fmt.Sprintf("failed=%v absent=%v\nafter failure=%s\ncreated=%v present=%v\nform=%s\nrows=%s",
		failed, errors.Is(absent, ErrTenantNotFound), afterFailure, created, present, pgForm(t, p), copyRows(t, p, "initech"))
	want := "failed=killed absent=true\n" +
		"after failure=layer-keys-1/initech=[] layer-keys-1/public=[] transitional=[\"org_initech\".uq_manifests_artifact_version] " +
		"records=[layer-copies-1/public,layer-keys-1/initech,layer-keys-1/public,vector-keys-1/initech,vector-keys-1/key]\n" +
		"created=<nil> present=<nil>\n" +
		"form=layer-keys-1/initech=[] layer-keys-1/public=[] transitional=[] " +
		"records=[layer-copies-1/initech,layer-copies-1/public,layer-keys-1/initech,layer-keys-1/public,vector-keys-1/initech,vector-keys-1/key]\n" +
		"rows=A put=<nil> get=sha256:A <nil>; B put=<nil> get=sha256:B <nil>"
	if got != want {
		t.Errorf("failed tenant creation:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a tenant creation over a schema in the old
// form that holds manifest rows cannot run the tenant's vector-keys-1 part,
// which reaches the vector store, so it refuses with
// config.layer_keys_migration_required, writes no tenant, and records neither
// that part nor the tenant's layer-copies-1 part. A start that may not change
// the store refuses as well. A run of the migrations then runs both parts,
// and the next creation writes the tenant, which stores copies.
func TestLayerCopies_TenantCreationOverAnOldSchemaWithRows(t *testing.T) {
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	ctx := context.Background()
	p := openPG(t, pgDatabase(t, ""))
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	oldOrgSchema(t, p, "globex", true)
	refused := p.CreateTenant(ctx, Tenant{ID: "globex", Name: "globex"})
	_, absent := p.GetTenant(ctx, "globex")
	afterRefusal := pgForm(t, p)
	_, startRefused := p.MigrateKeys(ctx, false, VectorKeyTarget{})
	report, migrateErr := p.MigrateKeys(ctx, true, VectorKeyTarget{})
	created := p.CreateTenant(ctx, Tenant{ID: "globex", Name: "globex"})
	_, present := p.GetTenant(ctx, "globex")
	kept, keptErr := p.GetManifest(ctx, "globex", "team", "x", "1.0.0")
	got := fmt.Sprintf("refused=%v absent=%v\nafter refusal=%s\nstart refused=%v\nmigrated=%v %v\ncreated=%v present=%v\nform=%s\nrows=%s\nteam x=%s %v",
		refused, errors.Is(absent, ErrTenantNotFound), afterRefusal, errors.Is(startRefused, ErrLayerKeysMigrationRequired),
		report.Parts, migrateErr, created, present, pgForm(t, p), copyRows(t, p, "globex"), kept.ContentHash, keptErr)
	want := "refused=store: a key migration must change the store: vector-keys-1/globex (vector_rekey entries) absent=true\n" +
		"after refusal=layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[\"org_globex\".uq_manifests_artifact_version] " +
		"records=[layer-copies-1/public,layer-keys-1/globex,layer-keys-1/public,vector-keys-1/key]\n" +
		"start refused=true\n" +
		"migrated=[{vector-keys-1/globex [vector_rekey entries]} {layer-copies-1/globex [\"org_globex\".uq_manifests_artifact_version]}] <nil>\n" +
		"created=<nil> present=<nil>\n" +
		"form=layer-keys-1/globex=[] layer-keys-1/public=[] transitional=[] " +
		"records=[layer-copies-1/globex,layer-copies-1/public,layer-keys-1/globex,layer-keys-1/public,vector-keys-1/globex,vector-keys-1/key]\n" +
		"rows=A put=<nil> get=sha256:A <nil>; B put=<nil> get=sha256:B <nil>\n" +
		"team x=h <nil>"
	if got != want {
		t.Errorf("tenant creation over an old schema with rows:\n%s\nwant:\n%s", got, want)
	}
}
