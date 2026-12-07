package server_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// TestDomain_UnreadableDomainFailsTheCycle makes a stored DOMAIN.md
// unreadable in the source and reingests: the cycle fails before any write,
// as one with an unreadable package does, and the record stays served,
// because the cycle did not read the whole snapshot.
//
// Spec: §7.3.1 (Removed artifacts)
func TestDomain_UnreadableDomainFailsTheCycle(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "l", SourceType: "local", Organization: true}); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{"hr/DOMAIN.md": "---\ndescription: HR handbook\n---\n"})
			writeSkills(t, dir, "hr/onboard")
			if _, err := ingestClaimed(t, st, "l", dir, nil); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "hr", "DOMAIN.md")
			if err := os.Chmod(file, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(file, 0o644) })
			_, err := ingestClaimed(t, st, "l", dir, nil)
			dave := layer.Identity{Sub: "dave", IsAuthenticated: true}
			got := fmt.Sprintf("failed=%v served=%q", err != nil, domainDescription(domainRegistry(t, st), dave, "hr"))
			if want := `failed=true served="HR handbook"`; got != want {
				t.Errorf("unreadable DOMAIN.md: got %s, want %s", got, want)
			}
		})
	}
}

// TestDomain_ReRegistrationHidesRecordsAnEarlierReleaseLeft registers again
// the ID of an unregistered layer whose DOMAIN.md record an earlier release
// left live, as 0.7.0 left every record of an unregistered layer: the new
// registration's audience is served none of the earlier registration's
// DOMAIN.md.
//
// Spec: §8.4, §7.3.1 (Removed artifacts)
func TestDomain_ReRegistrationHidesRecordsAnEarlierReleaseLeft(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "podium.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	base := lifecycleEndpoint(t, st)
	registerGitLayer(t, base, "alice", "notes")
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"private/plans/DOMAIN.md": secretPlansDomain})
	writeSkills(t, dir, "private/plans/acquire")
	if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
		t.Fatal(err)
	}
	if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
		t.Fatalf("unregister: %d %s", code, body)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`UPDATE domains SET deleted_at = NULL WHERE layer = 'notes'`); err != nil {
		t.Fatal(err)
	}
	if code, body := lifecycleCall(t, http.MethodPost, base+"/v1/layers", "root", true, map[string]any{
		"id": "notes", "source_type": "git", "repo": "https://example.invalid/team/notes.git", "ref": "main", "users": []string{"bob"},
	}); code != http.StatusCreated {
		t.Fatalf("admin re-register: %d %s", code, body)
	}
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	if got := domainDescription(domainRegistry(t, st), bob, "private/plans"); got != "not-found" {
		t.Errorf("bob load_domain(private/plans) after the re-registration = %q, want not-found", got)
	}
}

// domainStoreFault answers ListDomains with listErr and PutDomain with putErr
// where they are set.
type domainStoreFault struct {
	store.Store
	listErr, putErr error
}

func (s domainStoreFault) ListDomains(ctx context.Context, tenantID string) ([]store.DomainRecord, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Store.ListDomains(ctx, tenantID)
}

func (s domainStoreFault) PutDomain(ctx context.Context, rec store.DomainRecord, claim string, events ...store.EventRecord) error {
	if s.putErr != nil {
		return s.putErr
	}
	return s.Store.PutDomain(ctx, rec, claim, events...)
}

// TestDomain_StoreFailuresEndTheCycle pins the outcomes of a DOMAIN.md store
// call that fails: a record read that fails fails the cycle, because its
// removals depend on it; a put a later claim or an unregister superseded ends
// the cycle superseded; and another put failure fails the cycle.
//
// Spec: §7.3.1 (Removed artifacts)
func TestDomain_StoreFailuresEndTheCycle(t *testing.T) {
	boom := errors.New("store down")
	for _, tc := range []struct {
		name  string
		fault domainStoreFault
		want  string
	}{
		{"list", domainStoreFault{listErr: boom}, "superseded=false err=true"},
		{"put-superseded", domainStoreFault{putErr: store.ErrIngestSuperseded}, "superseded=true err=false"},
		{"put", domainStoreFault{putErr: boom}, "superseded=false err=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			inner := store.NewMemory()
			if err := inner.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			if err := inner.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "l", SourceType: "local", Organization: true}); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{"hr/DOMAIN.md": "---\ndescription: HR\n---\n"})
			writeSkills(t, dir, "hr/onboard")
			fault := tc.fault
			fault.Store = inner
			res, err := ingestClaimed(t, fault, "l", dir, nil)
			if got := fmt.Sprintf("superseded=%v err=%v", res != nil && res.Superseded, err != nil); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}
