package serverboot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testpg"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
)

// markerRecorded reports whether the fixture's store holds the audit marker,
// read without the store so the read writes nothing.
func (f *bootFixture) markerRecorded(t *testing.T) bool {
	t.Helper()
	return f.migrationRecorded(t, store.DeploymentMarkerAuditSchema2)
}

// migrationRecorded reports whether the fixture's store, SQLite or Postgres,
// holds the data-migration record name, read through a raw handle.
func (f *bootFixture) migrationRecorded(t *testing.T, name string) bool {
	t.Helper()
	var n int
	if f.postgresDSN == "" {
		if err := f.openRawSQLite(t).QueryRow(`SELECT COUNT(*) FROM data_migrations WHERE name = ?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	db, err := sql.Open("postgres", f.postgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`SELECT COUNT(*) FROM public.data_migrations WHERE name = $1`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// openFixtureStore opens the fixture's store, SQLite or Postgres.
func (f *bootFixture) openFixtureStore(t *testing.T) store.Store {
	t.Helper()
	var st store.Store
	var err error
	if f.postgresDSN == "" {
		st, err = store.OpenSQLite(f.sqlitePath)
	} else {
		st, err = store.OpenPostgres(f.postgresDSN)
	}
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// auditSchemaFixtures returns the boot fixture of each store that §11 names
// for the audit schema start tests: SQLite, and Postgres on a database of
// the test's own when PODIUM_POSTGRES_DSN is set. The Postgres case skips
// without it.
func auditSchemaFixtures() map[string]func(t *testing.T) *bootFixture {
	return map[string]func(t *testing.T) *bootFixture{
		"sqlite": newBootFixture,
		"postgres": func(t *testing.T) *bootFixture {
			// testpg reads the DSN before the fixture clears it.
			dsn := testpg.Database(t)
			f := newBootFixture(t)
			f.postgresDSN = dsn
			t.Setenv("PODIUM_REGISTRY_STORE", "postgres")
			t.Setenv("PODIUM_POSTGRES_DSN", dsn)
			// The standard deployment defaults select OpenAI embeddings,
			// which this boot does not need.
			t.Setenv("PODIUM_EMBEDDING_PROVIDER", "none")
			return f
		},
	}
}

// auditVersions returns, for each record of the fixture's audit file, its
// schema_version and the digits of its hash, as "v<version>/<digits>".
func (f *bootFixture) auditVersions(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.auditPath)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r struct {
			SchemaVersion int    `json:"schema_version"`
			Hash          string `json:"hash"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		out = append(out, fmt.Sprintf("v%d/%d", r.SchemaVersion, len(r.Hash)))
	}
	return out
}

// lastVersion returns the version entry of the file's last record.
func (f *bootFixture) lastVersion(t *testing.T) string {
	t.Helper()
	v := f.auditVersions(t)
	return v[len(v)-1]
}

// verifyAudit fails the test when the fixture's audit file does not verify.
func (f *bootFixture) verifyAudit(t *testing.T) {
	t.Helper()
	sink, err := audit.NewFileSink(f.auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Verify(context.Background()); err != nil {
		t.Fatalf("audit file does not verify: %v", err)
	}
}

// bootLoad runs one start that serves a load_artifact request, so the start
// appends at least one audit record.
func (f *bootFixture) bootLoad(t *testing.T) (string, error) {
	t.Helper()
	return f.bootWith(t, func() { f.loadStatus(t) })
}

// upgradedStore makes the fixture's store one that an earlier release
// started: it holds a data-migration record and no manifest row.
func (f *bootFixture) upgradedStore(t *testing.T) {
	t.Helper()
	st := f.openFixtureStore(t)
	if err := st.SetDataMigrationApplied(context.Background(), store.DataMigrationContentHashFraming, true); err != nil {
		t.Fatal(err)
	}
	if c, ok := st.(io.Closer); ok {
		_ = c.Close()
	}
}

// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors), §11 (Audit
// schema version tests) — on SQLite and on Postgres, a start on a new store
// writes v2 records with 96-digit hashes and records the marker, and a later
// start keeps v2.
func TestAuditSchema_NewStoreStartsV2(t *testing.T) {
	for name, fixture := range auditSchemaFixtures() {
		t.Run(name, func(t *testing.T) { auditSchemaNewStoreStartsV2(t, fixture(t)) })
	}
}

func auditSchemaNewStoreStartsV2(t *testing.T, f *bootFixture) {
	logs, err := f.bootLoad(t)
	if err != nil {
		t.Fatalf("boot: %v\n%s", err, logs)
	}
	first := f.lastVersion(t)
	if _, err := f.bootLoad(t); err != nil {
		t.Fatal(err)
	}
	f.verifyAudit(t)
	got := fmt.Sprintf("first=%s marker=%v logged=%v after restart=%s", first, f.markerRecorded(t),
		strings.Contains(logs, "audit records use schema version 2"), f.lastVersion(t))
	if want := "first=v2/96 marker=true logged=true after restart=v2/96"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Spec: §8.6 (Audit schema version), §11 (Audit schema version tests) — on
// SQLite and on Postgres, an upgraded store with no artifact keeps v1 and
// records no marker; PODIUM_AUDIT_SCHEMA=2 moves it to v2 and records the
// marker, so a start without the setting keeps v2; the first v2 record links
// to the last v1 record with 64 digits and the file verifies.
func TestAuditSchema_UpgradedStoreAndTheSetting(t *testing.T) {
	for name, fixture := range auditSchemaFixtures() {
		t.Run(name, func(t *testing.T) { auditSchemaUpgradedStoreAndTheSetting(t, fixture(t)) })
	}
}

func auditSchemaUpgradedStoreAndTheSetting(t *testing.T, f *bootFixture) {
	f.upgradedStore(t)
	if logs, err := f.bootLoad(t); err != nil {
		t.Fatalf("boot: %v\n%s", err, logs)
	}
	upgraded := fmt.Sprintf("%s marker=%v", f.lastVersion(t), f.markerRecorded(t))
	t.Setenv("PODIUM_AUDIT_SCHEMA", "2")
	if _, err := f.bootLoad(t); err != nil {
		t.Fatal(err)
	}
	set := fmt.Sprintf("%s marker=%v", f.lastVersion(t), f.markerRecorded(t))
	t.Setenv("PODIUM_AUDIT_SCHEMA", "")
	if _, err := f.bootLoad(t); err != nil {
		t.Fatal(err)
	}
	f.verifyAudit(t)
	got := fmt.Sprintf("upgraded %s; set %s; removed %s", upgraded, set, f.lastVersion(t))
	if want := "upgraded v1/64 marker=false; set v2/96 marker=true; removed v2/96"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	versions := strings.Join(f.auditVersions(t), " ")
	if !strings.Contains(versions, "v1/64 v2/96") {
		t.Errorf("no v1 record is followed by a v2 record: %s", versions)
	}
}

// Spec: §8.6 (Audit schema version), §11 (Audit schema version tests) — on
// SQLite and on Postgres, an upgraded store whose file destination ends with
// a v2 record writes v2 and records the marker.
func TestAuditSchema_RaisedByTheFile(t *testing.T) {
	for name, fixture := range auditSchemaFixtures() {
		t.Run(name, func(t *testing.T) { auditSchemaRaisedByTheFile(t, fixture(t)) })
	}
}

func auditSchemaRaisedByTheFile(t *testing.T, f *bootFixture) {
	f.upgradedStore(t)
	s, err := audit.OpenFile(f.auditPath, audit.OpenOptions{SchemaVersion: audit.SchemaVersion2})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(context.Background(), audit.Event{Type: audit.EventDomainLoaded}); err != nil {
		t.Fatal(err)
	}
	if logs, err := f.bootLoad(t); err != nil {
		t.Fatalf("boot: %v\n%s", err, logs)
	}
	if got := fmt.Sprintf("%s marker=%v", f.lastVersion(t), f.markerRecorded(t)); got != "v2/96 marker=true" {
		t.Errorf("%s, want v2/96 marker=true", got)
	}
}

// Spec: §8.6 (Audit schema version), §11 (Audit schema version tests) — on
// SQLite and on Postgres, sign-stored-rows and layer-keys migrate run on a
// new store before the first start record the marker with the floor, so the
// first start writes v2.
func TestAuditSchema_CommandsBeforeTheFirstStart(t *testing.T) {
	for backend, fixture := range auditSchemaFixtures() {
		for name, run := range map[string]func(t *testing.T) error{
			"sign-stored-rows": func(t *testing.T) error { _, err := runCommand(t); return err },
			"layer-keys":       func(t *testing.T) error { return runLayerKeys(context.Background(), []string{"migrate"}, io.Discard) },
		} {
			t.Run(backend+"/"+name, func(t *testing.T) { auditSchemaCommandBeforeTheFirstStart(t, fixture(t), name, run) })
		}
	}
}

func auditSchemaCommandBeforeTheFirstStart(t *testing.T, f *bootFixture, name string, run func(t *testing.T) error) {
	if err := run(t); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	before := fmt.Sprintf("floor=%v marker=%v", f.floorRecorded(t), f.markerRecorded(t))
	if logs, err := f.bootLoad(t); err != nil {
		t.Fatalf("boot: %v\n%s", err, logs)
	}
	got := fmt.Sprintf("%s first start %s", before, f.lastVersion(t))
	if want := "floor=true marker=true first start v2/96"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Spec: §13.12 — PODIUM_AUDIT_SCHEMA takes 2 or no value; 1, white space,
// and any other value refuse the start with config.invalid naming it.
func TestAuditSchema_SettingRefusals(t *testing.T) {
	newBootFixture(t)
	for _, raw := range []string{"1", " ", "3", " 2"} {
		t.Setenv("PODIUM_AUDIT_SCHEMA", raw)
		_, err := loadBootConfig()
		if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: PODIUM_AUDIT_SCHEMA") {
			t.Errorf("%q: %v, want config.invalid naming PODIUM_AUDIT_SCHEMA", raw, err)
		}
	}
	t.Setenv("PODIUM_AUDIT_SCHEMA", "1")
	cfg := &Config{}
	cfg.auditSchema, cfg.auditSchemaErr = audit.ParseSchemaSetting("1")
	if errs := cfg.SettingErrors(); len(errs) == 0 {
		t.Error("SettingErrors reports no refusal of PODIUM_AUDIT_SCHEMA=1")
	}
}

// markerReadFault is a store whose marker cannot be read.
type markerReadFault struct{}

func (markerReadFault) NewAtOpen() bool { return false }
func (markerReadFault) DataMigrationApplied(context.Context, string) (bool, error) {
	return false, errors.New("store down")
}

// Spec: §8.6 (Audit schema version) — a marker that cannot be read refuses
// the run rather than lowering its version.
func TestAuditSchema_MarkerReadFailure(t *testing.T) {
	if _, err := auditSchemaAtOpen(context.Background(), markerReadFault{}, &Config{}); err == nil || !strings.Contains(err.Error(), store.DeploymentMarkerAuditSchema2) {
		t.Errorf("auditSchemaAtOpen = %v, want an error naming the marker", err)
	}
}

// Spec: §8.6 (Link lengths and version regressions) — a serving registry
// whose file destination holds a v1 record that chains from a v2 record
// appends one audit.version_regressed event naming it, logs a warning, and
// appends no audit.gap_detected event; a restart appends no second event.
// The fixture's v1 record is what a 0.8.0 writer appends after a v2 record.
func TestAuditSchema_ServingRegistryRecordsARegression(t *testing.T) {
	f := newBootFixture(t)
	fixture, err := os.ReadFile("testdata/audit-version-regression.log")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.auditPath, fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS", "3600")
	waitForRegression := func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			data, _ := os.ReadFile(f.auditPath)
			if strings.Contains(string(data), string(audit.EventAuditVersionRegressed)) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("the registry appended no audit.version_regressed event")
	}
	logs, err := f.bootWith(t, waitForRegression)
	if err != nil {
		t.Fatalf("boot: %v\n%s", err, logs)
	}
	if _, err := f.bootWith(t, func() { f.loadStatus(t) }); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(f.auditPath)
	got := fmt.Sprintf("regressed=%d gaps=%d warned=%v",
		strings.Count(string(data), `"type":"audit.version_regressed"`),
		strings.Count(string(data), `"type":"audit.gap_detected"`),
		strings.Contains(logs, "version regression"))
	if want := "regressed=1 gaps=0 warned=true"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if !strings.Contains(string(data), `"target":"c9d1a7be2e9554de6c2a50b12ccb2ed6d3482ae54670bf6f227cb6f9a6cf4deb"`) {
		t.Errorf("the event does not name the regressing record:\n%s", data)
	}
}

// Spec: §8.6 (Audit schema version), §13.12 — the cnsa2 profile moves an
// upgraded store to v2 and records the marker, so a start without the
// profile keeps v2.
func TestAuditSchema_CNSA2Profile(t *testing.T) {
	f := newBootFixture(t)
	f.upgradedStore(t)
	t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "signing")
	if logs, err := f.bootLoad(t); err != nil {
		t.Fatalf("boot: %v\n%s", err, logs)
	}
	set := fmt.Sprintf("%s marker=%v", f.lastVersion(t), f.markerRecorded(t))
	t.Setenv("PODIUM_CRYPTO_PROFILE", "default")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	if _, err := f.bootLoad(t); err != nil {
		t.Fatal(err)
	}
	f.verifyAudit(t)
	got := fmt.Sprintf("cnsa2 %s; removed %s", set, f.lastVersion(t))
	if want := "cnsa2 v2/96 marker=true; removed v2/96"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}
