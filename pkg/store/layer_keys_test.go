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
	"testing"
	"time"
)

// loadSQLiteDump writes the SQL dump testdata/layerkeys/<name> into a fresh
// SQLite file and returns its path. The dump holds the tables in the form the
// release that wrote it created.
func loadSQLiteDump(t *testing.T, name string) string {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join("testdata", "layerkeys", name))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "podium.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(dump)); err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// sqliteForm renders the key of each keyed table, the transitional indexes,
// and the key-migration records of s.
func sqliteForm(t *testing.T, s *SQLite) string {
	t.Helper()
	ctx := context.Background()
	var parts []string
	for _, table := range []string{"manifests", "vector_pending", "semantic_overlap_records", "semantic_overlap_computations", "artifact_attestations"} {
		cols, exists, err := sqlitePrimaryKey(ctx, s.db, table)
		if err != nil {
			t.Fatal(err)
		}
		if exists {
			parts = append(parts, table+"("+strings.Join(cols, ",")+")")
		}
	}
	changes, err := sqliteLayerKeysChanges(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	parts = append(parts, "changes=["+strings.Join(changes, ",")+"]")
	transitional, err := sqliteCopiesIndexes(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	parts = append(parts, "transitional=["+strings.Join(transitional, ",")+"]")
	names, err := sqliteKeyMigrationRecords(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	var keyRecords []string
	for _, n := range names {
		if hasKeyMigrationPrefix(n) {
			keyRecords = append(keyRecords, n)
		}
	}
	sort.Strings(keyRecords)
	return strings.Join(append(parts, "records=["+strings.Join(keyRecords, ",")+"]"), " ")
}

// rowsView renders every manifest row of tenant with its layer.
func rowsView(t *testing.T, s Store, tenant string) string {
	t.Helper()
	rows, err := s.ListManifestsIncludingDeleted(context.Background(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Layer+"/"+r.ArtifactID+"@"+r.Version)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

const newSQLiteForm = "manifests(tenant_id,layer,artifact_id,version) vector_pending(tenant_id,layer,artifact_id,version) " +
	"semantic_overlap_records(tenant_id,owner_layer,owner_id,peer_layer,peer_id) semantic_overlap_computations(tenant_id,layer,artifact_id) " +
	"artifact_attestations(tenant_id,layer_id,artifact_id,version,predicate_type,instance,signer_issuer,signer_identity) changes=[] transitional=[]"

// Spec: §13.4 (Key migrations), §4.6 (Same-ID copies) — a store that the
// v0.7.0 registry wrote opens with the schema setup, which stays additive on
// its old tables; a run that may not change the store refuses with
// config.layer_keys_migration_required and writes nothing; a run that may
// migrates every keyed table in one part, keeps every row with its layer,
// gives an outbox row that records no layer its manifest's layer, and writes
// the part's record, and layer-copies-1 then drops the transitional unique
// indexes, after which a second run writes nothing and a second layer stores
// its own copy of an artifact version.
func TestLayerKeys_SQLiteFrom070(t *testing.T) {
	ctx := context.Background()
	path := loadSQLiteDump(t, "sqlite-0.7.0.sql")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("open the 0.7.0 store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	tenant := legacyTenant
	before := rowsView(t, s, tenant)
	if _, err := s.db.Exec(`INSERT INTO vector_pending (tenant_id, artifact_id, version, text, enqueued_at, next_retry_at)
		VALUES (?, 'onboarding/welcome', '1.0.0', 't', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`, tenant); err != nil {
		t.Fatal(err)
	}
	formBefore := sqliteForm(t, s)
	_, refused := s.MigrateKeys(ctx, false, VectorKeyTarget{})
	formRefused := sqliteForm(t, s)
	report, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	if err != nil {
		t.Fatal(err)
	}
	again, againErr := s.MigrateKeys(ctx, false, VectorKeyTarget{})
	keys, err := s.ListVectorPendingKeys(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.ListLayerManifests(ctx, tenant, "org-defaults", false)
	if err != nil || len(rec) == 0 {
		t.Fatalf("org-defaults rows: %v %v", rec, err)
	}
	rowsKept := rowsView(t, s, tenant) == before
	clash := rec[0]
	clash.Layer = "team-finance"
	clashErr := s.PutManifest(ctx, clash)

	var required *KeyMigrationRequiredError
	got := fmt.Sprintf("refused=%v same=%v\nreport=%v\nafter=%s\nrows kept=%v\noutbox=%v\nagain=%d %v\nclash=%v",
		errors.As(refused, &required) && errors.Is(refused, ErrLayerKeysMigrationRequired), formRefused == formBefore,
		len(report.Parts) == 3 && len(report.Parts[0].Changes) > 0 && len(report.Parts[2].Changes) == 2, sqliteForm(t, s), rowsKept,
		keys, len(again.Parts), againErr, clashErr)
	want := fmt.Sprintf("refused=true same=true\nreport=true\nafter=%s records=[layer-copies-1,layer-keys-1,vector-keys-1]\nrows kept=true\noutbox=[{org-defaults onboarding/welcome 1.0.0}]\nagain=0 <nil>\nclash=<nil>",
		newSQLiteForm)
	if got != want {
		t.Errorf("migration of the 0.7.0 store:\n%s\nwant:\n%s\nbefore: %s", got, want, formBefore)
	}
}

// Spec: §13.4 (Key migrations), §4.7.11 (Attestation storage) — a store that
// a release with attestation links wrote keeps each link, now under the layer
// of the manifest row that holds its version, and its outbox rows, overlap
// records are emptied for the startup pass, and the reads by layer address
// the migrated rows.
func TestLayerKeys_SQLiteFromMainWithLinks(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(loadSQLiteDump(t, "sqlite-main.sql"))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	var linkLayer string
	if err := s.db.QueryRow(`SELECT layer_id FROM artifact_attestations WHERE artifact_id = 'finance/close'`).Scan(&linkLayer); err != nil {
		t.Fatal(err)
	}
	links, err := s.ListAttestationLinks(ctx, "acme", LinkFilter{LayerID: "team-finance"})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := s.ListVectorPendingKeys(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].ArtifactID+keys[i].Version < keys[j].ArtifactID+keys[j].Version })
	overlaps, err := s.ListOverlapRecords(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetManifest(ctx, "acme", "team-finance", "finance/close", "2.0.0")
	_, otherErr := s.GetManifest(ctx, "acme", "org-defaults", "finance/close", "2.0.0")
	view := fmt.Sprintf("form=%s\nlink=%s %d\noutbox=%v\noverlaps=%d\nget=%s %v other=%v",
		sqliteForm(t, s), linkLayer, len(links), keys, len(overlaps), got.ContentHash, err, errors.Is(otherErr, ErrNotFound))
	want := "form=" + newSQLiteForm + " records=[layer-copies-1,layer-keys-1,vector-keys-1]\nlink=team-finance 1\n" +
		"outbox=[{org-defaults finance/ap/pay-invoice 1.0.0} {org-defaults finance/ap/pay-invoice 1.2.0} {team-finance finance/close 2.0.0}]\n" +
		"overlaps=0\nget=sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc <nil> other=true"
	if view != want {
		t.Errorf("migration of the store with links:\n%s\nwant:\n%s", view, want)
	}
}

// Spec: §13.4 (Key migrations) — a run killed inside the part leaves the old
// tables and no record, because the part is one transaction, and the next
// run migrates the store.
func TestLayerKeys_SQLiteKilledRunResumes(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(loadSQLiteDump(t, "sqlite-0.7.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	before := sqliteForm(t, s)
	keyPartHook = func(string) error { return errors.New("killed") }
	_, killed := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	keyPartHook = nil
	afterKill := sqliteForm(t, s)
	_, err = s.MigrateKeys(ctx, true, VectorKeyTarget{})
	got := fmt.Sprintf("killed=%v unchanged=%v resumed=%v %s", killed, afterKill == before, err, sqliteForm(t, s))
	want := "killed=killed unchanged=true resumed=<nil> " + newSQLiteForm + " records=[layer-copies-1,layer-keys-1,vector-keys-1]"
	if got != want {
		t.Errorf("killed run:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — on SQLite a second run waits up to the busy
// timeout while the first holds its part's transaction, then fails without
// writing; a later run finds the record and writes nothing.
func TestLayerKeys_SQLiteSecondRunFailsAfterTheBusyTimeout(t *testing.T) {
	ctx := context.Background()
	path := loadSQLiteDump(t, "sqlite-0.7.0.sql")
	first, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	second, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	inPart, release := make(chan struct{}), make(chan struct{})
	keyPartHook = func(record string) error {
		if record != KeyMigrationLayerKeys {
			return nil
		}
		close(inPart)
		<-release
		return nil
	}
	t.Cleanup(func() { keyPartHook = nil })
	var wg sync.WaitGroup
	var firstErr error
	wg.Add(1)
	go func() { defer wg.Done(); _, firstErr = first.MigrateKeys(ctx, true, VectorKeyTarget{}) }()
	<-inPart
	start := time.Now()
	_, secondErr := second.MigrateKeys(ctx, true, VectorKeyTarget{})
	waited := time.Since(start)
	close(release)
	wg.Wait()
	keyPartHook = nil
	later, laterErr := second.MigrateKeys(ctx, true, VectorKeyTarget{})
	got := fmt.Sprintf("first=%v second locked=%v waited>=4s=%v later=%d %v", firstErr,
		secondErr != nil && strings.Contains(secondErr.Error(), "locked"), waited >= 4*time.Second, len(later.Parts), laterErr)
	if want := "first=<nil> second locked=true waited>=4s=true later=0 <nil>"; got != want {
		t.Errorf("concurrent SQLite runs: %s (second: %v), want %s", got, secondErr, want)
	}
}

// Spec: §13.4 (Key migrations) — a new store, which the schema setup creates
// in the per-layer form with no transitional index, needs no change, so a run
// that may not change the store writes only the record of each part,
// layer-copies-1 included.
func TestLayerKeys_SQLiteNewStoreWritesOnlyTheRecord(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	report, err := s.MigrateKeys(context.Background(), false, VectorKeyTarget{})
	got := fmt.Sprintf("%v %v %s", report.Parts, err, sqliteForm(t, s))
	if want := "[{layer-keys-1 []} {vector-keys-1 []} {layer-copies-1 []}] <nil> " + newSQLiteForm + " records=[layer-copies-1,layer-keys-1,vector-keys-1]"; got != want {
		t.Errorf("new store: %s, want %s", got, want)
	}
}

// Spec: §13.4 (Key migrations), §6.10 — a store that records a key migration
// this build does not know is refused with config.store_from_newer_release,
// whatever the caller allows, and the refusal writes nothing.
func TestLayerKeys_RefusesAStoreFromANewerRelease(t *testing.T) {
	ctx := context.Background()
	for _, record := range []string{"layer-copies-2", "layer-copies-2/acme", "vector-keys-2/acme", "layer-keys-2"} {
		for name, s := range map[string]Store{"memory": NewMemory(), "sqlite": openTestSQLite(t)} {
			if err := s.SetDataMigrationApplied(ctx, record, true); err != nil {
				t.Fatal(err)
			}
			_, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
			var newer *NewerReleaseError
			recorded, rerr := s.DataMigrationApplied(ctx, KeyMigrationLayerKeys)
			if !errors.As(err, &newer) || !errors.Is(err, ErrStoreFromNewerRelease) || strings.Join(newer.Records, ",") != record ||
				recorded || rerr != nil {
				t.Errorf("%s with %s: err=%v layer-keys-1 recorded=%v %v; want the refusal naming %s and no record", name, record, err, recorded, rerr, record)
			}
		}
	}
}

// openTestSQLite opens a fresh SQLite store in a temporary directory.
func openTestSQLite(t *testing.T) *SQLite {
	t.Helper()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// Spec: §13.4 (Key migrations), §6.10 — the refusals name every part and
// record they refuse over, and unwrap to their §6.10 sentinels.
func TestLayerKeys_RefusalTexts(t *testing.T) {
	required := &KeyMigrationRequiredError{Parts: []KeyPart{{Record: "layer-keys-1/acme", Changes: []string{"manifests key", "idx_deps_from"}}}}
	newer := &NewerReleaseError{Records: []string{"layer-copies-1", "vector-keys-1/acme"}}
	got := fmt.Sprintf("%v|%v|%v|%v", required, errors.Is(required, ErrLayerKeysMigrationRequired), newer, errors.Is(newer, ErrStoreFromNewerRelease))
	want := "store: a key migration must change the store: layer-keys-1/acme (manifests key, idx_deps_from)|true|" +
		"store: the store records a key migration or a rollback floor this build does not know: layer-copies-1, vector-keys-1/acme|true"
	if got != want {
		t.Errorf("refusal texts:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a run whose store cannot be read fails
// without recording a part: a closed store, a cancelled run, and a store
// whose outbox table is gone, on SQLite and on Postgres.
func TestLayerKeys_ReadFailuresRecordNothing(t *testing.T) {
	ctx := context.Background()
	closed := openTestSQLite(t)
	_ = closed.Close()
	_, closedErr := closed.MigrateKeys(ctx, true, VectorKeyTarget{})
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, cancelErr := openTestSQLite(t).MigrateKeys(cancelled, true, VectorKeyTarget{})
	broken := openTestSQLite(t)
	if _, err := broken.db.Exec(`DROP TABLE vector_pending`); err != nil {
		t.Fatal(err)
	}
	_, brokenErr := broken.MigrateKeys(ctx, true, VectorKeyTarget{})
	recorded, err := broken.DataMigrationApplied(ctx, KeyMigrationLayerKeys)
	if closedErr == nil || cancelErr == nil || brokenErr == nil || !strings.Contains(brokenErr.Error(), "check layer-keys-1") || err != nil || recorded {
		t.Errorf("SQLite: closed=%v cancelled=%v broken=%v recorded=%v %v", closedErr, cancelErr, brokenErr, recorded, err)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, "postgres-main.sql"))
	if _, err := p.db.Exec(`DROP TABLE public.vector_pending`); err != nil {
		t.Fatal(err)
	}
	_, pgErr := p.MigrateKeys(ctx, true, VectorKeyTarget{})
	_, names, err := pgKeyMigrationRecords(ctx, p.db)
	var keyRecords []string
	for _, n := range names {
		if hasKeyMigrationPrefix(n) {
			keyRecords = append(keyRecords, n)
		}
	}
	q := openPG(t, pgDatabase(t, ""))
	_ = q.Close()
	_, pgClosed := q.MigrateKeys(ctx, true, VectorKeyTarget{})
	if pgErr == nil || !strings.Contains(pgErr.Error(), "check layer-keys-1/acme") || err != nil || len(keyRecords) != 0 || pgClosed == nil {
		t.Errorf("Postgres: broken=%v records=%v %v closed=%v", pgErr, keyRecords, err, pgClosed)
	}
}

// Spec: §13.4 (Key migrations) — a store whose keys are in the new form and
// whose dependency index is missing needs a change: a run that may not change
// the store refuses, naming the index, and a run that may creates it. A
// transitional unique index that is absent is no change, because the setup
// creates none and layer-copies-1 drops it.
func TestLayerKeys_MissingIndexesAreChanges(t *testing.T) {
	ctx := context.Background()
	s := openTestSQLite(t)
	for _, stmt := range []string{`DROP INDEX ` + depsFromIndex} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, refused := s.MigrateKeys(ctx, false, VectorKeyTarget{})
	report, err := s.MigrateKeys(ctx, true, VectorKeyTarget{})
	got := fmt.Sprintf("refused=%v\nran=%v %v\nform=%s", refused, report.Parts, err, sqliteForm(t, s))
	want := "refused=store: a key migration must change the store: layer-keys-1 (idx_deps_from)\n" +
		"ran=[{layer-keys-1 [idx_deps_from]} {vector-keys-1 []} {layer-copies-1 []}] <nil>\n" +
		"form=" + newSQLiteForm + " records=[layer-copies-1,layer-keys-1,vector-keys-1]"
	if got != want {
		t.Errorf("missing indexes:\n%s\nwant:\n%s", got, want)
	}
}
