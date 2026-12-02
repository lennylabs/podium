package e2e

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loadLegacyStore writes the store fixture that origin/main code wrote,
// pkg/store/testdata/unserved-rows-0.7.0.sql, into a SQLite file under dir
// and returns its path.
func loadLegacyStore(t *testing.T, dir string) string {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join("..", "..", "pkg", "store", "testdata", "unserved-rows-0.7.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "podium.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(string(dump)); err != nil {
		t.Fatalf("load the fixture: %v", err)
	}
	return path
}

// Spec: §8.4 — a registry started over a store an earlier release wrote, in
// which a racing cycle left a version live on an unregistered layer and on a
// layer the purge then removed, serves neither: the start tombstones
// them and logs the counts, and a registration under the unregistered
// layer's ID serves none of the earlier registration's versions. The live
// layer's version is served throughout.
func TestUnservedRows_EarlierReleaseStoreAtStart(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dbPath := loadLegacyStore(t, home)
	env := []string{
		"HOME=" + home,
		"PODIUM_SQLITE_PATH=" + dbPath,
		"PODIUM_SIGN=none",
		"PODIUM_INGEST_OFFLINE=true",
	}
	// Spec: §13.4 (Key migrations) — the store sits outside the directory of
	// the signing key file, so the per-layer key migration runs before the
	// start.
	if res := runPodium(t, "", env, "admin", "layer-keys", "migrate"); res.Exit != 0 {
		t.Fatalf("layer-keys migrate exit=%d\n%s%s", res.Exit, res.Stdout, res.Stderr)
	}
	srv := startServerArgs(t, env, "serve", "--standalone")
	load := func(id string) int {
		st, _ := getRaw(t, srv.BaseURL+"/v1/load_artifact?id="+id)
		return st
	}
	// A DOMAIN.md is served when load_domain returns its description.
	domain := func(path, secret string) bool {
		_, body := getRaw(t, srv.BaseURL+"/v1/load_domain?path="+path)
		return strings.Contains(string(body), secret)
	}
	var got []string
	got = append(got, fmt.Sprintf("purged-layer=%d kept=%d logged=%v", load("gone/late"), load("kept/tool"),
		strings.Contains(srv.log(), "1 row(s) of a layer the store does not hold")))
	got = append(got, fmt.Sprintf("purged-domain=%v unregistered-domain=%v kept-domain=%v",
		domain("gone", "GONE-DOMAIN-SECRET"), domain("notes", "NOTES-DOMAIN-SECRET"), domain("kept", "kept domain")))
	st, body := apiDo(t, http.MethodPost, srv.BaseURL+"/v1/layers", map[string]any{
		"id": "notes", "source_type": "git", "repo": "https://example.invalid/acme/handbook.git", "ref": "main", "public": true,
	})
	apiWantStatus(t, st, 201, "register notes again", body)
	got = append(got, fmt.Sprintf("re-registered=%d domain=%v", load("notes/plan"), domain("notes", "NOTES-DOMAIN-SECRET")))
	want := "purged-layer=404 kept=200 logged=true\npurged-domain=false unregistered-domain=false kept-domain=true\nre-registered=404 domain=false"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("a store an earlier release wrote:\n%s\nwant:\n%s\nlog:\n%s", s, want, srv.log())
	}
}
