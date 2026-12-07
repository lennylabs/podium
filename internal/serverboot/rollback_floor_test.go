package serverboot

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// floorRecorded reports whether the fixture's store holds this build's floor
// record, read without the store so that the read writes nothing.
func (f *bootFixture) floorRecorded(t *testing.T) bool {
	t.Helper()
	var n int
	if err := f.openRawSQLite(t).QueryRow(`SELECT COUNT(*) FROM data_migrations WHERE name = ?`, store.FloorRecord()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// dropRecords deletes the named data-migration records of the fixture's store.
func (f *bootFixture) dropRecords(t *testing.T, names ...string) {
	t.Helper()
	db := f.openRawSQLite(t)
	for _, name := range names {
		if _, err := db.Exec(`DELETE FROM data_migrations WHERE name = ?`, name); err != nil {
			t.Fatal(err)
		}
	}
}

// sqliteFileObjects lists the tables, indexes, and data-migration records of
// the SQLite file at path, read without the store.
func sqliteFileObjects(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var out []string
	for _, q := range []string{`SELECT type || ':' || name FROM sqlite_master ORDER BY type, name`, `SELECT name FROM data_migrations ORDER BY name`} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		_ = rows.Close()
	}
	return strings.Join(out, ",")
}

// Spec: §13.4 (Rollback floors) — a start records the build's floor before
// it serves, and a later start leaves the record as it is.
func TestRun_StartRecordsTheRollbackFloor(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	first := f.floorRecorded(t)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if !first || !f.floorRecorded(t) {
		t.Errorf("floor recorded after the first start %v, after the second %v; want both", first, f.floorRecorded(t))
	}
}

// Spec: §13.4 (Rollback floors), §13.2.3 — a start that a refusal before the
// stored-value rewrite ends records no floor: one refused because the
// identity provider it ran with is gone, and one refused because the store
// holds rows the rewrite has not recorded and needs sign-stored-rows.
func TestRun_RefusedStartRecordsNoRollbackFloor(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	t.Setenv("PODIUM_IDENTITY_PROVIDER", "trusted-headers")
	if _, err := f.boot(t); err != nil {
		t.Fatalf("trusted-headers start: %v", err)
	}
	f.dropRecords(t, store.FloorRecord())
	t.Setenv("PODIUM_IDENTITY_PROVIDER", "")
	_, identity := f.boot(t)
	afterIdentity := f.floorRecorded(t)

	t.Setenv("PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL", "true")
	f.dropRecords(t, store.DataMigrationContentHashFraming)
	_, unmigrated := f.boot(t)
	afterUnmigrated := f.floorRecorded(t)

	got := fmt.Sprintf("identity=%v floor=%v unmigrated=%v floor=%v",
		identity != nil && strings.Contains(identity.Error(), "config.identity_provider_removed"), afterIdentity,
		unmigrated != nil && strings.Contains(unmigrated.Error(), "sign-stored-rows"), afterUnmigrated)
	if want := "identity=true floor=false unmigrated=true floor=false"; got != want {
		t.Errorf("%s, want %s\nidentity: %v\nunmigrated: %v", got, want, identity, unmigrated)
	}
}

// Spec: §13.4 (Rollback floors), §6.10 — over a store that records a floor
// above the build's floor level, a start, layer-keys migrate, sign-stored-rows
// and its dry run, and the SCIM user deletion are refused with
// config.store_from_newer_release naming the floor, the build's floor level,
// and the restore, and the store file keeps its tables, indexes, and records.
//
// Matrix: §6.10 (config.store_from_newer_release)
func TestRun_StoreAboveTheFloorLevelIsRefusedEverywhere(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if _, err := f.openRawSQLite(t).Exec(`INSERT INTO data_migrations (name, applied_at) VALUES ('rollback-floor/99.0.0', '2026-12-06T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	before := sqliteFileObjects(t, f.sqlitePath)

	_, start := f.boot(t)
	var out bytes.Buffer
	keys := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	_, dry := runCommand(t, "--dry-run")
	_, run := runCommand(t)
	scim := RunSCIMUsers(context.Background(), []string{"--org", "default", "--delete", "u1"}, &out)

	for name, err := range map[string]error{"start": start, "layer-keys": keys, "dry run": dry, "run": run, "scim": scim} {
		msg := fmt.Sprint(err)
		if err == nil || !strings.HasPrefix(msg, "config.store_from_newer_release: ") || !strings.Contains(msg, "rollback floor 99.0.0") ||
			!strings.Contains(msg, "floor level "+store.FloorLevel) || !strings.Contains(msg, "restore the backup taken before the upgrade") {
			t.Errorf("%s: %v; want the floor refusal", name, err)
		}
	}
	if after := sqliteFileObjects(t, f.sqlitePath); after != before {
		t.Errorf("the refused runs changed the store:\n%s\nwant:\n%s", after, before)
	}
}

// Spec: §13.4 (Rollback floors) — layer-keys migrate records the floor with
// the first part it commits and records none when it commits no part.
func TestLayerKeysMigrate_RecordsTheFloorWithItsFirstPart(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	var out bytes.Buffer
	f.dropRecords(t, store.FloorRecord())
	noPart := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	afterNoPart := f.floorRecorded(t)
	f.dropRecords(t, store.KeyMigrationLayerCopies)
	onePart := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	got := fmt.Sprintf("no part=%v floor=%v one part=%v floor=%v", noPart, afterNoPart, onePart, f.floorRecorded(t))
	if want := "no part=<nil> floor=false one part=<nil> floor=true"; got != want {
		t.Errorf("%s, want %s\n%s", got, want, out.String())
	}
}

// Spec: §13.4 (Rollback floors) — sign-stored-rows records the floor before
// its first write: its dry run, a run refused because the plan changed, and
// a run that writes nothing record none, and a run that writes the completion
// record records the floor first.
func TestSignStoredRows_RecordsTheFloorBeforeItsFirstWrite(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	f.dropRecords(t, store.FloorRecord())
	_, nothing := runCommand(t)
	afterNothing := f.floorRecorded(t)

	f.dropRecords(t, store.DataMigrationContentHashFraming)
	_, dry := runCommand(t, "--dry-run")
	afterDry := f.floorRecorded(t)
	_, changed := runCommand(t, "--plan-digest", "sha256:"+strings.Repeat("0", 64))
	afterChanged := f.floorRecorded(t)
	_, run := runCommand(t)
	got := fmt.Sprintf("nothing=%v floor=%v dry=%v floor=%v changed=%v floor=%v run=%v floor=%v",
		nothing, afterNothing, dry, afterDry, errors.Is(changed, ErrSignStoredRowsPlanChanged), afterChanged, run, f.floorRecorded(t))
	if want := "nothing=<nil> floor=false dry=<nil> floor=false changed=true floor=false run=<nil> floor=true"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// failingFloorStore fails every data-migration write.
type failingFloorStore struct{}

func (failingFloorStore) SetDataMigrationApplied(context.Context, string, bool) error {
	return errors.New("store down")
}

// Spec: §13.4 (Rollback floors), §6.10 — the floor refusal names the floor or
// the record, the build's floor level and version, and the remedies; any
// other open failure keeps its operation prefix; a floor that cannot be
// recorded fails the run.
func TestOpenStoreError_Texts(t *testing.T) {
	high := OpenStoreError("postgres", "open store", &store.FloorError{Highest: "0.9.0", Level: "0.8.0"})
	bad := OpenStoreError("postgres", "open store", &store.FloorError{Unparsable: []string{"rollback-floor/next"}, Level: "0.8.0"})
	other := OpenStoreError("postgres", "open store", errors.New("dial"))
	record := recordRollbackFloor(context.Background(), failingFloorStore{})
	for _, c := range []struct {
		err  error
		want []string
	}{
		{high, []string{"config.store_from_newer_release: the store postgres records the rollback floor 0.9.0, above this build's floor level 0.8.0 (podium ", "a release at or above 0.9.0 has written it", "run a release at or above 0.9.0, or restore the backup", "this run wrote nothing"}},
		{bad, []string{"records the floor record rollback-floor/next, whose version does not parse as MAJOR.MINOR.PATCH; this build's floor level is 0.8.0 (podium ", "a release this build does not know has written it", "run the release that recorded it, or restore the backup"}},
		{other, []string{"open store: dial"}},
		{record, []string{"rollback floor: record " + store.FloorRecord() + ": store down"}},
	} {
		for _, w := range c.want {
			if !strings.Contains(fmt.Sprint(c.err), w) {
				t.Errorf("%v: want %q", c.err, w)
			}
		}
		if c.err == bad && strings.Contains(bad.Error(), "above") {
			t.Errorf("%v: a record that does not parse is above nothing", bad)
		}
	}
}

// Spec: §13.4 (Rollback floors) — when sign-stored-rows cannot record its
// floor, it writes no row and no completion record, holds the record back,
// and reports the failure as the run's record error.
func TestRehashApply_FloorFailureStopsEveryWrite(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	calls := 0
	d := rehashDeps{Store: st, BeforeFirstWrite: func(context.Context) error {
		calls++
		return errors.New("store down")
	}}
	counts, held := applyRehash(ctx, d, nil, false)
	recorded, err := st.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	a := &rehashApplier{deps: d}
	first, second := a.beforeWrite(ctx), a.write(ctx, rehashRow{}, "")
	got := fmt.Sprintf("held=%v recordErr=%v completion=%v %v hook calls=%d applier=%v %v held=%v",
		held, counts.recordErr, recorded, err, calls, first, second, a.held)
	if want := "held=true recordErr=store down completion=false <nil> hook calls=2 applier=false false held=true"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Spec: §13.4 (Rollback floors) — a start that commits no key-migration part,
// because every part is recorded, records the floor before it serves.
func TestRun_StartWithoutAKeyPartRecordsTheFloor(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	f.dropRecords(t, store.FloorRecord())
	logs, err := f.boot(t)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if strings.Contains(logs, "key migration part") || !f.floorRecorded(t) {
		t.Errorf("second start committed a part or recorded no floor (recorded %v)\n%s", f.floorRecorded(t), logs)
	}
}

// Spec: §13.4 (Rollback floors), §13.4 (stored-signature refusal) — a start
// that the content-hash rewrite refuses during its planning, because the
// rewrite would strand a stored signature, records no floor.
func TestRun_StrandedSignatureRefusalRecordsNoFloor(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	f.dropRecords(t, store.FloorRecord())
	t.Setenv("PODIUM_SIGN", "none")
	_, err := f.boot(t)
	if err == nil || !strings.Contains(err.Error(), "PODIUM_SIGN=none") {
		t.Fatalf("run = %v, want a refusal naming PODIUM_SIGN=none", err)
	}
	if f.floorRecorded(t) {
		t.Errorf("a start refused before any rewrite wrote recorded %s", store.FloorRecord())
	}
}

// Spec: §13.4 (Rollback floors) — a start whose listener does not bind, over a
// store outside the signing key's directory that records no completed
// rewrite, runs no rewrite and is refused with the bind error, and it
// records no floor.
func TestRun_UnboundStartRecordsNoFloor(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	t.Setenv("PODIUM_LAYER_PATH", "")
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	f.dropRecords(t, store.FloorRecord(), store.DataMigrationContentHashFraming)
	held := f.holdBind(t)
	_, err := f.boot(t)
	f.releaseBind(t, held)
	if err == nil || !strings.Contains(err.Error(), "serve: bind") {
		t.Fatalf("run = %v, want the bind error", err)
	}
	if f.floorRecorded(t) {
		t.Errorf("a start refused for its bind recorded %s", store.FloorRecord())
	}
}

// manifestRowsView renders every manifest row's key, content hash,
// signature, and package digest, read without the store.
func (f *bootFixture) manifestRowsView(t *testing.T) string {
	t.Helper()
	rows, err := f.openRawSQLite(t).Query(`SELECT tenant_id, layer, artifact_id, version, content_hash, signature, package_digest
		FROM manifests ORDER BY tenant_id, layer, artifact_id, version`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var tenant, layer, id, version, hash, signature, digest string
		if err := rows.Scan(&tenant, &layer, &id, &version, &hash, &signature, &digest); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join([]string{tenant, layer, id, version, hash, signature, digest}, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

// Spec: §13.4 (Rollback floors) — a start whose floor record cannot be
// written, over a store whose rows the content-hash rewrite would rewrite
// and whose package digest fill is pending, exits with the record error
// before either pass changes a row: the rewrite records the floor before its
// first write, and the start records it again before the fill.
func TestRun_FloorWriteFailureStopsTheRewriteAndTheFill(t *testing.T) {
	f := newBootFixture(t)
	pinIdentityEnv(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db := f.openRawSQLite(t)
	for _, stmt := range []string{
		`UPDATE manifests SET package_digest = ''`,
		`DELETE FROM data_migrations WHERE name IN ('` + store.FloorRecord() + `', '` + store.DataMigrationPackageDigest + `')`,
		`CREATE TRIGGER refuse_floor BEFORE INSERT ON data_migrations WHEN NEW.name LIKE 'rollback-floor/%'
			BEGIN SELECT RAISE(ABORT, 'floor write refused'); END`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	before := f.manifestRowsView(t)
	_, err := f.boot(t)
	after := f.manifestRowsView(t)
	if err == nil || !strings.Contains(err.Error(), "rollback floor: record "+store.FloorRecord()) || !strings.Contains(err.Error(), "floor write refused") {
		t.Fatalf("run = %v, want the floor record error", err)
	}
	if before == "" || after != before {
		t.Errorf("a pass changed rows although the floor was not recorded:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
