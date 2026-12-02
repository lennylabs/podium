package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// captureStderr redirects os.Stderr for the duration of fn and returns
// the captured bytes.
//
// os.Stderr is a process-wide variable, so this swap is visible to every
// goroutine. The commands under test write their diagnostics straight to it,
// which is why capturing requires the swap rather than an injected writer.
// Nothing in this package may therefore run in parallel: a test running
// alongside a capture either loses its output into the capturing test's pipe
// or reads os.Stderr while the swap writes it, which the race detector
// reports as a data race and which surfaces in CI as an intermittent failure
// in whichever test loses the interleaving. TestNoParallelTests guards the
// rule.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	orig := os.Stderr
	os.Stderr = w
	done := make(chan []byte, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.Bytes()
	}()
	defer func() {
		os.Stderr = orig
		_ = r.Close()
	}()
	fn()
	_ = w.Close()
	return string(<-done)
}

// Spec: §13.4 — parseObjectStoreURL maps the short-form URL onto a
// target object-store kind and config.
func TestParseObjectStoreURL(t *testing.T) {
	t.Run("filesystem file scheme", func(t *testing.T) {
		kind, root, _, err := parseObjectStoreURL("file:///srv/objects", "us-east-1", "", "", true)
		if err != nil || kind != "filesystem" || root != "/srv/objects" {
			t.Fatalf("got kind=%q root=%q err=%v", kind, root, err)
		}
	})
	t.Run("bare path", func(t *testing.T) {
		kind, root, _, err := parseObjectStoreURL("/var/objects", "us-east-1", "", "", true)
		if err != nil || kind != "filesystem" || root != "/var/objects" {
			t.Fatalf("got kind=%q root=%q err=%v", kind, root, err)
		}
	})
	t.Run("s3 with creds region ssl", func(t *testing.T) {
		kind, _, s3, err := parseObjectStoreURL("s3://key:secret@minio:9000/podium?region=eu-west-1&ssl=false", "us-east-1", "", "", true)
		if err != nil || kind != "s3" {
			t.Fatalf("kind=%q err=%v", kind, err)
		}
		if s3.Endpoint != "minio:9000" || s3.Bucket != "podium" {
			t.Errorf("endpoint=%q bucket=%q", s3.Endpoint, s3.Bucket)
		}
		if s3.Region != "eu-west-1" || s3.AccessKeyID != "key" || s3.SecretAccessKey != "secret" || s3.UseSSL {
			t.Errorf("region=%q ak=%q ssl=%v", s3.Region, s3.AccessKeyID, s3.UseSSL)
		}
	})
	t.Run("s3 falls back to defaults", func(t *testing.T) {
		_, _, s3, err := parseObjectStoreURL("s3://minio:9000/podium", "us-east-1", "akid", "skey", true)
		if err != nil {
			t.Fatalf("err=%v", err)
		}
		if s3.Region != "us-east-1" || s3.AccessKeyID != "akid" || s3.SecretAccessKey != "skey" || !s3.UseSSL {
			t.Errorf("fallbacks not applied: %+v", s3)
		}
	})
	t.Run("s3 missing bucket errors", func(t *testing.T) {
		if _, _, _, err := parseObjectStoreURL("s3://minio:9000", "", "", "", true); err == nil {
			t.Error("want error for missing bucket")
		}
	})
	t.Run("unsupported scheme errors", func(t *testing.T) {
		if _, _, _, err := parseObjectStoreURL("gcs://bucket", "", "", "", true); err == nil {
			t.Error("want error for unsupported scheme")
		}
	})
}

// Spec: §13.10 — admin migrate-to-standard pumps standalone
// metadata + objects into a target deployment. The Tier 1 test
// uses SQLite-to-SQLite and filesystem-to-filesystem so live
// Postgres / S3 are not required for CI; the pump path is
// identical regardless of backend.
func TestAdminMigrateToStandard_PumpsMetadataAndObjects(t *testing.T) {
	dir := t.TempDir()
	srcDB := filepath.Join(dir, "source.db")
	dstDB := filepath.Join(dir, "dest.db")
	srcObjs := filepath.Join(dir, "src-objs")
	dstObjs := filepath.Join(dir, "dst-objs")
	srcAudit := filepath.Join(dir, "src-audit.log")
	dstAudit := filepath.Join(dir, "dst-audit.log")

	// Seed source: tenant + a manifest + a layer config + an
	// object blob + an audit log file.
	src, err := store.OpenSQLite(srcDB)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	if err := src.CreateTenant(context.Background(), store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := src.PutLayerConfig(context.Background(), store.LayerConfig{
		TenantID: "default", ID: "team-shared", SourceType: "git",
		Repo: "git@example/team.git", Ref: "main",
	}); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	// The layer is registered before its version is stored, as an ingest
	// requires (§8.4).
	if err := src.PutManifest(context.Background(), store.ManifestRecord{
		TenantID: "default", ArtifactID: "alpha/skill-1", Version: "1.0.0",
		ContentHash: "sha256:abc", Type: "skill", Layer: "team-shared",
	}); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	// Spec: §7.3.1 (Repository credentials) — a second layer whose repo carries
	// a URL credential, which the source store splits on read.
	const credRepo = "https://alice-user:s3cr3tpw@git.acme.com/acme/private.git"
	if err := src.PutLayerConfig(context.Background(), store.LayerConfig{
		TenantID: "default", ID: "team-private", SourceType: "git", Repo: credRepo, Ref: "main",
	}); err != nil {
		t.Fatalf("PutLayerConfig team-private: %v", err)
	}
	srcPrivate, err := src.GetLayerConfig(context.Background(), "default", "team-private")
	if err != nil {
		t.Fatalf("GetLayerConfig team-private: %v", err)
	}
	if !srcPrivate.RegisteredRepo.Present() || srcPrivate.CloneRepo() != credRepo {
		t.Fatalf("source team-private = Repo %q, CloneRepo %q; want a split of the registered URL",
			srcPrivate.Repo, srcPrivate.CloneRepo())
	}
	if err := os.MkdirAll(srcObjs, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	srcStore, err := objectstore.Open(srcObjs)
	if err != nil {
		t.Fatalf("objectstore.Open: %v", err)
	}
	if err := srcStore.Put(context.Background(), "blob-1", []byte("hello"), "text/plain"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := os.WriteFile(srcAudit, []byte("audit line\n"), 0o644); err != nil {
		t.Fatalf("WriteFile audit: %v", err)
	}

	var (
		rc     int
		stderr string
	)
	stdout := captureStdout(t, func() {
		stderr = captureStderr(t, func() {
			rc = adminMigrateToStandard([]string{
				"--source-sqlite", srcDB,
				"--source-objects", srcObjs,
				"--source-audit-log", srcAudit,
				"--target-store", "sqlite",
				"--target-sqlite", dstDB,
				"--target-objects-type", "filesystem",
				"--target-objects", dstObjs,
				"--target-audit-log", dstAudit,
			})
		})
	})
	if rc != 0 {
		t.Fatalf("rc = %d, want 0\nstdout: %s\nstderr: %s", rc, stdout, stderr)
	}
	// The plan line is the proof that the capture covers the command's output,
	// so the absence checks below do not pass on an empty capture.
	if !strings.Contains(stdout, "layer configs: 2") {
		t.Errorf("stdout does not carry the source plan with two layer configs: %s", stdout)
	}
	for _, part := range []string{"alice-user", "s3cr3tpw"} {
		if strings.Contains(stdout+stderr, part) {
			t.Errorf("command output carries the credential part %q:\nstdout: %s\nstderr: %s", part, stdout, stderr)
		}
	}

	// Assert: target SQLite carries the manifest + layer.
	dst, err := store.OpenSQLite(dstDB)
	if err != nil {
		t.Fatalf("open dest: %v", err)
	}
	manifests, err := dst.ListManifests(context.Background(), "default")
	if err != nil {
		t.Fatalf("ListManifests: %v", err)
	}
	if len(manifests) != 1 || manifests[0].ArtifactID != "alpha/skill-1" {
		t.Errorf("manifests = %+v, want one alpha/skill-1", manifests)
	}
	layers, err := dst.ListLayerConfigs(context.Background(), "default")
	if err != nil {
		t.Fatalf("ListLayerConfigs: %v", err)
	}
	if len(layers) != 2 {
		t.Fatalf("layers = %+v, want team-shared and team-private", layers)
	}
	byID := map[string]store.LayerConfig{}
	for _, l := range layers {
		byID[l.ID] = l
	}
	if got := byID["team-shared"].CloneRepo(); got != "git@example/team.git" {
		t.Errorf("target team-shared CloneRepo = %q, want git@example/team.git", got)
	}
	// The target clones with the same registered URL as the source and reports
	// the same Repo.
	dstPrivate := byID["team-private"]
	if dstPrivate.CloneRepo() != srcPrivate.CloneRepo() || dstPrivate.Repo != srcPrivate.Repo {
		t.Errorf("target team-private = Repo %q, CloneRepo %q; want the source's %q and %q",
			dstPrivate.Repo, dstPrivate.CloneRepo(), srcPrivate.CloneRepo(), srcPrivate.Repo)
	}
	// Spec: §7.3.1 (Repository credentials) — the target store writes the
	// userinfo apart from the rest of the value.
	wantRow := rawRepoRow{
		Repo:     "https://git.acme.com/acme/private.git",
		Userinfo: sql.NullString{String: "alice-user:s3cr3tpw", Valid: true},
	}
	if got := readRawRepoRow(t, dstDB, "default", "team-private"); got != wantRow {
		t.Errorf("target team-private row = %+v, want %+v", got, wantRow)
	}

	// Assert: target object store carries the blob.
	dstStore, err := objectstore.Open(dstObjs)
	if err != nil {
		t.Fatalf("dst objectstore: %v", err)
	}
	body, err := dstStore.Get(context.Background(), "blob-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(body) != "hello" {
		t.Errorf("blob bytes = %q, want hello", body)
	}

	// Assert: audit log copied byte-for-byte.
	got, err := os.ReadFile(dstAudit)
	if err != nil {
		t.Fatalf("read dst audit: %v", err)
	}
	if string(got) != "audit line\n" {
		t.Errorf("audit log = %q, want passthrough", got)
	}
}

// rawRepoRow is the repo and repo_userinfo columns of one layer_configs row,
// read with no store read rule in between.
type rawRepoRow struct {
	Repo     string
	Userinfo sql.NullString
}

// readRawRepoRow reads the repo columns of one layer row from the SQLite file
// at path over a connection of its own.
func readRawRepoRow(t *testing.T, path, tenantID, id string) rawRepoRow {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	var row rawRepoRow
	if err := db.QueryRow(`SELECT repo, repo_userinfo FROM layer_configs WHERE tenant_id = ? AND id = ?`,
		tenantID, id).Scan(&row.Repo, &row.Userinfo); err != nil {
		t.Fatalf("select repo, repo_userinfo for %s/%s: %v", tenantID, id, err)
	}
	return row
}

// Spec: §13.10 / §4.7.1 — a real standalone source keys every row by the
// deterministic UUIDv5 of the "default" org, not the literal string "default".
// The migration must resolve that tenant id and pump its manifests; probing only
// the literal id silently migrates zero metadata (blobs copy, manifests do not).
func TestAdminMigrateToStandard_MigratesStandaloneUUIDTenant(t *testing.T) {
	dir := t.TempDir()
	srcDB := filepath.Join(dir, "source.db")
	dstDB := filepath.Join(dir, "dest.db")

	// Seed the source the way a running standalone server does: under the UUID
	// tenant id, not the literal "default".
	uuidTenant := core.OrgIDForName("default")
	if uuidTenant == "default" {
		t.Fatal("core.OrgIDForName returned the literal default; the UUID derivation is wrong")
	}
	src, err := store.OpenSQLite(srcDB)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	if err := src.CreateTenant(context.Background(), store.Tenant{ID: uuidTenant, Name: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := src.PutManifest(context.Background(), store.ManifestRecord{
		TenantID: uuidTenant, ArtifactID: "team/standalone-skill", Version: "1.0.0",
		ContentHash: "sha256:uuidtenant", Type: "skill", Layer: "team-shared",
	}); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	_ = src.Close()

	rc := adminMigrateToStandard([]string{
		"--source-sqlite", srcDB,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB,
	})
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}

	// The target carries the manifest keyed by the same UUID tenant; resolving
	// only the literal "default" would have left it empty.
	dst, err := store.OpenSQLite(dstDB)
	if err != nil {
		t.Fatalf("open dest: %v", err)
	}
	t.Cleanup(func() { _ = dst.Close() })
	manifests, err := dst.ListManifests(context.Background(), uuidTenant)
	if err != nil {
		t.Fatalf("ListManifests on target: %v", err)
	}
	if len(manifests) != 1 || manifests[0].ArtifactID != "team/standalone-skill" {
		t.Errorf("target manifests = %+v, want one team/standalone-skill under the UUID tenant", manifests)
	}
}

// Spec: §13.10 — --dry-run reports the plan and writes nothing.
func TestAdminMigrateToStandard_DryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	srcDB := filepath.Join(dir, "source.db")
	dstDB := filepath.Join(dir, "dest.db")
	src, _ := store.OpenSQLite(srcDB)
	_ = src.CreateTenant(context.Background(), store.Tenant{ID: "default"})

	rc := adminMigrateToStandard([]string{
		"--source-sqlite", srcDB,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB,
		"--dry-run",
	})
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	if _, err := os.Stat(dstDB); err == nil {
		t.Errorf("dry-run created target SQLite at %s", dstDB)
	}
}

// Spec: §6.10 — missing required args surface as argument errors.
func TestAdminMigrateToStandard_MissingArgs(t *testing.T) {
	// No target DSN: the postgres-target default leaves --postgres unset.
	if rc := adminMigrateToStandard([]string{}); rc != 2 {
		t.Errorf("rc = %d, want 2 (missing --postgres)", rc)
	}
	if rc := adminMigrateToStandard([]string{
		"--source-sqlite", "/nonexistent.db",
		"--target-store", "postgres",
	}); rc != 2 {
		t.Errorf("rc = %d, want 2 (missing --target-postgres-dsn)", rc)
	}
	// sqlite target without a target path is an argument error.
	if rc := adminMigrateToStandard([]string{
		"--source-sqlite", "/nonexistent.db",
		"--target-store", "sqlite",
	}); rc != 2 {
		t.Errorf("rc = %d, want 2 (missing --target-sqlite)", rc)
	}
}

// Spec: §13.4 / §13.10 — the documented short form uses --postgres and
// --object-store; --object-store=file://... selects the filesystem
// backend, and --postgres folds into the postgres target DSN.
func TestAdminMigrateToStandard_SpecShortFormFlags(t *testing.T) {
	dir := t.TempDir()
	srcDB := filepath.Join(dir, "source.db")
	dstDB := filepath.Join(dir, "dest.db")
	srcObjs := filepath.Join(dir, "src-objs")
	dstObjs := filepath.Join(dir, "dst-objs")

	src, err := store.OpenSQLite(srcDB)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	if err := src.CreateTenant(context.Background(), store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := src.PutManifest(context.Background(), store.ManifestRecord{
		TenantID: "default", ArtifactID: "alpha/skill-1", Version: "1.0.0",
		ContentHash: "sha256:abc", Type: "skill", Layer: "team-shared",
	}); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	if err := os.MkdirAll(srcObjs, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	srcStore, err := objectstore.Open(srcObjs)
	if err != nil {
		t.Fatalf("objectstore.Open: %v", err)
	}
	if err := srcStore.Put(context.Background(), "blob-1", []byte("hi"), "text/plain"); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Spec short form: --object-store selects the filesystem backend via
	// a file:// URL; --target-store=sqlite stands in for --postgres so
	// the test needs no live Postgres.
	rc := adminMigrateToStandard([]string{
		"--source-sqlite", srcDB,
		"--source-objects", srcObjs,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB,
		"--object-store", "file://" + dstObjs,
	})
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}

	dstStore, err := objectstore.Open(dstObjs)
	if err != nil {
		t.Fatalf("dst objectstore: %v", err)
	}
	body, err := dstStore.Get(context.Background(), "blob-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(body) != "hi" {
		t.Errorf("blob = %q, want hi", body)
	}
}

// Spec: §13.10 — "admin grants ... are preserved". The pump path must
// carry every source grant to the target deployment.
func TestAdminMigrateToStandard_PreservesAdminGrants(t *testing.T) {
	dir := t.TempDir()
	srcDB := filepath.Join(dir, "source.db")
	dstDB := filepath.Join(dir, "dest.db")

	src, err := store.OpenSQLite(srcDB)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	if err := src.CreateTenant(context.Background(), store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	for _, u := range []string{"alice@acme.com", "bob@acme.com"} {
		if err := src.GrantAdmin(context.Background(), store.AdminGrant{UserID: u, OrgID: "default"}); err != nil {
			t.Fatalf("GrantAdmin %s: %v", u, err)
		}
	}

	rc := adminMigrateToStandard([]string{
		"--source-sqlite", srcDB,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB,
	})
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}

	dst, err := store.OpenSQLite(dstDB)
	if err != nil {
		t.Fatalf("open dest: %v", err)
	}
	for _, u := range []string{"alice@acme.com", "bob@acme.com"} {
		ok, err := dst.IsAdmin(context.Background(), u, "default")
		if err != nil {
			t.Fatalf("IsAdmin %s: %v", u, err)
		}
		if !ok {
			t.Errorf("admin grant for %s was not preserved on the target", u)
		}
	}
	grants, err := dst.ListAdminGrants(context.Background(), "default")
	if err != nil {
		t.Fatalf("ListAdminGrants: %v", err)
	}
	if len(grants) != 2 {
		t.Errorf("target grants = %d, want 2", len(grants))
	}
}

// Spec: §13.10 — audit history is preserved. When a source audit log is
// named but no target sink is given, the command must warn rather than
// silently completing with the history left behind.
func TestAdminMigrateToStandard_AuditWarnsWithoutTarget(t *testing.T) {
	dir := t.TempDir()
	srcDB := filepath.Join(dir, "source.db")
	dstDB := filepath.Join(dir, "dest.db")
	srcAudit := filepath.Join(dir, "src-audit.log")

	src, _ := store.OpenSQLite(srcDB)
	_ = src.CreateTenant(context.Background(), store.Tenant{ID: "default"})
	if err := os.WriteFile(srcAudit, []byte("audit line\n"), 0o644); err != nil {
		t.Fatalf("WriteFile audit: %v", err)
	}

	stderr := captureStderr(t, func() {
		rc := adminMigrateToStandard([]string{
			"--source-sqlite", srcDB,
			"--source-audit-log", srcAudit,
			"--target-store", "sqlite",
			"--target-sqlite", dstDB,
		})
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
	})
	if !strings.Contains(stderr, "audit history") || !strings.Contains(stderr, "NOT copied") {
		t.Errorf("stderr = %q, want an audit-not-copied warning", stderr)
	}
}

// Spec: §13.4 — the command clears the target store's record of the
// content-hash rewrite before it copies the first manifest row, so the rewrite
// runs again over the copied rows, at the target's next start or through
// sign-stored-rows. A run that copies no manifest row,
// and a --dry-run, leave the record as it was.
func TestAdminMigrateToStandard_ClearsTheTargetMarker(t *testing.T) {
	ctx := context.Background()
	newTarget := func(t *testing.T, path string) {
		t.Helper()
		target, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatalf("open target: %v", err)
		}
		defer func() { _ = target.Close() }()
		if err := target.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, true); err != nil {
			t.Fatalf("set marker: %v", err)
		}
	}
	targetMarker := func(t *testing.T, path string) bool {
		t.Helper()
		target, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatalf("open target: %v", err)
		}
		defer func() { _ = target.Close() }()
		applied, err := target.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
		if err != nil {
			t.Fatalf("read marker: %v", err)
		}
		return applied
	}
	newSource := func(t *testing.T, path string, withManifest bool) {
		t.Helper()
		src, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatalf("open source: %v", err)
		}
		defer func() { _ = src.Close() }()
		if err := src.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		if !withManifest {
			return
		}
		if err := src.PutManifest(ctx, store.ManifestRecord{
			TenantID: "default", ArtifactID: "alpha", Version: "1.0.0",
			ContentHash: "sha256:abc", Type: "skill", Layer: "team",
		}); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
	}
	migrate := func(srcDB, dstDB string, extra ...string) int {
		args := []string{"--source-sqlite", srcDB, "--target-store", "sqlite", "--target-sqlite", dstDB}
		return adminMigrateToStandard(append(args, extra...))
	}

	t.Run("a copied manifest row clears the marker", func(t *testing.T) {
		dir := t.TempDir()
		srcDB, dstDB := filepath.Join(dir, "src.db"), filepath.Join(dir, "dst.db")
		newSource(t, srcDB, true)
		newTarget(t, dstDB)
		if rc := migrate(srcDB, dstDB); rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if targetMarker(t, dstDB) {
			t.Error("the target's marker is still set after a run that copied a manifest row")
		}
	})

	t.Run("dry run leaves the marker set", func(t *testing.T) {
		dir := t.TempDir()
		srcDB, dstDB := filepath.Join(dir, "src.db"), filepath.Join(dir, "dst.db")
		newSource(t, srcDB, true)
		newTarget(t, dstDB)
		if rc := migrate(srcDB, dstDB, "--dry-run"); rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if !targetMarker(t, dstDB) {
			t.Error("--dry-run cleared the target's marker")
		}
	})

	t.Run("no manifest row leaves the marker set", func(t *testing.T) {
		dir := t.TempDir()
		srcDB, dstDB := filepath.Join(dir, "src.db"), filepath.Join(dir, "dst.db")
		newSource(t, srcDB, false)
		newTarget(t, dstDB)
		if rc := migrate(srcDB, dstDB); rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if !targetMarker(t, dstDB) {
			t.Error("a run that copied no manifest row cleared the target's marker")
		}
	})
}

// markerRecorder records the order of the target writes pumpStore makes and can
// fail the marker clear, a tenant record write, a manifest write, a layer
// config write, or an admin grant, which is what pins the clear-before-copy
// order, the tenant-major write order, and the error that stops the pump.
type markerRecorder struct {
	store.Store
	calls      []string
	markerErr  error
	createErr  error
	updateErr  error
	putErrOn   int
	putErr     error
	putCounter int
	layerErr   error
	grantErr   error
}

func (m *markerRecorder) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	m.calls = append(m.calls, "marker")
	if m.markerErr != nil {
		return m.markerErr
	}
	return m.Store.SetDataMigrationApplied(ctx, name, applied)
}

func (m *markerRecorder) CreateTenant(ctx context.Context, t store.Tenant) error {
	m.calls = append(m.calls, "tenant:"+t.ID)
	if m.createErr != nil {
		return m.createErr
	}
	return m.Store.CreateTenant(ctx, t)
}

func (m *markerRecorder) UpdateTenant(ctx context.Context, t store.Tenant) error {
	m.calls = append(m.calls, "update:"+t.ID)
	if m.updateErr != nil {
		return m.updateErr
	}
	return m.Store.UpdateTenant(ctx, t)
}

func (m *markerRecorder) PutManifest(ctx context.Context, rec store.ManifestRecord) error {
	m.calls = append(m.calls, "put:"+rec.TenantID)
	m.putCounter++
	if m.putErr != nil && m.putCounter == m.putErrOn {
		return m.putErr
	}
	return m.Store.PutManifest(ctx, rec)
}

func (m *markerRecorder) MigrateLayerConfig(ctx context.Context, cfg store.LayerConfig) (store.AttestationCopy, error) {
	m.calls = append(m.calls, "layer:"+cfg.TenantID)
	if m.layerErr != nil {
		return "", m.layerErr
	}
	return m.Store.MigrateLayerConfig(ctx, cfg)
}

func (m *markerRecorder) GrantAdmin(ctx context.Context, g store.AdminGrant) error {
	m.calls = append(m.calls, "grant:"+g.OrgID)
	if m.grantErr != nil {
		return m.grantErr
	}
	return m.Store.GrantAdmin(ctx, g)
}

// firstCallIndex returns the index of the first recorded call with the prefix,
// or -1 when no call has it.
func (m *markerRecorder) firstCallIndex(prefix string) int {
	for i, call := range m.calls {
		if strings.HasPrefix(call, prefix) {
			return i
		}
	}
	return -1
}

// Spec: §13.4 — pumpStore clears the target's record of the content-hash
// rewrite before its first PutManifest, so a pump that fails partway leaves the
// target unmarked and the rewrite runs again over whatever was copied, at the
// target's next start or through sign-stored-rows.
func TestPumpStore_ClearsTheMarkerBeforeTheFirstWrite(t *testing.T) {
	ctx := context.Background()
	newPlan := func() *migrationPlan {
		return &migrationPlan{
			tenants: []tenantPlan{{
				tenant: store.Tenant{ID: "default", Name: "default"},
				manifests: []store.ManifestRecord{
					{TenantID: "default", ArtifactID: "alpha", Version: "1.0.0", ContentHash: "sha256:a", Type: "skill", Layer: "team"},
					{TenantID: "default", ArtifactID: "beta", Version: "1.0.0", ContentHash: "sha256:b", Type: "skill", Layer: "team"},
				},
			}},
			manifestCount: 2,
		}
	}
	newTarget := func(t *testing.T) *store.Memory {
		t.Helper()
		mem := store.NewMemory()
		if err := mem.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, true); err != nil {
			t.Fatalf("set marker: %v", err)
		}
		return mem
	}

	t.Run("a failed clear stops the copy", func(t *testing.T) {
		target := &markerRecorder{Store: newTarget(t), markerErr: errors.New("connection refused")}
		err := pumpStore(ctx, newPlan(), target)
		if err == nil || !strings.Contains(err.Error(), "clear data-migration marker:") {
			t.Fatalf("pumpStore = %v, want an error naming the marker clear", err)
		}
		for _, prefix := range []string{"tenant:", "update:", "put:"} {
			if i := target.firstCallIndex(prefix); i >= 0 {
				t.Errorf("call %q was made after the clear failed; calls = %v", target.calls[i], target.calls)
			}
		}
	})

	t.Run("the clear precedes the first copy", func(t *testing.T) {
		mem := newTarget(t)
		target := &markerRecorder{Store: mem, putErrOn: 2, putErr: errors.New("disk full")}
		err := pumpStore(ctx, newPlan(), target)
		if err == nil || !strings.Contains(err.Error(), "put manifest") {
			t.Fatalf("pumpStore = %v, want the write error", err)
		}
		if len(target.calls) == 0 || target.calls[0] != "marker" || target.firstCallIndex("put:") <= 0 {
			t.Errorf("call order = %v, want the marker clear before the first put", target.calls)
		}
		applied, err := mem.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
		if err != nil || applied {
			t.Errorf("marker applied = %v (err %v), want false after a partial pump", applied, err)
		}
	})
}

// Spec: §13.10 — the migration carries every tenant the standalone store holds,
// active or deactivated, with its record (name, quotas, expose_scope_preview,
// and active state), manifests, layer configuration, and admin grants. A tenant
// deactivated on the source stays deactivated on the target.
func TestAdminMigrateToStandard_MigratesEveryTenant(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srcDB := filepath.Join(dir, "source.db")
	dstDB := filepath.Join(dir, "dest.db")

	defaultID := core.OrgIDForName("default")
	globexID := core.OrgIDForName("globex")
	initechID := core.OrgIDForName("initech")
	off := false

	src, err := store.OpenSQLite(srcDB)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	tenants := []store.Tenant{
		{ID: defaultID, Name: "default"},
		{ID: globexID, Name: "globex", Quota: store.Quota{MaxUserLayers: 3, SearchQPS: 5}, ExposeScopePreview: &off},
		{ID: initechID, Name: "initech"},
	}
	for _, tn := range tenants {
		if err := src.CreateTenant(ctx, tn); err != nil {
			t.Fatalf("CreateTenant %s: %v", tn.Name, err)
		}
		if err := src.PutManifest(ctx, store.ManifestRecord{
			TenantID: tn.ID, ArtifactID: tn.Name + "/skill", Version: "1.0.0",
			ContentHash: "sha256:" + tn.Name, Type: "skill", Layer: "team-shared",
		}); err != nil {
			t.Fatalf("PutManifest %s: %v", tn.Name, err)
		}
	}
	if err := src.PutLayerConfig(ctx, store.LayerConfig{
		TenantID: globexID, ID: "globex-team", SourceType: "local", LocalPath: "/srv/globex", Order: 1,
	}); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	if err := src.GrantAdmin(ctx, store.AdminGrant{UserID: "bob@acme.com", OrgID: globexID}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	if err := src.DeactivateTenant(ctx, initechID); err != nil {
		t.Fatalf("DeactivateTenant: %v", err)
	}
	want, err := src.ListTenants(ctx)
	if err != nil {
		t.Fatalf("source ListTenants: %v", err)
	}
	_ = src.Close()

	var rc int
	stdout := captureStdout(t, func() {
		captureStderr(t, func() {
			rc = adminMigrateToStandard([]string{
				"--source-sqlite", srcDB,
				"--target-store", "sqlite",
				"--target-sqlite", dstDB,
			})
		})
	})
	if rc != 0 {
		t.Fatalf("rc = %d, want 0; stdout:\n%s", rc, stdout)
	}
	for _, line := range []string{"tenants:       3", "manifests:     3"} {
		if !strings.Contains(stdout, line) {
			t.Errorf("stdout missing %q:\n%s", line, stdout)
		}
	}

	dst, err := store.OpenSQLite(dstDB)
	if err != nil {
		t.Fatalf("open dest: %v", err)
	}
	t.Cleanup(func() { _ = dst.Close() })
	got, err := dst.ListTenants(ctx)
	if err != nil {
		t.Fatalf("target ListTenants: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("target tenants = %+v, want %+v", got, want)
	}
	for _, tn := range tenants {
		manifests, err := dst.ListManifests(ctx, tn.ID)
		if err != nil {
			t.Fatalf("ListManifests %s: %v", tn.Name, err)
		}
		if len(manifests) != 1 {
			t.Errorf("tenant %s manifests = %d, want 1", tn.Name, len(manifests))
		}
	}
	layers, err := dst.ListLayerConfigs(ctx, globexID)
	if err != nil {
		t.Fatalf("ListLayerConfigs: %v", err)
	}
	if len(layers) != 1 || layers[0].ID != "globex-team" {
		t.Errorf("globex layers = %+v, want globex-team", layers)
	}
	if ok, err := dst.IsAdmin(ctx, "bob@acme.com", globexID); err != nil || !ok {
		t.Errorf("IsAdmin(bob@acme.com, globex) = %v (err %v), want true", ok, err)
	}
}

// Spec: §13.4 — a pump that fails partway leaves the target unmarked, and a
// re-run before any registry starts on the target completes it.
// Spec: §13.10 — every tenant is carried.
func TestPumpStore_WritesTenantsInIDOrderAndResumes(t *testing.T) {
	ctx := context.Background()
	srcDB := filepath.Join(t.TempDir(), "source.db")
	src, err := store.OpenSQLite(srcDB)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	// Created out of ID order, so the plan's order comes from ListTenants.
	for _, id := range []string{"b", "a", "c"} {
		if err := src.CreateTenant(ctx, store.Tenant{ID: id, Name: id}); err != nil {
			t.Fatalf("CreateTenant %s: %v", id, err)
		}
		for _, artifact := range []string{"alpha", "beta"} {
			if err := src.PutManifest(ctx, store.ManifestRecord{
				TenantID: id, ArtifactID: artifact, Version: "1.0.0",
				ContentHash: "sha256:" + id + artifact, Type: "skill", Layer: "team",
			}); err != nil {
				t.Fatalf("PutManifest %s/%s: %v", id, artifact, err)
			}
		}
	}
	_ = src.Close()
	plan, err := planMigration(ctx, srcDB)
	if err != nil {
		t.Fatalf("planMigration: %v", err)
	}

	mem := store.NewMemory()
	if err := mem.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, true); err != nil {
		t.Fatalf("set marker: %v", err)
	}
	target := &markerRecorder{Store: mem, putErrOn: 3, putErr: errors.New("disk full")}
	err = pumpStore(ctx, plan, target)
	if err == nil || !strings.Contains(err.Error(), "put manifest b/") {
		t.Fatalf("pumpStore = %v, want the write error in tenant b", err)
	}
	// The third manifest write falls in tenant b, with a complete and c absent,
	// because the pump writes tenants in the ascending ID order D-7 of proposal
	// 0061 fixes. §13.10 does not state the order.
	if manifests, err := mem.ListManifests(ctx, "a"); err != nil || len(manifests) != 2 {
		t.Errorf("tenant a manifests = %d (err %v), want 2", len(manifests), err)
	}
	if _, err := mem.GetTenant(ctx, "c"); !errors.Is(err, store.ErrTenantNotFound) {
		t.Errorf("GetTenant(c) = %v, want ErrTenantNotFound", err)
	}

	if err := pumpStore(ctx, plan, &markerRecorder{Store: mem}); err != nil {
		t.Fatalf("re-run pumpStore = %v, want nil", err)
	}
	total := 0
	for _, id := range []string{"a", "b", "c"} {
		manifests, err := mem.ListManifests(ctx, id)
		if err != nil {
			t.Fatalf("ListManifests %s: %v", id, err)
		}
		total += len(manifests)
	}
	if total != 6 {
		t.Errorf("manifests after the re-run = %d, want 6", total)
	}
	applied, err := mem.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	if err != nil || applied {
		t.Errorf("marker applied = %v (err %v), want false after the re-run", applied, err)
	}
}

// TestPumpStore_TenantWriteErrorsStopThePump pins that a CreateTenant or
// UpdateTenant failure stops the pump before any of the tenant's rows are
// written, where the pump once discarded the CreateTenant error, and that a
// MigrateLayerConfig or GrantAdmin failure stops the pump with an error naming the
// tenant.
//
// Spec: §13.10
func TestPumpStore_TenantWriteErrorsStopThePump(t *testing.T) {
	ctx := context.Background()
	plan := &migrationPlan{
		tenants: []tenantPlan{{
			tenant: store.Tenant{ID: "a", Name: "a"},
			manifests: []store.ManifestRecord{
				{TenantID: "a", ArtifactID: "alpha", Version: "1.0.0", ContentHash: "sha256:a", Type: "skill", Layer: "team"},
			},
			layerConfigs: []store.LayerConfig{
				{TenantID: "a", ID: "team", SourceType: "local", LocalPath: "/srv/team", Order: 1},
			},
			adminGrants: []store.AdminGrant{{UserID: "alice@acme.com", OrgID: "a"}},
		}},
		manifestCount: 1,
	}
	cases := []struct {
		name            string
		target          *markerRecorder
		wantErr         string
		beforeManifests bool // the failing write precedes the manifest writes
	}{
		{"create", &markerRecorder{Store: store.NewMemory(), createErr: errors.New("schema denied")}, "create tenant a:", true},
		{"update", &markerRecorder{Store: store.NewMemory(), updateErr: errors.New("connection reset")}, "update tenant a:", true},
		{"layer config", &markerRecorder{Store: store.NewMemory(), layerErr: errors.New("disk full")}, "put layer config a/team:", false},
		{"admin grant", &markerRecorder{Store: store.NewMemory(), grantErr: errors.New("disk full")}, "grant admin a/alice@acme.com:", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := pumpStore(ctx, plan, tc.target)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("pumpStore = %v, want an error containing %q", err, tc.wantErr)
			}
			if i := tc.target.firstCallIndex("put:"); tc.beforeManifests && i >= 0 {
				t.Errorf("a manifest was written after the tenant write failed; calls = %v", tc.target.calls)
			}
		})
	}
}

// TestPlanMigration_SourceOpenFailure pins that a source path SQLite cannot
// open stops the plan with an error naming the source.
func TestPlanMigration_SourceOpenFailure(t *testing.T) {
	_, err := planMigration(context.Background(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "open source SQLite:") {
		t.Fatalf("planMigration(directory) = %v, want an open source SQLite error", err)
	}
}

// seedSQLiteStore creates tenants and manifests in a fresh SQLite store at
// path and closes it, so a test can stage a source or a pre-existing target.
func seedSQLiteStore(t *testing.T, path string, tenants []store.Tenant, manifests []store.ManifestRecord) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite %s: %v", path, err)
	}
	defer func() { _ = st.Close() }()
	for _, tn := range tenants {
		if err := st.CreateTenant(ctx, tn); err != nil {
			t.Fatalf("CreateTenant %s: %v", tn.Name, err)
		}
	}
	for _, m := range manifests {
		if err := st.PutManifest(ctx, m); err != nil {
			t.Fatalf("PutManifest %s/%s: %v", m.TenantID, m.ArtifactID, err)
		}
	}
}

// runMigrateSQLiteToSQLite runs the command from srcDB into the SQLite store
// at dstDB and returns its exit code and captured stderr.
func runMigrateSQLiteToSQLite(t *testing.T, srcDB, dstDB string) (int, string) {
	t.Helper()
	var rc int
	var stderr string
	captureStdout(t, func() {
		stderr = captureStderr(t, func() {
			rc = adminMigrateToStandard([]string{
				"--source-sqlite", srcDB,
				"--target-store", "sqlite",
				"--target-sqlite", dstDB,
			})
		})
	})
	return rc, stderr
}

// Spec: §13.10 — a tenant whose ID already exists on the target is the same
// tenant: the source's record is written over it, and the migration removes
// nothing from the target store.
func TestAdminMigrateToStandard_SameIDTenantOnTarget(t *testing.T) {
	ctx := context.Background()

	t.Run("the source record wins over a same-ID target tenant", func(t *testing.T) {
		dir := t.TempDir()
		srcDB := filepath.Join(dir, "source.db")
		dstDB := filepath.Join(dir, "dest.db")
		defaultID := core.OrgIDForName("default")
		umbrellaID := core.OrgIDForName("umbrella")
		off := false

		umbrella := store.Tenant{ID: umbrellaID, Name: "umbrella", Quota: store.Quota{SearchQPS: 7}}
		umbrellaManifest := store.ManifestRecord{
			TenantID: umbrellaID, ArtifactID: "umbrella/skill", Version: "1.0.0",
			ContentHash: "sha256:umbrella", Type: "skill", Layer: "team-shared",
		}
		seedSQLiteStore(t, dstDB, []store.Tenant{
			{ID: defaultID, Name: "default", ExposeScopePreview: &off, Quota: store.Quota{SearchQPS: 1}},
			umbrella,
		}, []store.ManifestRecord{umbrellaManifest})
		seedSQLiteStore(t, srcDB, []store.Tenant{{ID: defaultID, Name: "default"}}, []store.ManifestRecord{{
			TenantID: defaultID, ArtifactID: "default/skill", Version: "1.0.0",
			ContentHash: "sha256:default", Type: "skill", Layer: "team-shared",
		}})

		if rc, stderr := runMigrateSQLiteToSQLite(t, srcDB, dstDB); rc != 0 {
			t.Fatalf("rc = %d, want 0; stderr:\n%s", rc, stderr)
		}

		dst, err := store.OpenSQLite(dstDB)
		if err != nil {
			t.Fatalf("open dest: %v", err)
		}
		t.Cleanup(func() { _ = dst.Close() })
		got, err := dst.GetTenant(ctx, defaultID)
		if err != nil {
			t.Fatalf("GetTenant(default): %v", err)
		}
		if !got.ScopePreviewEnabled() || got.Quota.SearchQPS != 0 {
			t.Errorf("default org = %+v, want the source record (scope preview on, SearchQPS 0)", got)
		}
		if _, err := dst.GetManifest(ctx, defaultID, "team-shared", "default/skill", "1.0.0"); err != nil {
			t.Errorf("source manifest on the target: %v", err)
		}
		gotUmbrella, err := dst.GetTenant(ctx, umbrellaID)
		if err != nil {
			t.Fatalf("GetTenant(umbrella): %v", err)
		}
		umbrella.Active = true
		if !reflect.DeepEqual(gotUmbrella, umbrella) {
			t.Errorf("umbrella = %+v, want it unchanged at %+v", gotUmbrella, umbrella)
		}
		m, err := dst.GetManifest(ctx, umbrellaID, "team-shared", umbrellaManifest.ArtifactID, umbrellaManifest.Version)
		if err != nil || m.ContentHash != umbrellaManifest.ContentHash {
			t.Errorf("umbrella manifest = %+v (err %v), want it unchanged", m, err)
		}
	})

	// Spec: §13.4 — a copied manifest whose version the target already holds
	// at a differing content hash fails with immutable_violation and stops
	// the run, leaving the target's row as it was.
	t.Run("a copied manifest at a differing hash stops the run", func(t *testing.T) {
		dir := t.TempDir()
		srcDB := filepath.Join(dir, "source.db")
		dstDB := filepath.Join(dir, "dest.db")
		globex := store.Tenant{ID: core.OrgIDForName("globex"), Name: "globex"}
		manifestAt := func(hash string) store.ManifestRecord {
			return store.ManifestRecord{
				TenantID: globex.ID, ArtifactID: "x", Version: "1.0.0",
				ContentHash: hash, Type: "skill", Layer: "team-shared",
			}
		}
		seedSQLiteStore(t, dstDB, []store.Tenant{globex}, []store.ManifestRecord{manifestAt("sha256:aa")})
		seedSQLiteStore(t, srcDB, []store.Tenant{globex}, []store.ManifestRecord{manifestAt("sha256:bb")})

		rc, stderr := runMigrateSQLiteToSQLite(t, srcDB, dstDB)
		if rc != 1 {
			t.Fatalf("rc = %d, want 1; stderr:\n%s", rc, stderr)
		}
		for _, want := range []string{"pump store: put manifest", globex.ID, "immutable_violation"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr missing %q:\n%s", want, stderr)
			}
		}

		dst, err := store.OpenSQLite(dstDB)
		if err != nil {
			t.Fatalf("open dest: %v", err)
		}
		t.Cleanup(func() { _ = dst.Close() })
		m, err := dst.GetManifest(ctx, globex.ID, "team-shared", "x", "1.0.0")
		if err != nil || m.ContentHash != "sha256:aa" {
			t.Errorf("target x@1.0.0 = %q (err %v), want sha256:aa", m.ContentHash, err)
		}
	})
}

// Spec: §13.10 (Identity provider removed between starts) — the migration
// copies the source's verified-identity record to the target, so the target
// refuses a start that drops the identity provider the source ran with, and a
// source without the record leaves the target without one.
func TestAdminMigrateToStandard_CopiesVerifiedIdentityRecord(t *testing.T) {
	ctx := context.Background()
	recorded := func(t *testing.T, path string) bool {
		t.Helper()
		st, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		defer func() { _ = st.Close() }()
		ok, err := st.DataMigrationApplied(ctx, store.DeploymentMarkerVerifiedIdentity)
		if err != nil {
			t.Fatalf("read record: %v", err)
		}
		return ok
	}
	got := map[bool]bool{}
	for _, withRecord := range []bool{true, false} {
		dir := t.TempDir()
		srcDB, dstDB := filepath.Join(dir, "src.db"), filepath.Join(dir, "dst.db")
		src, err := store.OpenSQLite(srcDB)
		if err != nil {
			t.Fatalf("open source: %v", err)
		}
		if err := src.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		if err := src.SetDataMigrationApplied(ctx, store.DeploymentMarkerVerifiedIdentity, withRecord); err != nil {
			t.Fatalf("set record: %v", err)
		}
		_ = src.Close()
		if rc := adminMigrateToStandard([]string{"--source-sqlite", srcDB, "--target-store", "sqlite", "--target-sqlite", dstDB}); rc != 0 {
			t.Fatalf("source record %v: rc = %d, want 0", withRecord, rc)
		}
		got[withRecord] = recorded(t, dstDB)
	}
	if !got[true] || got[false] {
		t.Errorf("target record = %v for a source with it and %v for one without; want true, false", got[true], got[false])
	}
}

// Spec: §13.10 (Identity provider removed between starts) — a failed write of
// the verified-identity record stops the pump before any tenant is copied.
func TestPumpStore_FailedVerifiedIdentityCopyStopsThePump(t *testing.T) {
	plan := &migrationPlan{
		tenants:          []tenantPlan{{tenant: store.Tenant{ID: "default", Name: "default"}}},
		identityVerified: true,
	}
	target := &markerRecorder{Store: store.NewMemory(), markerErr: errors.New("connection refused")}
	err := pumpStore(context.Background(), plan, target)
	if err == nil || !strings.Contains(err.Error(), "copy verified-identity record") || target.firstCallIndex("tenant:") >= 0 {
		t.Errorf("pumpStore = %v with calls %v, want the copy error and no tenant write", err, target.calls)
	}
}

// digestMarkerFailer fails the removal of the package digest fill's record
// and passes every other call through.
type digestMarkerFailer struct {
	store.Store
}

func (d digestMarkerFailer) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	if name == store.DataMigrationPackageDigest {
		return errors.New("connection refused")
	}
	return d.Store.SetDataMigrationApplied(ctx, name, applied)
}

// Spec: §13.4, §13.10 — the command copies each manifest row with its stored
// package digest and removes the target's record of the package digest fill
// before the first copy, so the target's next start fills a row the source
// stored without one. A failed removal stops the copy.
func TestPumpStore_CopiesThePackageDigestAndClearsTheFillRecord(t *testing.T) {
	ctx := context.Background()
	plan := &migrationPlan{
		tenants: []tenantPlan{{
			tenant: store.Tenant{ID: "default", Name: "default"},
			manifests: []store.ManifestRecord{
				{TenantID: "default", ArtifactID: "alpha", Version: "1.0.0", ContentHash: "sha256:a", Type: "skill", Layer: "team", PackageDigest: "sha256:digest"},
				{TenantID: "default", ArtifactID: "beta", Version: "1.0.0", ContentHash: "sha256:b", Type: "skill", Layer: "team"},
			},
		}},
		manifestCount: 2,
	}
	target := store.NewMemory()
	if err := target.SetDataMigrationApplied(ctx, store.DataMigrationPackageDigest, true); err != nil {
		t.Fatalf("set marker: %v", err)
	}
	if err := pumpStore(ctx, plan, target); err != nil {
		t.Fatalf("pumpStore: %v", err)
	}
	alpha, errA := target.GetManifest(ctx, "default", "team", "alpha", "1.0.0")
	beta, errB := target.GetManifest(ctx, "default", "team", "beta", "1.0.0")
	applied, errM := target.DataMigrationApplied(ctx, store.DataMigrationPackageDigest)
	if errA != nil || errB != nil || errM != nil || alpha.PackageDigest != "sha256:digest" || beta.PackageDigest != "" || applied {
		t.Errorf("alpha %q (%v), beta %q (%v), fill recorded %v (%v); want the copied digest, none, and no record",
			alpha.PackageDigest, errA, beta.PackageDigest, errB, applied, errM)
	}

	failing := store.NewMemory()
	err := pumpStore(ctx, plan, digestMarkerFailer{Store: failing})
	rows, _ := failing.ListManifests(ctx, "default")
	if err == nil || !strings.Contains(err.Error(), "clear package digest marker:") || len(rows) != 0 {
		t.Errorf("pumpStore = %v with %d rows copied, want the marker error and no copy", err, len(rows))
	}
}
