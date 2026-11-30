package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// openLegacyFixture writes testdata/unserved-rows-0.7.0.sql, a database the
// origin/main store and ingest wrote, into a fresh SQLite file and opens it
// with this store, which migrates it in place as an upgrade does.
func openLegacyFixture(t *testing.T) *SQLite {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join("testdata", "unserved-rows-0.7.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "podium.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(dump)); err != nil {
		t.Fatalf("load the fixture: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("open the fixture: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// legacyTenant is the tenant of the fixture: the standalone registry's
// default tenant.
const legacyTenant = "c9339ace-3628-5d75-9fce-9131b6e93305"

// servedIDs lists the artifact IDs ListManifests serves, sorted.
func servedIDs(t *testing.T, s Store) string {
	t.Helper()
	rows, err := s.ListManifests(context.Background(), legacyTenant)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ArtifactID)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// TestTombstoneUnservedRows_EarlierReleaseDatabase opens a database an
// earlier release wrote, holding a version a racing cycle left live on an
// unregistered layer and one it left on a layer the purge then removed, and
// runs the one-time pass: the first takes the layer's unregister time, so a
// restore serves it again, the second takes the pass's time, and the live
// layer's version is untouched. A second pass changes nothing.
//
// Spec: §8.4
func TestTombstoneUnservedRows_EarlierReleaseDatabase(t *testing.T) {
	ctx := context.Background()
	s := openLegacyFixture(t)
	before := servedIDs(t, s)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	n, err := s.TombstoneUnservedRows(ctx, UnservedManifestRows, at)
	if err != nil {
		t.Fatal(err)
	}
	after := servedIDs(t, s)
	deleted, err := s.ListDeletedLayerConfigs(ctx, legacyTenant)
	if err != nil || len(deleted) != 1 {
		t.Fatalf("deleted layers = %+v, %v", deleted, err)
	}
	stamps := map[string]string{}
	all, err := s.ListManifestsIncludingDeleted(ctx, legacyTenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		switch {
		case r.DeletedAt == nil:
			stamps[r.ArtifactID] = "live"
		case r.DeletedAt.Equal(*deleted[0].DeletedAt):
			stamps[r.ArtifactID] = "layer-stamp"
		case r.DeletedAt.Equal(at):
			stamps[r.ArtifactID] = "pass-stamp"
		default:
			stamps[r.ArtifactID] = r.DeletedAt.String()
		}
	}
	again, err := s.TombstoneUnservedRows(ctx, UnservedManifestRows, at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreLayerConfig(ctx, legacyTenant, "notes"); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("before=%s counts=%+v after=%s stamps=%v again=%+v restored=%s",
		before, n, after, stamps, again, servedIDs(t, s))
	want := "before=gone/late,kept/tool counts={OnUnregisteredLayer:1 WithoutLayer:1 LegacyLayered:0 LegacyDeleted:0} after=kept/tool " +
		"stamps=map[gone/late:pass-stamp kept/tool:live notes/plan:layer-stamp] again={OnUnregisteredLayer:0 WithoutLayer:0 LegacyLayered:0 LegacyDeleted:0} " +
		"restored=kept/tool,notes/plan"
	if got != want {
		t.Errorf("unserved-row pass over an earlier release's database:\n got %s\nwant %s", got, want)
	}
}

// servedDomains lists the layer and path of each DOMAIN.md record
// ListDomains serves.
func servedDomains(t *testing.T, s Store) string {
	t.Helper()
	recs, err := s.ListDomains(context.Background(), legacyTenant)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, r.Layer+":"+r.Path)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// TestTombstoneUnservedRows_EarlierReleaseDomains runs the DOMAIN.md pass over
// the database an earlier release wrote, which never tombstoned a DOMAIN.md
// record: the record of the unregistered layer takes the layer's unregister
// time, so a restore serves it again, the record of the purged layer takes
// the pass's time, and the live layer's record stays served.
//
// Spec: §8.4
func TestTombstoneUnservedRows_EarlierReleaseDomains(t *testing.T) {
	ctx := context.Background()
	s := openLegacyFixture(t)
	before := servedDomains(t, s)
	n, err := s.TombstoneUnservedRows(ctx, UnservedDomainRows, time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	after := servedDomains(t, s)
	if err := s.RestoreLayerConfig(ctx, legacyTenant, "notes"); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("before=%s counts=%+v after=%s restored=%s", before, n, after, servedDomains(t, s))
	want := "before=gone:gone,kept:kept counts={OnUnregisteredLayer:1 WithoutLayer:1 LegacyLayered:0 LegacyDeleted:0} after=kept:kept restored=kept:kept,notes:notes"
	if got != want {
		t.Errorf("DOMAIN.md pass over an earlier release's database:\n got %s\nwant %s", got, want)
	}
}

// TestTombstoneUnservedRows_UnknownKind pins the refusal of a row kind the
// pass does not know, which keeps any other string out of its statements.
func TestTombstoneUnservedRows_UnknownKind(t *testing.T) {
	_, err := NewMemory().TombstoneUnservedRows(context.Background(), UnservedRows("layer_configs"), time.Now())
	if err == nil || !strings.Contains(err.Error(), "unknown row kind") {
		t.Errorf("unknown kind: %v", err)
	}
}
